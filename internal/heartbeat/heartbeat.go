// Package heartbeat pings a monitoring service outside PayMesh while the worker does its work.
//
// PayMesh's own alerts come from the worker and the database, so they cannot report that the
// worker, the database or the whole server is down. A dead man's switch can: a service such as
// Healthchecks.io, Better Stack or Cronitor expects a ping every interval and alerts when one is
// late. The ping runs as a recurring job, so it proves the database answers and a worker claims
// jobs; before pinging it also checks that the outbox and the job queue keep moving.
package heartbeat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
)

// JobKind is the recurring job that pings.
const JobKind = "heartbeat.ping"

// Config configures the pinger.
type Config struct {
	DB *db.DB
	// URL is pinged while every check passes. Empty turns the heartbeat off.
	URL string
	// FailURL, when set, is pinged while a check fails; otherwise nothing is sent then.
	FailURL string
	// Interval between pings (default 1m).
	Interval time.Duration
	// MaxLag is how old the oldest waiting outbox event or due job may be (default 5m).
	MaxLag time.Duration
	// Replica and Version are sent in the ping body, to tell replicas apart.
	Replica string
	Version string
	// Client sends the pings (default: 10 s timeout, no redirects to other hosts).
	Client *http.Client
	// Now overrides the clock (tests).
	Now func() time.Time
	Log *slog.Logger
}

// Pinger sends the heartbeat.
type Pinger struct {
	cfg  Config
	sent *metrics.CounterVec
	last *metrics.Gauge
}

// Status is the body of a ping. It carries no tenant data.
type Status struct {
	Status   string   `json:"status"` // ok or failing
	Problems []string `json:"problems,omitempty"`
	// OutboxLagSeconds is the age of the oldest event not yet dispatched.
	OutboxLagSeconds float64 `json:"outbox_lag_seconds"`
	// JobLagSeconds is how long the most overdue job has waited for a worker.
	JobLagSeconds float64   `json:"job_lag_seconds"`
	Replica       string    `json:"replica,omitempty"`
	Version       string    `json:"version,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
}

// New creates the pinger, or nil when no URL is configured.
func New(cfg Config, reg *metrics.Registry) *Pinger {
	if cfg.URL == "" {
		return nil
	}
	if cfg.Interval <= 0 {
		cfg.Interval = time.Minute
	}
	if cfg.MaxLag <= 0 {
		cfg.MaxLag = 5 * time.Minute
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 3 || r.URL.Host != via[0].URL.Host {
				return http.ErrUseLastResponse
			}
			return nil
		}}
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if reg == nil {
		reg = metrics.Default
	}
	p := &Pinger{cfg: cfg}
	p.sent = reg.NewCounterVec(metrics.HeartbeatPingsTotal, "Heartbeat pings to the outside monitor, by result: ok, failing (sent to the fail URL), skipped (failing, no fail URL) or error (not delivered).", "result")
	for _, r := range []string{"ok", "failing", "skipped", "error"} {
		p.sent.With(r)
	}
	p.last = reg.NewGauge(metrics.HeartbeatLastOKTimestamp, "Unix time of the last heartbeat ping that reported ok and was accepted.")
	return p
}

// Register adds the recurring ping job.
func (p *Pinger) Register(r *jobs.Runner) {
	if p == nil {
		return
	}
	r.Handle(JobKind, 30*time.Second, func(ctx context.Context, _ *jobs.Job) error {
		p.Beat(ctx)
		return nil // a monitor that is down is not retried: the next interval pings again
	})
	r.Every(jobs.Cron{Kind: JobKind, Interval: p.cfg.Interval})
}

func (p *Pinger) now() time.Time {
	if p.cfg.Now != nil {
		return p.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

// Check reads the lags and names the problems.
func (p *Pinger) Check(ctx context.Context) Status {
	st := Status{Status: "ok", Replica: p.cfg.Replica, Version: p.cfg.Version, CheckedAt: p.now()}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := p.cfg.DB.System(ctx, func(tx db.Tx) error {
		// Indexed: outbox_events (created_at) WHERE dispatched_at IS NULL.
		if err := tx.QueryRow(ctx, `SELECT coalesce(greatest(extract(epoch FROM now() - min(created_at)), 0), 0)::float8
			FROM outbox_events WHERE dispatched_at IS NULL`).Scan(&st.OutboxLagSeconds); err != nil {
			return err
		}
		// The heartbeat's own row is due while it runs; it is claimed, so it is not counted.
		return tx.QueryRow(ctx, `SELECT coalesce(greatest(extract(epoch FROM now() - min(run_at)), 0), 0)::float8
			FROM jobs WHERE failed_at IS NULL AND run_at <= now() AND (claimed_until IS NULL OR claimed_until < now())`).Scan(&st.JobLagSeconds)
	})
	maxLag := p.cfg.MaxLag.Seconds()
	switch {
	case err != nil:
		// The detail stays in the log: the body goes to a third party.
		p.cfg.Log.Warn("heartbeat: reading the backlog failed", "component", "heartbeat", "error", err)
		st.Problems = append(st.Problems, "the database did not answer in time")
	default:
		if st.OutboxLagSeconds > maxLag {
			st.Problems = append(st.Problems, fmt.Sprintf("events have waited %s to be sent (limit %s)", seconds(st.OutboxLagSeconds), p.cfg.MaxLag))
		}
		if st.JobLagSeconds > maxLag {
			st.Problems = append(st.Problems, fmt.Sprintf("a due job has waited %s for a worker (limit %s)", seconds(st.JobLagSeconds), p.cfg.MaxLag))
		}
	}
	if len(st.Problems) > 0 {
		st.Status = "failing"
	}
	return st
}

func seconds(s float64) string { return (time.Duration(s) * time.Second).String() }

// Beat checks and pings once. It reports what it did: ok, failing, skipped or error.
func (p *Pinger) Beat(ctx context.Context) string {
	st := p.Check(ctx)
	target := p.cfg.URL
	if st.Status != "ok" {
		p.cfg.Log.Warn("heartbeat: PayMesh is not keeping up", "component", "heartbeat", "problems", st.Problems)
		if p.cfg.FailURL == "" {
			p.sent.With("skipped").Inc()
			return "skipped" // the monitor alerts when the pings stop
		}
		target = p.cfg.FailURL
	}
	if err := p.send(ctx, target, st); err != nil {
		p.sent.With("error").Inc()
		// The URL holds the monitor's token: never log it.
		p.cfg.Log.Warn("heartbeat: the monitor did not accept the ping", "component", "heartbeat", "error", err)
		return "error"
	}
	if st.Status == "ok" {
		p.sent.With("ok").Inc()
		p.last.Set(float64(st.CheckedAt.Unix()))
		return "ok"
	}
	p.sent.With("failing").Inc()
	return "failing"
}

func (p *Pinger) send(ctx context.Context, target string, st Status) error {
	body, _ := json.Marshal(st)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("building the request: %s", redact(err))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "PayMesh-Heartbeat/"+p.cfg.Version)
	resp, err := p.cfg.Client.Do(req)
	if err != nil {
		return fmt.Errorf("%s", redact(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the monitor answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// redact drops the URL (with its token) from a transport error.
func redact(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}
