package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
)

// deliveryPrefix renders webhook_deliveries.id (bigserial) as an API id.
const deliveryPrefix = "whd_"

func deliveryID(n int64) string { return deliveryPrefix + strconv.FormatInt(n, 10) }

func parseDeliveryID(s string) (int64, bool) {
	rest, ok := strings.CutPrefix(s, deliveryPrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(rest, 10, 64)
	return n, err == nil && n > 0
}

// DeliveryObject is the webhook_delivery API object (IMPLEMENTATION_NOTES §6).
type DeliveryObject struct {
	ID                  string          `json:"id"`
	Object              string          `json:"object"`
	EndpointID          string          `json:"endpoint_id"`
	EventID             string          `json:"event_id"`
	EventType           string          `json:"event_type"`
	Status              string          `json:"status"`
	AttemptCount        int             `json:"attempt_count"`
	NextAttemptAt       *string         `json:"next_attempt_at,omitempty"`
	LastStatusCode      *int            `json:"last_status_code,omitempty"`
	LastError           string          `json:"last_error,omitempty"`
	LastResponseExcerpt string          `json:"last_response_excerpt,omitempty"`
	LastDurationMS      *int            `json:"last_duration_ms,omitempty"`
	LastAttemptAt       *string         `json:"last_attempt_at,omitempty"`
	DeliveredAt         *string         `json:"delivered_at,omitempty"`
	Livemode            bool            `json:"livemode"`
	CreatedAt           string          `json:"created_at"`
	Attempts            []AttemptObject `json:"attempts,omitempty"`
}

// AttemptObject is one row of webhook_delivery_attempts (expand[]=attempts).
type AttemptObject struct {
	Attempt         int    `json:"attempt"`
	StatusCode      *int   `json:"status_code,omitempty"`
	Error           string `json:"error,omitempty"`
	ResponseExcerpt string `json:"response_excerpt,omitempty"`
	DurationMS      *int   `json:"duration_ms,omitempty"`
	Manual          bool   `json:"manual"`
	CreatedAt       string `json:"created_at"`
}

const deliveryColumns = `d.id, d.endpoint_id, d.event_id, coalesce(ev.type, ''), d.status, d.attempt_count, d.next_attempt_at,
	d.last_status_code, coalesce(d.last_error, ''), coalesce(d.last_response_excerpt, ''), d.last_duration_ms, d.last_attempt_at,
	d.delivered_at, d.environment, d.created_at`

const deliveryFrom = ` FROM webhook_deliveries d LEFT JOIN outbox_events ev ON ev.id = d.event_id`

func scanDelivery(row pgx.Row) (*DeliveryObject, int64, error) {
	var o DeliveryObject
	var id int64
	var next, lastAt, delivered *time.Time
	var env string
	var created time.Time
	if err := row.Scan(&id, &o.EndpointID, &o.EventID, &o.EventType, &o.Status, &o.AttemptCount, &next, &o.LastStatusCode,
		&o.LastError, &o.LastResponseExcerpt, &o.LastDurationMS, &lastAt, &delivered, &env, &created); err != nil {
		return nil, 0, db.NotFound(err)
	}
	o.ID, o.Object = deliveryID(id), "webhook_delivery"
	o.NextAttemptAt, o.LastAttemptAt, o.DeliveredAt = fmtTimePtr(next), fmtTimePtr(lastAt), fmtTimePtr(delivered)
	o.Livemode, o.CreatedAt = env == "live", fmtTime(created)
	return &o, id, nil
}

func loadAttempts(ctx context.Context, tx db.Tx, sc db.Scope, deliveryIDs []int64) (map[int64][]AttemptObject, error) {
	out := map[int64][]AttemptObject{}
	if len(deliveryIDs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT delivery_id, attempt, status_code, coalesce(error, ''), coalesce(response_excerpt, ''),
		duration_ms, manual, created_at FROM webhook_delivery_attempts WHERE delivery_id = ANY($1) AND tenant_id = $2 AND environment = $3
		ORDER BY delivery_id, id`, deliveryIDs, sc.TenantID, sc.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var did int64
		var a AttemptObject
		var at time.Time
		if err := rows.Scan(&did, &a.Attempt, &a.StatusCode, &a.Error, &a.ResponseExcerpt, &a.DurationMS, &a.Manual, &at); err != nil {
			return nil, err
		}
		a.CreatedAt = fmtTime(at)
		out[did] = append(out[did], a)
	}
	return out, rows.Err()
}

func (s *Service) loadDelivery(ctx context.Context, tx db.Tx, sc db.Scope, id int64) (*DeliveryObject, error) {
	o, _, err := scanDelivery(tx.QueryRow(ctx, `SELECT `+deliveryColumns+deliveryFrom+` WHERE d.id = $1 AND d.tenant_id = $2 AND d.environment = $3`,
		id, sc.TenantID, sc.Environment))
	if err != nil {
		return nil, err
	}
	at, err := loadAttempts(ctx, tx, sc, []int64{id})
	if err != nil {
		return nil, err
	}
	o.Attempts = at[id]
	return o, nil
}

// listDeliveries: GET /v1/admin/webhook_endpoints/{id}/deliveries?status=&event_id=&expand[]=attempts
// Newest first; starting_after is a delivery id (whd_...).
func (s *Service) listDeliveries(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	page, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	status := q.Get("status")
	switch status {
	case "", DeliveryPending, DeliveryFailed, DeliverySucceeded, DeliveryDead:
	default:
		return apierr.Invalid("status", "status must be pending, failed, succeeded or dead")
	}
	eventID := q.Get("event_id")
	if eventID != "" && (!strings.HasPrefix(eventID, ids.Event) || len(eventID) > 80) {
		return apierr.Invalid("event_id", "event_id must be an event id")
	}
	var after int64
	if page.StartingAfter != "" {
		var ok bool
		if after, ok = parseDeliveryID(page.StartingAfter); !ok {
			return apierr.Invalid("starting_after", "starting_after must be a delivery id")
		}
	}
	expand := httpx.Expand(r)["attempts"]
	sc := httpx.Scope(r)
	var out []DeliveryObject
	err = s.db.TenantRead(r.Context(), sc, func(tx db.Tx) error {
		ctx := r.Context()
		if _, err := s.loadEndpoint(ctx, tx, sc, id, false); err != nil {
			return err
		}
		args := []any{id, sc.TenantID, sc.Environment}
		sql := `SELECT ` + deliveryColumns + deliveryFrom + ` WHERE d.endpoint_id = $1 AND d.tenant_id = $2 AND d.environment = $3`
		if status != "" {
			args = append(args, status)
			sql += ` AND d.status = $` + itoa(len(args))
		}
		if eventID != "" {
			args = append(args, eventID)
			sql += ` AND d.event_id = $` + itoa(len(args))
		}
		if after > 0 {
			args = append(args, after)
			sql += ` AND d.id < $` + itoa(len(args))
		}
		args = append(args, page.Limit+1)
		sql += ` ORDER BY d.id DESC LIMIT $` + itoa(len(args))
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		var dids []int64
		for rows.Next() {
			o, did, err := scanDelivery(rows)
			if err != nil {
				rows.Close()
				return err
			}
			out = append(out, *o)
			dids = append(dids, did)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if expand {
			at, err := loadAttempts(ctx, tx, sc, dids)
			if err != nil {
				return err
			}
			for i := range out {
				out[i].Attempts = at[dids[i]]
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	hasMore := len(out) > page.Limit
	if hasMore {
		out = out[:page.Limit]
	}
	next := ""
	if hasMore {
		next = out[len(out)-1].ID
	}
	if out == nil {
		out = []DeliveryObject{}
	}
	httpx.List(w, out, hasMore, next)
	return nil
}

type testRequest struct {
	EventType string `json:"event_type"`
}

// testEndpoint sends a synthetic event of the requested type to the endpoint now and returns
// the resulting delivery. The event is stored already dispatched (never fanned out to other
// endpoints) and is not listed by /v1/events; a failed test is not retried automatically.
func (s *Service) testEndpoint(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.WebhookEndpoint)
	if err != nil {
		return err
	}
	var req testRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.EventType == "" {
		req.EventType = "payment.succeeded"
	}
	if !contains(EventTypes, req.EventType) {
		return apierr.Invalid("event_type", "unknown event type %q", req.EventType)
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	now := s.now()
	evID := ids.New(ids.Event)
	objType, _, _ := strings.Cut(req.EventType, ".")
	payload, _ := json.Marshal(map[string]any{"id": objType + "_test", "object": objType, "livemode": sc.Environment == "live",
		"test_event": true, "created_at": fmtTime(now)})
	var c claimed
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if _, err := s.loadEndpoint(ctx, tx, sc, id, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO outbox_events (id, tenant_id, environment, type, object_type, object_id, sequence, payload,
			created_at, dispatched_at) VALUES ($1,$2,$3,$4,$5,$1,1,$6,$7,$7)`,
			evID, sc.TenantID, sc.Environment, req.EventType, testObjectType, payload, now); err != nil {
			return err
		}
		var did int64
		if err := tx.QueryRow(ctx, `INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status, created_at)
			VALUES ($1,$2,$3,$4,'pending',$5) RETURNING id`, sc.TenantID, sc.Environment, id, evID, now).Scan(&did); err != nil {
			return err
		}
		c = claimed{ID: did, TenantID: sc.TenantID, Environment: sc.Environment, EndpointID: id, EventID: evID, ObjectID: evID}
		_, err := audit.Write(ctx, tx, auditEvent(r, "webhook_endpoint.tested", id, map[string]any{"event_type": req.EventType, "event_id": evID}))
		return err
	})
	if err != nil {
		return err
	}
	return s.manualAndRespond(w, r, c)
}

