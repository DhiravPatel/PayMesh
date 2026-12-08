package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/stamp"
)

// EventVersion is the API version whose schemas (api/events/<version>) events are checked with.
const EventVersion = "2026-12-01"

var eventSchemas sync.Map // event type -> *Spec

func eventSchema(typ string) (*Spec, error) {
	if v, ok := eventSchemas.Load(typ); ok {
		if s, ok := v.(*Spec); ok {
			return s, nil
		}
	}
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "api", "events", EventVersion, filepath.Base(typ)+".json"))
	if err != nil {
		return nil, err
	}
	s := &Spec{res: map[string]*regexp.Regexp{}}
	if err := yaml.Unmarshal(b, &s.doc); err != nil {
		return nil, err
	}
	eventSchemas.Store(typ, s)
	return s, nil
}

// CheckEvent returns the differences between an event envelope (the body of a webhook) and the
// schema published for its type.
func CheckEvent(typ string, envelope []byte) []string {
	s, err := eventSchema(typ)
	if err != nil {
		return []string{"no published schema: " + err.Error()}
	}
	v, err := decode(envelope)
	if err != nil {
		return []string{err.Error()}
	}
	c := checker{s: s, closed: true}
	c.value(typ, s.doc, v)
	return c.problems
}

// Events checks every event the test emitted, when it ends. Call it right after testdb.New.
func Events(t testing.TB, d *db.DB) {
	t.Cleanup(func() {
		seen := map[string]bool{}
		err := d.System(context.Background(), func(tx db.Tx) error {
			rows, err := tx.Query(context.Background(), `SELECT id, tenant_id, environment, type, sequence, payload, previous_attributes, extra, created_at
				FROM outbox_events ORDER BY created_at, id`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var e outbox.Stored
				if err := rows.Scan(&e.ID, &e.TenantID, &e.Environment, &e.Type, &e.Sequence, &e.Payload, &e.Previous, &e.Extra, &e.CreatedAt); err != nil {
					return err
				}
				data := map[string]json.RawMessage{}
				if len(e.Extra) > 0 {
					if err := json.Unmarshal(e.Extra, &data); err != nil {
						return err
					}
				}
				data["object"] = e.Payload
				if len(e.Previous) > 0 {
					data["previous_attributes"] = e.Previous
				}
				// The envelope of webhooks.EventObject.
				b, err := json.Marshal(map[string]any{"id": e.ID, "object": "event", "type": e.Type, "api_version": EventVersion,
					"created_at": stamp.At(e.CreatedAt), "livemode": e.Environment == "live", "tenant_id": e.TenantID, "data": data, "sequence": e.Sequence})
				if err != nil {
					return err
				}
				for _, p := range CheckEvent(e.Type, b) {
					if !seen[p] {
						seen[p] = true
						t.Errorf("contract: event %s", p)
					}
				}
			}
			return rows.Err()
		})
		if err != nil {
			t.Error(fmt.Errorf("contract: read events: %w", err))
		}
	})
}
