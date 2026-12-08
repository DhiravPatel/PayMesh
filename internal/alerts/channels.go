package alerts

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// Channel types.
const (
	typeEmail   = "email"
	typeSlack   = "slack"
	typeTeams   = "teams"
	typeWebhook = "webhook"
)

const (
	channelActive = "active"
	channelPaused = "paused"

	maxChannels = 20
	// maxTestsPerHour bounds the Test button of one tenant: an e-mail channel may name any address.
	maxTestsPerHour = 20

	ownerType   = "alert_channel"
	fieldURL    = "url"
	fieldSecret = "signing_secret"
)

type channel struct {
	ID          string
	Type        string
	Name        string
	Target      string
	Alerts      []string
	Status      string
	LastSentAt  *time.Time
	LastError   *string
	LastErrorAt *time.Time
	CreatedAt   time.Time
}

func (c *channel) wants(kind string) bool {
	return slices.Contains(c.Alerts, "*") || slices.Contains(c.Alerts, kind)
}

// ChannelObject is the alert_channel representation.
type ChannelObject struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	Type   string `json:"type"`
	Name   string `json:"name"`
	// Target is the e-mail address, or the host of the URL: the URL itself is a secret.
	Target      string      `json:"target"`
	Alerts      []string    `json:"alerts"`
	Status      string      `json:"status"`
	LastSentAt  *stamp.Time `json:"last_sent_at"`
	LastError   *string     `json:"last_error"`
	LastErrorAt *stamp.Time `json:"last_error_at"`
	Livemode    bool        `json:"livemode"`
	CreatedAt   stamp.Time  `json:"created_at"`
	// Secret signs the messages of a webhook channel; only in the create response.
	Secret  string `json:"secret,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

func (c *channel) render(sc db.Scope) ChannelObject {
	utc := func(t *time.Time) *stamp.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return stamp.Ptr(&u)
	}
	return ChannelObject{ID: c.ID, Object: "alert_channel", Type: c.Type, Name: c.Name, Target: c.Target, Alerts: c.Alerts, Status: c.Status,
		LastSentAt: utc(c.LastSentAt), LastError: c.LastError, LastErrorAt: utc(c.LastErrorAt), Livemode: sc.Environment == "live",
		CreatedAt: stamp.At(c.CreatedAt.UTC())}
}

const channelCols = `id, type, name, target, alerts, status, last_sent_at, last_error, last_error_at, created_at`

func scanChannel(row interface{ Scan(...any) error }) (*channel, error) {
	var c channel
	err := row.Scan(&c.ID, &c.Type, &c.Name, &c.Target, &c.Alerts, &c.Status, &c.LastSentAt, &c.LastError, &c.LastErrorAt, &c.CreatedAt)
	return &c, db.NotFound(err)
}

func loadChannel(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*channel, error) {
	return scanChannel(tx.QueryRow(ctx, `SELECT `+channelCols+` FROM alert_channels WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		id, sc.TenantID, sc.Environment))
}

