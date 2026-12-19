package checkout

import (
	"testing"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
)

// A request that stalls for longer than its session lock lasts can wake up beside the one that took
// the lock after it (the lock is renewed through the database pool, which an overload can starve).
// Both read the session before either had a payment; only one of their payments may be sent.
func TestPaySessionWithALostLock(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	if err := h.d.System(h.ctx, func(tx db.Tx) error { // otherwise the order_id stops the second one
		_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings = settings || '{"order_id_unique": false}' WHERE id = $1`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id := h.createSession().ID
	stalled, err := h.svc.loadState(h.ctx, h.s, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, id, upiMethod("intent", ""), PayOptions{}); err != nil {
		t.Fatal(err)
	}
	first := h.session(id).PaymentID
	err = h.svc.newPayment(h.ctx, h.s, stalled.cs, upiMethod("intent", ""), false, PayOptions{})
	if ae, ok := apierr.As(err); !ok || ae.Code != "idempotency_request_in_progress" {
		t.Errorf("the stalled request: %v, want in progress", err)
	}
	if now := h.session(id).PaymentID; now != first {
		t.Errorf("the session's payment changed from %s to %s", first, now)
	}
	var sent int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(DISTINCT a.payment_id) FROM payment_attempts a JOIN payments p ON p.id = a.payment_id
			WHERE p.checkout_session_id = $1`, id).Scan(&sent)
	}); err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Errorf("%d payments of one session were sent to a provider, want 1", sent)
	}
}
