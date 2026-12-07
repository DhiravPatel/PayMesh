package retention

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Checkout sessions that closed without any payment are purged 30 days after they expired
// (payment links open one per visit); sessions with a payment, recent ones and open ones stay.
func TestPurgeUnpaidCheckoutSessions(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, q, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	tenant := testdb.SeedTenant(t, d, "ten_ret_cs")
	now := time.Now().UTC()
	old, recent := now.AddDate(0, 0, -40), now.AddDate(0, 0, -10)
	session := func(status string, expires time.Time, paymentID string) string {
		id := ids.New(ids.CheckoutSession)
		exec(`INSERT INTO checkout_sessions (id, tenant_id, environment, status, amount, currency, order_id, allowed_methods,
			method_order, client_secret_hash, payment_id, expires_at, created_at)
			VALUES ($1,$2,'test',$3,100,'INR',$1,'{upi}','{upi}','\x00',NULLIF($4,''),$5,$5)`, id, tenant, status, paymentID, expires)
		return id
	}
	gone := []string{session("expired", old, ""), session("cancelled", old, "")}
	paid := ids.New(ids.Payment)
	exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at)
		VALUES ($1,$2,'test','o_paid',100,'INR','failed','automatic',$3)`, paid, tenant, old)
	unlinked := ids.New(ids.Payment)
	kept := []string{
		session("expired", recent, ""), // within the 30 days
		session("expired", old, paid),  // had a payment
		session("open", old, ""),       // the expiry job has not closed it yet
		session("complete", old, paid), // paid
		session("expired", old, ""),    // referenced by a payment it never linked (below)
	}
	exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at,
		checkout_session_id) VALUES ($1,$2,'test','o_unlinked',100,'INR','cancelled','automatic',$3,$4)`, unlinked, tenant, old, kept[4])

	s := New(d, slog.New(slog.DiscardHandler))
	s.Config.BatchSize = 1
	rep, err := s.Purge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep["checkout_sessions"] != int64(len(gone)) {
		t.Fatalf("purged %d checkout sessions, want %d", rep["checkout_sessions"], len(gone))
	}
	var left []string
	if err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM checkout_sessions WHERE tenant_id = $1`, tenant)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			left = append(left, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(left) != len(kept) {
		t.Fatalf("sessions left %v, want %v", left, kept)
	}
	for _, id := range gone {
		for _, l := range left {
			if l == id {
				t.Fatalf("unpaid expired session %s kept", id)
			}
		}
	}
}
