package messages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// EndpointObject is the message_endpoint representation.
type EndpointObject struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	// Channel is sms or whatsapp.
	Channel string `json:"channel"`
	// Target is the host of the URL: the URL itself is a secret.
	Target      string      `json:"target"`
	Kinds       []string    `json:"kinds"`
	Status      string      `json:"status"`
	LastSentAt  *stamp.Time `json:"last_sent_at"`
	LastError   *string     `json:"last_error"`
	LastErrorAt *stamp.Time `json:"last_error_at"`
	Livemode    bool        `json:"livemode"`
	CreatedAt   stamp.Time  `json:"created_at"`
	// Secret signs the messages; only in the create response.
	Secret  string `json:"secret,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

const endpointCols = `id, environment, channel, target, kinds, status, last_sent_at, last_error, last_error_at, created_at`

func scanEndpoint(row pgx.Row) (*EndpointObject, error) {
	var o EndpointObject
	var env string
	var sent, errAt *time.Time
	var created time.Time
	if err := row.Scan(&o.ID, &env, &o.Channel, &o.Target, &o.Kinds, &o.Status, &sent, &o.LastError, &errAt, &created); err != nil {
		return nil, db.NotFound(err)
	}
	o.Object, o.Livemode, o.LastSentAt, o.LastErrorAt, o.CreatedAt = "message_endpoint", env == "live", stamp.Ptr(sent), stamp.Ptr(errAt), stamp.At(created)
	return &o, nil
}

// MessageObject is the customer_message representation: what was sent, never the phone number in
// full or the text.
type MessageObject struct {
	ID         string      `json:"id"`
	Object     string      `json:"object"`
	EndpointID string      `json:"endpoint_id"`
	Channel    string      `json:"channel"`
	Kind       string      `json:"kind"`
	ObjectType string      `json:"object_type"`
	ObjectID   string      `json:"object_id"`
	To         string      `json:"to"` // masked
	Status     string      `json:"status"`
	Attempts   int         `json:"attempts"`
	LastError  *string     `json:"last_error"`
	Livemode   bool        `json:"livemode"`
	CreatedAt  stamp.Time  `json:"created_at"`
	SentAt     *stamp.Time `json:"sent_at"`
}

// Routes registers the API.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/message_endpoints", s.listEndpoints)
	httpx.Route(m, "POST /v1/admin/message_endpoints", s.createEndpoint)
	httpx.Route(m, "PATCH /v1/admin/message_endpoints/{id}", s.updateEndpoint)
	httpx.Route(m, "DELETE /v1/admin/message_endpoints/{id}", s.deleteEndpoint)
	httpx.Route(m, "POST /v1/admin/message_endpoints/{id}/test", s.testEndpoint)
	httpx.Route(m, "GET /v1/admin/customer_messages", s.listMessages)
}

func (s *Service) listEndpoints(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksRead); err != nil {
		return err
	}
	sc := httpx.Scope(r)
	out := []EndpointObject{}
	err := s.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT `+endpointCols+` FROM message_endpoints WHERE tenant_id = $1 AND environment = $2 ORDER BY channel`,
			sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanEndpoint(rows)
			if err != nil {
				return err
			}
			out = append(out, *o)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	httpx.List(w, out, false, "")
	return nil
}

// manageScopes are what changing a message endpoint takes. The endpoint receives customers' full
// phone numbers (customers:read_pii) and subscription manage links that can cancel or change a
// subscription (mandates:write), so webhooks:write alone (the developer role holds it in live) is
// not enough: whoever can point the endpoint elsewhere can read both.
var manageScopes = []string{auth.ScopeWebhooksWrite, auth.ScopeCustomersPII, auth.ScopeMandatesWrite}

// requireManage checks the scopes to create, update or delete a message endpoint and, in live,
// recent re-authentication of a dashboard user, as for webhook endpoints (API keys are exempt).
func (s *Service) requireManage(r *http.Request) error {
	for _, sc := range manageScopes {
		if err := httpx.Require(r, sc); err != nil {
			return err
		}
	}
	if httpx.Scope(r).Environment != "live" {
		return nil
	}
	return httpx.RequireReauth(r, s.now())
}

type createRequest struct {
	URL     string   `json:"url"`
	Channel string   `json:"channel"`
	Kinds   []string `json:"kinds"`
}

