package webhooks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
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
