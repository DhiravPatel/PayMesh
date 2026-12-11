package webhooks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// A merchant with a large backlog must not delay the deliveries of the others.
func TestClaimTakesTurnsBetweenEndpoints(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(&receiver{})
	defer srv.Close()
	busy, _ := h.createEndpoint(srv.URL, "payment.*")
	quiet, _ := h.createEndpoint(srv.URL, "refund.*")
	for i := range 150 {
		h.emit("payment.created", fmt.Sprintf("pay_%d", i), 1)
	}
	if _, err := h.s.DispatchOnce(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.advance(time.Second) // the refund is the newest by far
	h.emit("refund.succeeded", "rfd_1", 1)
	if _, err := h.s.DispatchOnce(h.ctx); err != nil {
		t.Fatal(err)
	}
	per := func(n int) (map[string]int, bool) {
		t.Helper()
		got, more, err := h.s.claimDeliveries(h.ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, c := range got {
			out[c.EndpointID]++
		}
		return out, more
	}
	if got, more := per(32); got[quiet] != 1 || got[busy] != maxEndpointConcurrency || !more {
		t.Fatalf("claimed %v, more %v; want 1 for the quiet endpoint and %d for the busy one, with more due", got, more, maxEndpointConcurrency)
	}
	// An endpoint whose latest delivery failed gets two slots until one succeeds.
	h.exec(`UPDATE webhook_deliveries SET claimed_until = NULL`)
	h.exec(`UPDATE webhook_endpoints SET failing_since = now() WHERE id = $1`, busy)
	if got, _ := per(32); got[busy] != failingConcurrency || got[quiet] != 1 {
		t.Fatalf("claimed %v while the busy endpoint fails, want %d of it", got, failingConcurrency)
	}
}

// The pump used to sleep half a second after every batch that reached the limit of an endpoint:
// 20 deliveries a second, however fast the merchant answered.
func TestPumpDoesNotSleepWhileDeliveriesAreDue(t *testing.T) {
	h := newHarness(t)
	const events = 120
	var n atomic.Int64
	all := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if n.Add(1) == events {
			close(all)
		}
	}))
	defer srv.Close()
	h.createEndpoint(srv.URL, "payment.*")
	for i := range events {
		h.emit("payment.created", fmt.Sprintf("pay_%d", i), 1)
	}
	if _, err := h.s.DispatchOnce(h.ctx); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- h.s.runDeliveryPump(h.ctx) }()
	select {
	case <-all:
	case <-time.After(30 * time.Second):
	}
	took := time.Since(start)
	h.s.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// 120 deliveries took 6 s with the sleep.
	if n.Load() != events || took > 4*time.Second {
		t.Fatalf("%d of %d delivered in %s", n.Load(), events, took)
	}
}

// An endpoint deleted while the dispatcher fans events out used to fail the whole batch with a
// foreign key violation: the events of every tenant then waited for the job's retry. Seen in a
// 400 requests/s load test when the test deleted its endpoint at the end.
func TestDispatchWhileEndpointIsDeleted(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(&receiver{})
	defer srv.Close()
	gone, _ := h.createEndpoint(srv.URL, "payment.*")
	kept, _ := h.createEndpoint(srv.URL, "payment.*")
	h.emit("payment.created", "pay_1", 1)

	// The merchant's DELETE is under way: its transaction has removed the row but not committed.
	tx, err := h.d.Pool.Begin(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(h.ctx) }()
	if _, err := tx.Exec(h.ctx, `SELECT set_config('app.tenant_id', $1, true), set_config('app.environment', $2, true)`, h.sc.TenantID, h.sc.Environment); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(h.ctx, `DELETE FROM webhook_endpoints WHERE id = $1 AND tenant_id = $2`, gone, h.sc.TenantID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := h.s.DispatchOnce(h.ctx); done <- err }()
	time.Sleep(300 * time.Millisecond) // the dispatcher reaches the deleted endpoint and waits for the merchant's transaction
	if err := tx.Commit(h.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dispatch failed because an endpoint was deleted meanwhile: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("dispatch did not finish")
	}
	var forKept, forGone, undispatched int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT (SELECT count(*) FROM webhook_deliveries WHERE endpoint_id = $1), (SELECT count(*) FROM webhook_deliveries WHERE endpoint_id = $2),
			(SELECT count(*) FROM outbox_events WHERE dispatched_at IS NULL)`, kept, gone).Scan(&forKept, &forGone, &undispatched)
	}); err != nil {
		t.Fatal(err)
	}
	if forKept != 1 || forGone != 0 || undispatched != 0 {
		t.Fatalf("deliveries: %d for the remaining endpoint, %d for the deleted one, %d events left undispatched; want 1, 0, 0", forKept, forGone, undispatched)
	}
}
