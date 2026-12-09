// Package alerts tells a merchant's team about problems that need a person (14 §14.3.3): a provider
// that is down, credentials that stopped working, webhooks that cannot be delivered, money that did
// not arrive, deadlines.
//
// Every minute the worker runs each rule (rules.go) over all tenants. A rule lists what is wrong
// now. What was not known before opens an alert, at most one per kind and subject. An alert ends
// when its rule has not listed it for endAfter, so a problem that comes and goes stays one alert. A
// rule that fails changes nothing.
//
// Changes are sent to the environment's channels (channels.go): e-mail, Slack, Teams or a signed
// webhook, one message per kind and pass however many alerts changed. A live environment without any
// channel e-mails its owners. Messages name PayMesh objects and never contain customer data.
package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/vault"
)

const (
	// JobEvaluate is the recurring check, JobSend one message to one channel.
	JobEvaluate = "alerts.evaluate"
	JobSend     = "alerts.send"

	checkEvery  = time.Minute
	endAfter    = 10 * time.Minute
	retention   = 90 * 24 * time.Hour
	ruleTimeout = 15 * time.Second
)

// Changes of an alert that are sent.
const (
	stateOpened    = "opened"
	stateEscalated = "escalated"
	stateEnded     = "ended"
)

// Destinations checks and reaches merchant URLs (webhooks.Service): the same address rules as
// webhook endpoints apply (REQ-WHO-003).
type Destinations interface {
	CheckURL(ctx context.Context, raw, environment string) (string, error)
	HTTPClient() *http.Client
	DescribeError(err error) string
}

// Service evaluates and sends alerts and serves their API.
type Service struct {
	DB    *db.DB
	Vault *vault.Vault
	Mail  *notify.Mailer
	Dest  Destinations
	// BaseURL is the public address, for links to the dashboard.
	BaseURL string
	Log     *slog.Logger
	Now     func() time.Time
}

var sentTotal = metrics.Default.NewCounterVec(metrics.AlertMessagesTotal,
	"Alert messages to Slack, Teams and webhook channels, by channel type and outcome (sent, retry, failed).", "type", "outcome")

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Register adds the jobs to a worker.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobEvaluate, 5*time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Evaluate(ctx) })
	r.Every(jobs.Cron{Kind: JobEvaluate, Interval: checkEvery})
	r.Handle(JobSend, time.Minute, s.handleSend)
}

// alert is an alerts row.
type alert struct {
	ID       string
	Scope    db.Scope
	Kind     string
	Subject  string
	Severity string
	Level    int
	Summary  string
	Details  map[string]any
	OpenedAt time.Time
	EndedAt  *time.Time
}

// Object is the alert representation of the API and of webhook channels.
type Object struct {
	ID       string         `json:"id"`
	Object   string         `json:"object"`
	Kind     string         `json:"kind"`
	Severity string         `json:"severity"`
	Status   string         `json:"status"` // open | ended
	Summary  string         `json:"summary"`
	Details  map[string]any `json:"details"`
	// URL opens the affected object in the dashboard.
	URL      string      `json:"url"`
	OpenedAt stamp.Time  `json:"opened_at"`
	EndedAt  *stamp.Time `json:"ended_at"`
	Livemode bool        `json:"livemode"`
}

