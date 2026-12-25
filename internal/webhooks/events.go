package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// EventTypes is the event catalogue (07 §7.2.4). Subscriptions are validated against it so
// typos are caught at configuration time; new types are added here as they are emitted.
var EventTypes = []string{
	"payment.created", "payment.requires_review", "payment.requires_action", "payment.processing",
	"payment.authorized", "payment.succeeded", "payment.failed", "payment.attempt_failed",
	"payment.cancelled", "payment.expired", "payment.capture_failed", "payment.duplicate_detected",
	"refund.created", "refund.processing", "refund.succeeded", "refund.failed", "refund.reversed",
	"mandate.requires_action", "mandate.active", "mandate.paused", "mandate.revoked", "mandate.expired", "mandate.failed",
	"subscription.created", "subscription.active", "subscription.past_due", "subscription.unpaid", "subscription.paused",
	"subscription.cancelled", "subscription.completed", "subscription.updated",
	"subscription_charge.paid", "subscription_charge.failed", "subscription_charge.duplicate_payment",
	"invoice.issued", "credit_note.issued",
	"dispute.created", "dispute.updated", "dispute.closed", "dispute.evidence_due_soon",
	"checkout_session.completed", "checkout_session.expired",
	"payment_link.paid", "payment_link.completed", "payment_link.expired",
	"payment_page_order.paid", "batch.completed", "qr_code.created", "qr_code.closed",
	"virtual_account.created", "virtual_account.closed",
	"transfer.processed", "transfer.failed", "transfer.reversed", "transfer_plan.failed", "refund_transfer_reversal.failed",
	"payment_method.attached", "payment_method.detached", "customer.updated",
	"connection.health_changed", "connection.credentials_invalid",
	"reconciliation.completed", "reconciliation.discrepancy_detected",
	"settlement.reported",
}

// testObjectType marks events created by POST /v1/admin/webhook_endpoints/{id}/test. They are
// stored so that the delivery machinery and redelivery work unchanged, but they are never
// fanned out (inserted already dispatched) and never listed or streamed as tenant events.
const testObjectType = "webhook_test"

// MatchEvent reports whether an event type matches a subscription list. Patterns are exact
// types, "<prefix>.*" (any type under the prefix, at any depth) or "*".
func MatchEvent(patterns []string, eventType string) bool {
	for _, p := range patterns {
		if matchPattern(p, eventType) {
			return true
		}
	}
	return false
}

func matchPattern(p, t string) bool {
	if p == "*" || p == t {
		return true
	}
	if prefix, ok := strings.CutSuffix(p, ".*"); ok {
		return strings.HasPrefix(t, prefix+".")
	}
	return false
}

var patternSyntax = regexp.MustCompile(`^(\*|[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*(\.\*)?)$`)

