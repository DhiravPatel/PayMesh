// Package outbox writes domain events in the same transaction as the state change that causes
// them (REQ-WHO-001). Dispatch to webhooks, analytics and live listeners happens in the worker.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Event is a domain event.
type Event struct {
	Type       string
	ObjectType string
	ObjectID   string
	// Sequence increases per object (payments.version etc.); merchants use it to discard stale
	// events (07 §7.2.1).
	Sequence int64
	// Object is the canonical (version-neutral) representation of the object.
	Object any
	// Previous holds changed attributes' previous values (data.previous_attributes).
	Previous map[string]any
	// Extra is merged into data (e.g. data.attempt for payment.attempt_failed).
	Extra map[string]any
	// TraceContext is the W3C traceparent stored on the row so webhook delivery spans link
	// back to the originating request (15 §15.1.3). Emit fills it from ctx when empty.
	TraceContext string
}

// Stored is an outbox row as read back.
type Stored struct {
	ID          string          `json:"id"`
	TenantID    string          `json:"tenant_id"`
	Environment string          `json:"environment"`
	Type        string          `json:"type"`
	ObjectType  string          `json:"object_type"`
	ObjectID    string          `json:"object_id"`
	Sequence    int64           `json:"sequence"`
	Payload     json.RawMessage `json:"payload"`
	Previous    json.RawMessage `json:"previous_attributes,omitempty"`
	Extra       json.RawMessage `json:"extra,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
}

// Emit inserts events. Duplicate (object, type, sequence) emissions are ignored, so replays of
// the same transition never produce a second event.
func Emit(ctx context.Context, tx db.Tx, s db.Scope, events ...Event) ([]string, error) {
	var out []string
	for _, e := range events {
		if e.Type == "" || e.ObjectID == "" {
			return nil, fmt.Errorf("outbox: type and object id required")
		}
		payload, err := json.Marshal(e.Object)
		if err != nil {
			return nil, fmt.Errorf("outbox payload: %w", err)
		}
		var prev, extra []byte
		if len(e.Previous) > 0 {
			if prev, err = json.Marshal(e.Previous); err != nil {
				return nil, err
			}
		}
		if len(e.Extra) > 0 {
			if extra, err = json.Marshal(e.Extra); err != nil {
				return nil, err
			}
		}
		tc := e.TraceContext
		if tc == "" {
			tc = tracing.Inject(ctx)
		}
		id := ids.New(ids.Event)
		tag, err := tx.Exec(ctx, `INSERT INTO outbox_events (id, tenant_id, environment, type, object_type, object_id, sequence, payload, previous_attributes, extra, trace_context)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,'')) ON CONFLICT (object_id, type, sequence) DO NOTHING`,
			id, s.TenantID, s.Environment, e.Type, e.ObjectType, e.ObjectID, e.Sequence, payload, prev, extra, tc)
		if err != nil {
			return nil, fmt.Errorf("outbox insert: %w", err)
		}
		if tag.RowsAffected() == 1 {
			out = append(out, id)
		}
	}
	if len(out) > 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_notify('paymesh_outbox', $1)`, s.TenantID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get reads one event of a tenant (tenant-scoped).
func Get(ctx context.Context, tx db.Tx, tenantID, id string) (*Stored, error) {
	var e Stored
	err := tx.QueryRow(ctx, `SELECT id, tenant_id, environment, type, object_type, object_id, sequence, payload, previous_attributes, extra, created_at
		FROM outbox_events WHERE id = $1 AND tenant_id = $2`, id, tenantID).Scan(&e.ID, &e.TenantID, &e.Environment, &e.Type, &e.ObjectType, &e.ObjectID, &e.Sequence,
		&e.Payload, &e.Previous, &e.Extra, &e.CreatedAt)
	if err != nil {
		return nil, db.NotFound(err)
	}
	return &e, nil
}