// createEndpoint registers the endpoint of a channel. Its signing secret is shown once.
func (s *Service) createEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireManage(r); err != nil {
		return err
	}
	if !s.Enabled() {
		return apierr.New("service_unavailable", "customer messages are not available on this server")
	}
	var req createRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Channel != ChannelSMS && req.Channel != ChannelWhatsApp {
		return apierr.Invalid("channel", "channel must be sms or whatsapp")
	}
	kinds, err := validKinds(req.Kinds)
	if err != nil {
		return apierr.Invalid("kinds", "%s; kinds are %v", err.Error(), Kinds)
	}
	sc, ctx := httpx.Scope(r), r.Context()
	raw, err := s.Dest.CheckURL(ctx, req.URL, sc.Environment)
	if err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return apierr.Invalid("url", "url is not a URL")
	}
	secret, err := webhooks.NewSecret()
	if err != nil {
		return err
	}
	var o *EndpointObject
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		id := ids.New(ids.MessageEndpoint)
		var err error
		if o, err = scanEndpoint(tx.QueryRow(ctx, `INSERT INTO message_endpoints (id, tenant_id, environment, channel, target, kinds)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+endpointCols, id, sc.TenantID, sc.Environment, req.Channel, u.Host, kinds)); err != nil {
			if db.IsUniqueViolation(err, "message_endpoints_channel") {
				return apierr.Invalid("channel", "this environment has a %s endpoint already; delete it first", req.Channel)
			}
			return err
		}
		if err := s.Vault.PutSecrets(ctx, tx, secretRef(sc, id), map[string][]byte{fieldURL: []byte(raw), fieldSecret: []byte(secret)}, 0); err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "message_endpoint.created", o)
	})
	if err != nil {
		return err
	}
	o.Secret = secret
	w.Header().Set("Cache-Control", "no-store")
	httpx.Created(w, o)
	return nil
}

type updateRequest struct {
	Kinds  []string `json:"kinds,omitempty"`
	Status string   `json:"status,omitempty"`
}

func (s *Service) updateEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireManage(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.MessageEndpoint)
	if err != nil {
		return err
	}
	var req updateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	var kinds []string
	if req.Kinds != nil {
		if kinds, err = validKinds(req.Kinds); err != nil {
			return apierr.Invalid("kinds", "%s; kinds are %v", err.Error(), Kinds)
		}
	}
	if req.Status != "" && req.Status != "active" && req.Status != "paused" {
		return apierr.Invalid("status", "status must be active or paused")
	}
	sc, ctx := httpx.Scope(r), r.Context()
	var o *EndpointObject
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if o, err = scanEndpoint(tx.QueryRow(ctx, `UPDATE message_endpoints SET kinds = coalesce($4, kinds), status = coalesce(NULLIF($5,''), status)
			WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+endpointCols, id, sc.TenantID, sc.Environment, kinds, req.Status)); err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "message_endpoint.updated", o)
	})
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("message_endpoint", id)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) deleteEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := s.requireManage(r); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.MessageEndpoint)
	if err != nil {
		return err
	}
	sc, ctx := httpx.Scope(r), r.Context()
	var o *EndpointObject
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if o, err = scanEndpoint(tx.QueryRow(ctx, `DELETE FROM message_endpoints WHERE id = $1 AND tenant_id = $2 AND environment = $3 RETURNING `+endpointCols,
			id, sc.TenantID, sc.Environment)); err != nil {
			return err
		}
		if err := s.Vault.DestroySecrets(ctx, tx, secretRef(sc, id)); err != nil {
			return err
		}
		// Its queued messages cannot go any more: their content, with the phone number, goes now
		// rather than at their next retry.
		if _, err := tx.Exec(ctx, `UPDATE customer_messages SET status = 'failed', payload_enc = NULL, last_error = 'the message endpoint was removed'
			WHERE tenant_id = $1 AND environment = $2 AND endpoint_id = $3 AND status = 'queued'`, sc.TenantID, sc.Environment, id); err != nil {
			return err
		}
		return writeAudit(ctx, tx, r, "message_endpoint.deleted", o)
	})
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("message_endpoint", id)
	}
	if err != nil {
		return err
	}
	o.Deleted = true
	httpx.OK(w, o)
	return nil
}

type testRequest struct {
	To string `json:"to"`
}