// validatePatterns checks a subscription list: non-empty, at most 100 entries, each "*", a
// catalogue type, or "<prefix>.*" where some catalogue type has the prefix. Duplicates are
// removed, order kept.
func validatePatterns(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, apierr.Invalid("events", "events must list at least one event type (\"*\" subscribes to all)")
	}
	if len(list) > 100 {
		return nil, apierr.Invalid("events", "events may list at most 100 entries")
	}
	var out []string
	for _, p := range list {
		p = strings.TrimSpace(p)
		if !patternSyntax.MatchString(p) {
			return nil, apierr.Invalid("events", "%q is not an event type or wildcard (\"payment.*\", \"*\")", p)
		}
		known := false
		for _, t := range EventTypes {
			if matchPattern(p, t) {
				known = true
				break
			}
		}
		if !known {
			return nil, apierr.Invalid("events", "unknown event type %q", p)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// storedEvent is an outbox row.
type storedEvent struct {
	ID          string
	TenantID    string
	Environment string
	Type        string
	ObjectType  string
	ObjectID    string
	Sequence    int64
	Payload     json.RawMessage
	Previous    json.RawMessage
	Extra       json.RawMessage
	CreatedAt   time.Time
}

const eventColumns = `id, tenant_id, environment, type, object_type, object_id, sequence, payload, previous_attributes, extra, created_at`

func scanEvent(row pgx.Row) (*storedEvent, error) {
	var e storedEvent
	if err := row.Scan(&e.ID, &e.TenantID, &e.Environment, &e.Type, &e.ObjectType, &e.ObjectID, &e.Sequence, &e.Payload,
		&e.Previous, &e.Extra, &e.CreatedAt); err != nil {
		return nil, db.NotFound(err)
	}
	return &e, nil
}

// EventObject is the unified event envelope (07 §7.2.1). Webhook bodies are this object.
type EventObject struct {
	ID         string                     `json:"id"`
	Object     string                     `json:"object"`
	Type       string                     `json:"type"`
	APIVersion string                     `json:"api_version"`
	CreatedAt  string                     `json:"created_at"`
	Livemode   bool                       `json:"livemode"`
	TenantID   string                     `json:"tenant_id"`
	Data       map[string]json.RawMessage `json:"data"`
	Sequence   int64                      `json:"sequence"`
}

// render builds the envelope. data.object is the stored canonical object; previous_attributes
// is present only when recorded; extra keys (e.g. data.attempt) are merged into data without
// overriding object or previous_attributes. The object representation is version-neutral in
// API version 2026-12-01, the only version so far; apiVersion is echoed so consumers can tell
// which rendering they received.
func (e *storedEvent) render(apiVersion string) EventObject {
	data := map[string]json.RawMessage{"object": e.Payload}
	if len(e.Previous) > 0 && string(e.Previous) != "null" {
		data["previous_attributes"] = e.Previous
	}
	if len(e.Extra) > 0 {
		var extra map[string]json.RawMessage
		if err := json.Unmarshal(e.Extra, &extra); err == nil {
			for k, v := range extra {
				if _, taken := data[k]; !taken {
					data[k] = v
				}
			}
		}
	}
	if len(data["object"]) == 0 {
		data["object"] = json.RawMessage("null")
	}
	return EventObject{ID: e.ID, Object: "event", Type: e.Type, APIVersion: apiVersion, CreatedAt: fmtTime(e.CreatedAt),
		Livemode: e.Environment == "live", TenantID: e.TenantID, Data: data, Sequence: e.Sequence}
}

// body is the exact webhook body: compact JSON, no HTML escaping, no trailing newline.
func (o EventObject) body() ([]byte, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(o); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSuffix(b.String(), "\n")), nil
}

var apiVersionSyntax = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func validAPIVersion(v string) bool {
	if !apiVersionSyntax.MatchString(v) {
		return false
	}
	_, err := time.Parse("2006-01-02", v)
	return err == nil
}

// tenantAPIVersion returns the tenant's pinned API version.
func (s *Service) tenantAPIVersion(ctx context.Context, tx db.Tx, tenantID string) string {
	var v string
	if err := tx.QueryRow(ctx, `SELECT api_version FROM tenants WHERE id = $1`, tenantID).Scan(&v); err != nil || v == "" {
		return s.cfg.DefaultAPIVersion
	}
	return v
}

// requestAPIVersion is the PayMesh-Version header when valid, else the tenant's version.
func (s *Service) requestAPIVersion(ctx context.Context, tx db.Tx, r *http.Request, tenantID string) string {
	if v := r.Header.Get("PayMesh-Version"); validAPIVersion(v) {
		return v
	}
	return s.tenantAPIVersion(ctx, tx, tenantID)
}

// eventFilter holds GET /v1/events filters.
type eventFilter struct {
	types    []string // exact types or "<prefix>.*"
	from, to *time.Time
	objectID string
}

func parseEventFilter(r *http.Request) (eventFilter, error) {
	var f eventFilter
	q := r.URL.Query()
	for _, k := range []string{"type", "types[]"} {
		for _, v := range q[k] {
			for _, t := range strings.Split(v, ",") {
				if t = strings.TrimSpace(t); t == "" {
					continue
				}
				if !patternSyntax.MatchString(t) {
					return f, apierr.Invalid("type", "%q is not an event type or wildcard", t)
				}
				f.types = append(f.types, t)
			}
		}
	}
	if len(f.types) > 20 {
		return f, apierr.Invalid("type", "at most 20 type filters")
	}
	var err error
	if f.from, f.to, err = httpx.TimeRange(r, "created"); err != nil {
		return f, err
	}
	if v := q.Get("object_id"); v != "" {
		if len(v) > 80 {
			return f, apierr.Invalid("object_id", "object_id must be an object id")
		}
		f.objectID = v
	}
	return f, nil
}

// typeClause renders type filters as SQL appended to args.
func typeClause(types []string, args *[]any) string {
	if len(types) == 0 || slices.Contains(types, "*") {
		return ""
	}
	var exact, prefixes []string
	for _, t := range types {
		if p, ok := strings.CutSuffix(t, ".*"); ok {
			prefixes = append(prefixes, p+".")
		} else {
			exact = append(exact, t)
		}
	}
	var parts []string
	if len(exact) > 0 {
		*args = append(*args, exact)
		parts = append(parts, "type = ANY($"+itoa(len(*args))+")")
	}
	if len(prefixes) > 0 {
		*args = append(*args, prefixes)
		parts = append(parts, "EXISTS (SELECT 1 FROM unnest($"+itoa(len(*args))+"::text[]) p WHERE starts_with(type, p))")
	}
	return " AND (" + strings.Join(parts, " OR ") + ")"
}

func (s *Service) listEvents(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeEventsRead); err != nil {
		return err
	}
	page, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	f, err := parseEventFilter(r)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var out []EventObject
	hasMore := false
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		ctx := r.Context()
		version := s.requestAPIVersion(ctx, tx, r, sc.TenantID)
		args := []any{sc.TenantID, sc.Environment, testObjectType}
		q := `SELECT ` + eventColumns + ` FROM outbox_events WHERE tenant_id = $1 AND environment = $2 AND object_type <> $3`
		q += typeClause(f.types, &args)
		q += readableClause(httpx.Principal(r), &args)
		if f.from != nil {
			args = append(args, *f.from)
			q += " AND created_at >= $" + itoa(len(args))
		}
		if f.to != nil {
			args = append(args, *f.to)
			q += " AND created_at <= $" + itoa(len(args))
		}
		if f.objectID != "" {
			args = append(args, f.objectID)
			q += " AND object_id = $" + itoa(len(args))
		}
		if page.StartingAfter != "" {
			var at time.Time
			err := tx.QueryRow(ctx, `SELECT created_at FROM outbox_events WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				page.StartingAfter, sc.TenantID, sc.Environment).Scan(&at)
			if errors.Is(err, pgx.ErrNoRows) {
				return apierr.Invalid("starting_after", "starting_after is not an event of this account")
			}
			if err != nil {
				return err
			}
			args = append(args, at, page.StartingAfter)
			q += " AND (created_at, id) < ($" + itoa(len(args)-1) + ", $" + itoa(len(args)) + ")"
		}
		args = append(args, page.Limit+1)
		q += " ORDER BY created_at DESC, id DESC LIMIT $" + itoa(len(args))
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			e, err := scanEvent(rows)
			if err != nil {
				return err
			}
			out = append(out, e.render(version))
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if len(out) > page.Limit {
		out, hasMore = out[:page.Limit], true
	}
	next := ""
	if hasMore {
		next = out[len(out)-1].ID
	}
	if out == nil {
		out = []EventObject{}
	}
	httpx.List(w, out, hasMore, next)
	return nil
}

func (s *Service) getEvent(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeEventsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Event)
	if err != nil {
		return err
	}
	sc := httpx.Scope(r)
	var out EventObject
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		e, err := s.loadEvent(r.Context(), tx, sc, id)
		if err != nil {
			return err
		}
		if e.ObjectType == testObjectType {
			return apierr.Missing("event", id)
		}
		if err := requireReadableEvent(r, e.Type); err != nil {
			return err
		}
		out = e.render(s.requestAPIVersion(r.Context(), tx, r, sc.TenantID))
		return nil
	})
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (s *Service) loadEvent(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*storedEvent, error) {
	e, err := scanEvent(tx.QueryRow(ctx, `SELECT `+eventColumns+` FROM outbox_events WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
		id, sc.TenantID, sc.Environment))
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("event", id)
	}
	return e, err
}