func listChannels(ctx context.Context, tx db.Tx, sc db.Scope) ([]*channel, error) {
	rows, err := tx.Query(ctx, `SELECT `+channelCols+` FROM alert_channels WHERE tenant_id = $1 AND environment = $2 ORDER BY created_at, id`,
		sc.TenantID, sc.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func secretRef(sc db.Scope, id string) vault.SecretRef {
	return vault.SecretRef{Scope: sc, OwnerType: ownerType, OwnerID: id}
}

// Routes registers the API.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/alerts", s.list)
	httpx.Route(m, "GET /v1/admin/alert_channels", s.channels)
	httpx.Route(m, "POST /v1/admin/alert_channels", s.create)
	httpx.Route(m, "PATCH /v1/admin/alert_channels/{id}", s.update)
	httpx.Route(m, "DELETE /v1/admin/alert_channels/{id}", s.remove)
	httpx.Route(m, "POST /v1/admin/alert_channels/{id}/test", s.test)
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	sc, ctx := httpx.Scope(r), r.Context()
	q := `SELECT ` + alertCols + ` FROM alerts WHERE tenant_id = $1 AND environment = $2`
	switch r.URL.Query().Get("status") {
	case "":
	case "open":
		q += ` AND ended_at IS NULL`
	case "ended":
		q += ` AND ended_at IS NOT NULL`
	default:
		return apierr.Invalid("status", "status must be open or ended")
	}
	args := []any{sc.TenantID, sc.Environment, pg.Limit + 1}
	if pg.StartingAfter != "" {
		if !ids.Valid(pg.StartingAfter, ids.Alert) {
			return apierr.Invalid("starting_after", "starting_after must be an alr_ id")
		}
		args = append(args, pg.StartingAfter)
		q += ` AND (opened_at, id) < (SELECT opened_at, id FROM alerts WHERE id = $4 AND tenant_id = $1 AND environment = $2)`
	}
	out := []Object{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, q+` ORDER BY opened_at DESC, id DESC LIMIT $3`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanAlert(rows)
			if err != nil {
				return err
			}
			out = append(out, s.render(a))
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more, next := len(out) > pg.Limit, ""
	if more {
		out = out[:pg.Limit]
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func (s *Service) channels(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksRead); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	out := []ChannelObject{}
	err := s.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		cs, err := listChannels(r.Context(), tx, sc)
		for _, c := range cs {
			out = append(out, c.render(sc))
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.ListShort(w, r, out, func(c ChannelObject) string { return c.ID })
}

type createRequest struct {
	Type   string   `json:"type"`
	Name   string   `json:"name"`
	Email  string   `json:"email"`
	URL    string   `json:"url"`
	Alerts []string `json:"alerts"`
}

func checkName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || utf8.RuneCountInString(n) > 100 {
		return "", apierr.Invalid("name", "name must have 1 to 100 characters")
	}
	return n, nil
}

func checkKinds(in []string) ([]string, error) {
	if len(in) == 0 || slices.Contains(in, "*") {
		return []string{"*"}, nil
	}
	var out []string
	for _, k := range in {
		if ruleOf(k) == nil {
			return nil, apierr.Invalid("alerts", "unknown alert %q; use * or one of %s", k, strings.Join(Kinds(), ", "))
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	var req createRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	sc, ctx := httpx.Scope(r), r.Context()
	c := &channel{ID: ids.New(ids.AlertChannel), Type: req.Type}
	var err error
	if c.Name, err = checkName(req.Name); err != nil {
		return err
	}
	if c.Alerts, err = checkKinds(req.Alerts); err != nil {
		return err
	}
	secrets := map[string][]byte{}
	out := ""
	switch req.Type {
	case typeEmail:
		a, err := mail.ParseAddress(req.Email)
		if err != nil || a.Address != strings.TrimSpace(req.Email) || len(a.Address) > 254 || req.URL != "" {
			return apierr.Invalid("email", "an email channel needs email, a single address, and no url")
		}
		if !s.Mail.Enabled() {
			return apierr.Invalid("type", "this server does not send e-mail (PAYMESH_EMAIL_TRANSPORT)")
		}
		c.Target = a.Address
	case typeSlack, typeTeams, typeWebhook:
		if req.Email != "" {
			return apierr.Invalid("email", "email is only for email channels")
		}
		raw, err := s.Dest.CheckURL(ctx, req.URL, sc.Environment)
		if err != nil {
			return err
		}
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		c.Target = u.Host
		secrets[fieldURL] = []byte(raw)
		if req.Type == typeWebhook {
			if out, err = webhooks.NewSecret(); err != nil {
				return err
			}
			secrets[fieldSecret] = []byte(out)
		}
	default:
		return apierr.Invalid("type", "type must be email, slack, teams or webhook")
	}
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "alert_channels:"+sc.TenantID+":"+sc.Environment); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM alert_channels WHERE tenant_id = $1 AND environment = $2`, sc.TenantID, sc.Environment).Scan(&n); err != nil {
			return err
		}
		if n >= maxChannels {
			return apierr.Invalid("type", "an environment can have at most %d alert channels", maxChannels)
		}
		if c, err = scanChannel(tx.QueryRow(ctx, `INSERT INTO alert_channels (id, tenant_id, environment, type, name, target, alerts)
			VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING `+channelCols, c.ID, sc.TenantID, sc.Environment, c.Type, c.Name, c.Target, c.Alerts)); err != nil {
			return err
		}
		if len(secrets) > 0 {
			if err := s.Vault.PutSecrets(ctx, tx, secretRef(sc, c.ID), secrets, 0); err != nil {
				return err
			}
		}
		return writeAudit(ctx, tx, r, "alert_channel.created", c)
	})
	if err != nil {
		return err
	}
	o := c.render(sc)
	o.Secret = out
	httpx.Created(w, o)
	return nil
}

type updateRequest struct {
	Name   *string   `json:"name"`
	Alerts *[]string `json:"alerts"`
	Status *string   `json:"status"`
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) error {
	var req updateRequest
	return s.change(w, r, func() error { return httpx.Decode(w, r, &req) }, func(ctx context.Context, tx db.Tx, sc db.Scope, c *channel) (ChannelObject, error) {
		var err error
		if req.Name != nil {
			if c.Name, err = checkName(*req.Name); err != nil {
				return ChannelObject{}, err
			}
		}
		if req.Alerts != nil {
			if c.Alerts, err = checkKinds(*req.Alerts); err != nil {
				return ChannelObject{}, err
			}
		}
		if req.Status != nil {
			if *req.Status != channelActive && *req.Status != channelPaused {
				return ChannelObject{}, apierr.Invalid("status", "status must be active or paused")
			}
			c.Status = *req.Status
		}
		if _, err := tx.Exec(ctx, `UPDATE alert_channels SET name=$4, alerts=$5, status=$6 WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
			c.ID, sc.TenantID, sc.Environment, c.Name, c.Alerts, c.Status); err != nil {
			return ChannelObject{}, err
		}
		return c.render(sc), writeAudit(ctx, tx, r, "alert_channel.updated", c)
	})
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) error {
	return s.change(w, r, nil, func(ctx context.Context, tx db.Tx, sc db.Scope, c *channel) (ChannelObject, error) {
		if _, err := tx.Exec(ctx, `DELETE FROM alert_channels WHERE id=$1 AND tenant_id=$2 AND environment=$3`, c.ID, sc.TenantID, sc.Environment); err != nil {
			return ChannelObject{}, err
		}
		if err := s.Vault.DestroySecrets(ctx, tx, secretRef(sc, c.ID)); err != nil {
			return ChannelObject{}, err
		}
		o := c.render(sc)
		o.Deleted = true
		return o, writeAudit(ctx, tx, r, "alert_channel.deleted", c)
	})
}

// change loads the channel of a PATCH or DELETE, locked, and answers with what fn returns.
func (s *Service) change(w http.ResponseWriter, r *http.Request, decode func() error,
	fn func(context.Context, db.Tx, db.Scope, *channel) (ChannelObject, error)) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.AlertChannel)
	if err != nil {
		return err
	}
	if decode != nil {
		if err := decode(); err != nil {
			return err
		}
	}
	sc, ctx := httpx.Scope(r), r.Context()
	var out ChannelObject
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		c, err := scanChannel(tx.QueryRow(ctx, `SELECT `+channelCols+` FROM alert_channels WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR UPDATE`,
			id, sc.TenantID, sc.Environment))
		if err != nil {
			return err
		}
		out, err = fn(ctx, tx, sc, c)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("alert_channel", id)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