func (s *Service) render(a *alert) Object {
	path := "/alerts"
	if r := ruleOf(a.Kind); r != nil {
		path = r.path(a)
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	// The dashboard starts in test mode and the first account: the link says where its object is.
	o := Object{ID: a.ID, Object: "alert", Kind: a.Kind, Severity: a.Severity, Status: "open", Summary: a.Summary, Details: a.Details,
		URL:      s.BaseURL + "/dashboard" + path + sep + "mode=" + a.Scope.Environment + "&account=" + a.Scope.TenantID,
		OpenedAt: stamp.At(a.OpenedAt.UTC()), Livemode: a.Scope.Environment == "live"}
	if a.EndedAt != nil {
		t := a.EndedAt.UTC()
		o.Status, o.EndedAt = "ended", stamp.Ptr(&t)
	}
	if o.Details == nil {
		o.Details = map[string]any{}
	}
	return o
}

const alertCols = `id, tenant_id, environment, kind, subject, severity, level, summary, details, opened_at, ended_at`

func scanAlert(row interface{ Scan(...any) error }) (*alert, error) {
	var a alert
	var details []byte
	if err := row.Scan(&a.ID, &a.Scope.TenantID, &a.Scope.Environment, &a.Kind, &a.Subject, &a.Severity, &a.Level, &a.Summary, &details,
		&a.OpenedAt, &a.EndedAt); err != nil {
		return nil, db.NotFound(err)
	}
	return &a, json.Unmarshal(details, &a.Details)
}

type change struct {
	a     *alert
	state string
}

// Evaluate runs every rule once. A rule that fails does not stop the others.
func (s *Service) Evaluate(ctx context.Context) error {
	var errs []error
	for i := range rules {
		if err := s.evaluate(ctx, &rules[i]); err != nil {
			errs = append(errs, fmt.Errorf("alert rule %s: %w", rules[i].kind, err))
		}
	}
	errs = append(errs, s.DB.System(ctx, func(tx db.Tx) error {
		// tenant_id: all tenants, by age.
		_, err := tx.Exec(ctx, `DELETE FROM alerts WHERE ended_at < $1 AND tenant_id IS NOT NULL`, s.now().Add(-retention))
		return err
	}))
	return errors.Join(errs...)
}

func (s *Service) evaluate(ctx context.Context, r *rule) error {
	now := s.now()
	return s.DB.System(ctx, func(tx db.Tx) error {
		// A retried and a scheduled pass may overlap.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, JobEvaluate+":"+r.kind); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1::bigint::text, true)`, ruleTimeout.Milliseconds()); err != nil {
			return err
		}
		found, err := r.find(ctx, tx, now)
		if err != nil {
			return err
		}
		open, err := openAlerts(ctx, tx, r.kind)
		if err != nil {
			return err
		}
		changes := map[db.Scope][]change{}
		for _, f := range found {
			key := subject{f.Scope, f.Subject}
			old := open[key]
			delete(open, key)
			if old == nil {
				f.ID, f.OpenedAt = ids.New(ids.Alert), now
				if _, err := tx.Exec(ctx, `INSERT INTO alerts (id, tenant_id, environment, kind, subject, severity, level, summary, details, opened_at, last_seen_at)
					VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$10)`, f.ID, f.Scope.TenantID, f.Scope.Environment, f.Kind, f.Subject, f.Severity, f.Level,
					f.Summary, f.Details, now); err != nil {
					return err
				}
				changes[f.Scope] = append(changes[f.Scope], change{f, stateOpened})
				continue
			}
			f.ID, f.OpenedAt = old.ID, old.OpenedAt
			if _, err := tx.Exec(ctx, `UPDATE alerts SET last_seen_at=$3, level=greatest(level,$4), summary=$5, details=$6, severity=$7
				WHERE id=$1 AND tenant_id=$2`, f.ID, f.Scope.TenantID, now, f.Level, f.Summary, f.Details, f.Severity); err != nil {
				return err
			}
			if f.Level > old.Level {
				changes[f.Scope] = append(changes[f.Scope], change{f, stateEscalated})
			}
		}
		for _, a := range open {
			tag, err := tx.Exec(ctx, `UPDATE alerts SET ended_at=$3 WHERE id=$1 AND tenant_id=$2 AND last_seen_at <= $4`, a.ID, a.Scope.TenantID, now, now.Add(-endAfter))
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 && !r.once {
				a.EndedAt = &now
				changes[a.Scope] = append(changes[a.Scope], change{a, stateEnded})
			}
		}
		for sc, cs := range changes {
			if err := s.announce(ctx, tx, sc, r, cs); err != nil {
				return err
			}
		}
		return nil
	})
}

type subject struct {
	db.Scope
	name string
}

func openAlerts(ctx context.Context, tx db.Tx, kind string) (map[subject]*alert, error) {
	rows, err := tx.Query(ctx, `SELECT `+alertCols+` FROM alerts WHERE kind = $1 AND ended_at IS NULL`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[subject]*alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out[subject{a.Scope, a.Subject}] = a
	}
	return out, rows.Err()
}