// testEndpoint sends a test message to a number of the merchant's choice, now.
func (s *Service) testEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.MessageEndpoint)
	if err != nil {
		return err
	}
	var req testRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	sc, ctx := httpx.Scope(r), r.Context()
	var channel, status string
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return db.NotFound(tx.QueryRow(ctx, `SELECT channel, status FROM message_endpoints WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			id, sc.TenantID, sc.Environment).Scan(&channel, &status))
	}); errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("message_endpoint", id)
	} else if err != nil {
		return err
	}
	if !e164.MatchString(req.To) {
		return apierr.Invalid("to", "to must be a phone number in international format, such as +919800000000")
	}
	if status != "active" { // before anything is stored: a refused test is not one of the 20 an hour
		return apierr.Transition("the endpoint is paused; activate it to send")
	}
	now := s.now()
	p := Payload{ID: ids.New(ids.CustomerMessage), Object: "customer_message", Kind: KindTest, Channel: channel, To: req.To,
		Text: "This is a test message from PayMesh.", Template: KindTest, Variables: map[string]string{}, ObjectType: "message_endpoint",
		ObjectID: id, Livemode: sc.Environment == "live", CreatedAt: now.Format(time.RFC3339)}
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var recent int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM customer_messages WHERE tenant_id = $1 AND environment = $2 AND kind = 'test' AND created_at > $3`,
			sc.TenantID, sc.Environment, now.Add(-time.Hour)).Scan(&recent); err != nil {
			return err
		}
		if recent >= 20 {
			return apierr.New("rate_limited", "at most 20 test messages an hour")
		}
		return s.queue(ctx, tx, sc, id, p, now, false)
	})
	if err != nil {
		return err
	}
	problem, _, err := s.deliver(ctx, sc, p.ID)
	if err != nil {
		_ = s.finish(ctx, sc, p.ID, "failed", "internal error") // no job will take it up
		return err
	}
	if problem != "" {
		_ = s.finish(ctx, sc, p.ID, "failed", problem)
	}
	httpx.OK(w, map[string]any{"object": "message_endpoint_test", "message_id": p.ID, "delivered": problem == "", "error": problem})
	return nil
}

func (s *Service) listMessages(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.CustomerMessage) {
		return apierr.Invalid("starting_after", "starting_after must be a msg_ id")
	}
	q := r.URL.Query()
	status, object := q.Get("status"), q.Get("object_id")
	if status != "" && status != "queued" && status != "sent" && status != "failed" {
		return apierr.Invalid("status", "status must be queued, sent or failed")
	}
	if len(object) > 64 {
		return apierr.Invalid("object_id", "object_id is too long")
	}
	sc := httpx.Scope(r)
	out := []MessageObject{}
	err = s.DB.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		qs := `SELECT id, endpoint_id, channel, kind, object_type, object_id, to_masked, status, attempts, last_error, created_at, sent_at
			FROM customer_messages WHERE tenant_id = $1 AND environment = $2`
		args := []any{sc.TenantID, sc.Environment}
		add := func(cond string, v any) {
			args = append(args, v)
			qs += fmt.Sprintf(" AND "+cond, len(args))
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(r.Context(), `SELECT created_at FROM customer_messages WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			args = append(args, at, pg.StartingAfter)
			qs += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
		}
		if status != "" {
			add("status = $%d", status)
		}
		if object != "" {
			add("object_id = $%d", object)
		}
		qs += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %d", pg.Limit+1)
		rows, err := tx.Query(r.Context(), qs, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m MessageObject
			var created time.Time
			var sent *time.Time
			if err := rows.Scan(&m.ID, &m.EndpointID, &m.Channel, &m.Kind, &m.ObjectType, &m.ObjectID, &m.To, &m.Status, &m.Attempts,
				&m.LastError, &created, &sent); err != nil {
				return err
			}
			m.Object, m.Livemode, m.CreatedAt, m.SentAt = "customer_message", sc.Environment == "live", stamp.At(created), stamp.Ptr(sent)
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

func writeAudit(ctx context.Context, tx db.Tx, r *http.Request, action string, o *EndpointObject) error {
	p, sc := httpx.Principal(r), httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, Action: action, ObjectType: ownerType, ObjectID: o.ID,
		Details: map[string]any{"channel": o.Channel, "target": o.Target, "kinds": o.Kinds, "status": o.Status}, RequestID: httpx.RequestID(ctx)}
	if p != nil {
		e.ActorType, e.ActorID = p.ActorType(), p.ActorID()
	}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	_, err := audit.Write(ctx, tx, e)
	return err
}