// TestResult is the answer of the Test button.
type TestResult struct {
	Object string `json:"object"`
	// Sent: the channel accepted the message (e-mail: it was queued).
	Sent  bool    `json:"sent"`
	Error *string `json:"error"`
}

func (s *Service) test(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.AlertChannel)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	sc, ctx := httpx.Scope(r), r.Context()
	var c *channel
	m := message{test: true}
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if c, err = loadChannel(ctx, tx, sc, id); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'alert_channel.tested' AND created_at > $2`,
			sc.TenantID, s.now().Add(-time.Hour)).Scan(&n); err != nil {
			return err
		}
		if n >= maxTestsPerHour {
			return apierr.New("rate_limited", "at most %d test messages an hour; try later", maxTestsPerHour)
		}
		if c.Type == typeEmail {
			if !s.Mail.Enabled() {
				return apierr.New("invalid_request", "this server does not send e-mail (PAYMESH_EMAIL_TRANSPORT)")
			}
			if err := s.mail(ctx, tx, sc, c.Target, m); err != nil {
				return err
			}
		}
		return writeAudit(ctx, tx, r, "alert_channel.tested", c)
	})
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("alert_channel", id)
	}
	if err != nil {
		return err
	}
	res := TestResult{Object: "alert_channel_test", Sent: true}
	if c.Type != typeEmail {
		problem, _, err := s.post(ctx, sc, c, m, newMessageID())
		if err != nil {
			return err
		}
		if problem != "" {
			res.Sent, res.Error = false, &problem
		}
	}
	httpx.OK(w, res)
	return nil
}

func writeAudit(ctx context.Context, tx db.Tx, r *http.Request, action string, c *channel) error {
	p, sc := httpx.Principal(r), httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, Action: action, ObjectType: ownerType, ObjectID: c.ID,
		Details: map[string]any{"type": c.Type, "name": c.Name, "target": c.Target, "alerts": c.Alerts, "status": c.Status}, RequestID: httpx.RequestID(ctx)}
	if p != nil {
		e.ActorType, e.ActorID = p.ActorType(), p.ActorID()
	}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	_, err := audit.Write(ctx, tx, e)
	return err
}
