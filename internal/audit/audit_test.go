package audit

import (
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestChain(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := Write(ctx, tx, Event{TenantID: "ten_a", ActorType: ActorUser, ActorID: "usr_1", Action: "connection.created",
				ObjectType: "connection", ObjectID: "conn_1", IP: "203.0.113.9",
				Details: map[string]any{"key_secret": "should-be-redacted", "n": i}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Verify(ctx, d)
	if err != nil || !res.OK || res.Rows != 5 {
		t.Fatalf("verify %+v %v", res, err)
	}
	recs, _, err := List(ctx, d, Filter{TenantID: "ten_a", Action: "connection.*"})
	if err != nil || len(recs) != 5 {
		t.Fatalf("list %d %v", len(recs), err)
	}
	if v, _ := recs[0].Details["key_secret"].(string); v == "should-be-redacted" {
		t.Fatal("secret stored in audit details")
	}
	// Append-only: updates are rejected by trigger.
	err = d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE audit_events SET action = 'x' WHERE seq = 2`)
		return err
	})
	if err == nil {
		t.Fatal("audit row updated")
	}
	// Tamper bypassing the trigger (simulates a DBA edit) and detect it.
	err = d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE audit_events DISABLE TRIGGER trg_audit_no_update`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE audit_events SET details = '{"n": 99}' WHERE seq = 3`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `ALTER TABLE audit_events ENABLE TRIGGER trg_audit_no_update`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	res, _ = Verify(ctx, d)
	if res.OK || res.BrokenAt != 3 {
		t.Fatalf("tamper not detected: %+v", res)
	}
}