type redeliverRequest struct {
	EndpointID string `json:"endpoint_id"`
}

// redeliver sends an existing event to an endpoint now (same event id, 07 §7.2.3), creating the
// delivery if the endpoint never had one, and returns the delivery. Audited.
func (s *Service) redeliver(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeWebhooksWrite); err != nil {
		return err
	}
	evID, err := httpx.IDParam(r, "id", ids.Event)
	if err != nil {
		return err
	}
	var req redeliverRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if !strings.HasPrefix(req.EndpointID, ids.WebhookEndpoint) || len(req.EndpointID) > 80 {
		return apierr.Invalid("endpoint_id", "endpoint_id is required")
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	now := s.now()
	var c claimed
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		ev, err := s.loadEvent(ctx, tx, sc, evID)
		if err != nil {
			return err
		}
		if err := requireReadableEvent(r, ev.Type); err != nil {
			return err
		}
		if _, err := s.loadEndpoint(ctx, tx, sc, req.EndpointID, false); err != nil {
			return err
		}
		var did int64
		err = tx.QueryRow(ctx, `INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status, created_at)
			VALUES ($1,$2,$3,$4,'pending',$5) ON CONFLICT (endpoint_id, event_id) DO UPDATE SET endpoint_id = EXCLUDED.endpoint_id
			RETURNING id`, sc.TenantID, sc.Environment, req.EndpointID, evID, now).Scan(&did)
		if err != nil {
			return err
		}
		c = claimed{ID: did, TenantID: sc.TenantID, Environment: sc.Environment, EndpointID: req.EndpointID, EventID: evID, ObjectID: ev.ObjectID}
		e := auditEvent(r, "event.redelivered", req.EndpointID, map[string]any{"event_id": evID, "delivery_id": deliveryID(did)})
		_, err = audit.Write(ctx, tx, e)
		return err
	})
	if err != nil {
		return err
	}
	return s.manualAndRespond(w, r, c)
}

// manualAndRespond performs a manual attempt and writes the resulting delivery. The attempt
// runs detached from the client connection so a disconnect cannot leave it unrecorded.
func (s *Service) manualAndRespond(w http.ResponseWriter, r *http.Request, c claimed) error {
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.attempt(ctx, c, true); err != nil {
		return err
	}
	var out *DeliveryObject
	err := s.db.TenantRead(ctx, c.scope(), func(tx db.Tx) error {
		var err error
		out, err = s.loadDelivery(ctx, tx, c.scope(), c.ID)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return apierr.Missing("webhook_endpoint", c.EndpointID) // deleted concurrently
	}
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func itoa(n int) string { return strconv.Itoa(n) }
