package subscriptions

import (
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/payments"
)

// lastDebitMandate is the PayMesh mandate id of the newest debit the provider received.
func (h *harness) lastDebitMandate() string {
	h.t.Helper()
	h.p.mu.Lock()
	defer h.p.mu.Unlock()
	if len(h.p.debits) == 0 {
		h.t.Fatal("no debit")
	}
	return h.p.debits[len(h.p.debits)-1].Mandate.MandateID
}

func pending(o map[string]any) map[string]any {
	p, _ := o["pending_mandate"].(map[string]any)
	return p
}

// A customer moves their subscription to a new mandate: the old one is debited until the new one
// is approved, then the new one, and the old one (made for the subscription) is revoked.
func TestMandateChange(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	h.debits(1)
	old := h.get(id)["mandate_id"].(string)

	h.goTo("2027-02-07T10:00:00+05:30") // the approval window (a week) spans the next billing date
	o := h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"},"max_amount":60000}`)
	p := pending(o)
	if p == nil || p["id"] == old || !strings.Contains(fmt.Sprint(p["checkout_url"]), "/checkout/mandate/") || p["approve_by"] != "2027-02-14T04:30:00.000Z" ||
		o["mandate_id"] != old || o["status"] != StatusActive {
		t.Fatalf("change started: %v", o)
	}
	next := p["id"].(string)
	m, err := h.e.GetMandate(h.ctx, h.sc, next)
	h.must(err)
	if m.MaxAmount != 60000 || m.Frequency != "monthly" || m.CustomerID != h.customer {
		t.Fatalf("new mandate: %+v", m)
	}

	// Not approved yet: the next period is debited on the old mandate.
	h.goTo("2027-02-11T10:00:00+05:30")
	h.debits(2)
	if got := h.lastDebitMandate(); got != old {
		t.Fatalf("debited %s before the approval, want %s", got, old)
	}

	h.setMandate(map[string]any{"mandate_id": next}, sdk.MandateActive)
	o = h.get(id)
	if o["mandate_id"] != next || pending(o) != nil || o["status"] != StatusActive {
		t.Fatalf("after the approval: %v", o)
	}
	h.p.mu.Lock()
	revokedBefore := h.p.revoked
	h.p.mu.Unlock()
	h.run() // the old mandate is revoked (no debit was in flight)
	h.p.mu.Lock()
	revoked := h.p.revoked - revokedBefore
	h.p.mu.Unlock()
	if revoked != 1 {
		t.Fatalf("%d mandates revoked, want the old one", revoked)
	}
	if got, err := h.e.GetMandate(h.ctx, h.sc, old); err != nil || got.Status != sdk.MandateRevoked {
		t.Fatalf("old mandate: %+v %v", got, err)
	}
	if h.get(id)["status"] != StatusActive {
		t.Fatal("revoking the old mandate ended the subscription")
	}
	h.goTo("2027-03-11T10:00:00+05:30")
	h.debits(3)
	if got := h.lastDebitMandate(); got != next {
		t.Fatalf("debited %s after the move, want %s", got, next)
	}
	if ev := h.events(id); !strings.Contains(ev, "updated updated") {
		t.Fatalf("events: %s", ev)
	}
}

// A move can be called off, runs out after a week, and refuses what cannot work.
func TestMandateChangeCancelExpiryAndRefusals(t *testing.T) {
	h := newHarness(t)
	incomplete := h.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"}}`, h.customer, h.plan))
	h.call(409, "POST", "/v1/subscriptions/"+incomplete["id"].(string)+"/mandate_change", `{"method":{"type":"upi"}}`)

	id := h.subscribe("")
	h.run()
	cur := h.get(id)["mandate_id"].(string)
	h.call(400, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{}`)
	h.call(400, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, cur))
	h.call(400, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"},"max_amount":100}`)
	h.call(409, "POST", "/v1/subscriptions/"+id+"/mandate_change/cancel", `{}`)

	// The mandate of another subscription cannot be taken.
	other := h.subscribe("")
	h.call(400, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, h.get(other)["mandate_id"]))

	// Called off: the new mandate is withdrawn.
	first := pending(h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"}}`))["id"].(string)
	// A second move replaces the first one.
	second := pending(h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"}}`))["id"].(string)
	if second == first {
		t.Fatal("the second move kept the first mandate")
	}
	o := h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change/cancel", `{}`)
	if pending(o) != nil || o["mandate_id"] != cur {
		t.Fatalf("after the cancel: %v", o)
	}
	h.run()
	for _, mid := range []string{first, second} {
		m, err := h.e.GetMandate(h.ctx, h.sc, mid)
		h.must(err)
		if m.RevokeRequestedAt == nil && m.Status != sdk.MandateRevoked {
			t.Fatalf("mandate %s of a move given up: %+v", mid, m)
		}
	}
	// Approved after all: it is revoked, the subscription stays where it is.
	h.setMandate(map[string]any{"mandate_id": second}, sdk.MandateActive)
	h.run()
	if h.get(id)["mandate_id"] != cur {
		t.Fatal("a withdrawn mandate became the subscription's")
	}

	// Not approved within a week: the move ends by itself.
	third := pending(h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"}}`))["id"].(string)
	h.wait(changeWindow + time.Minute)
	h.run() // the withdrawal queued by the sweep
	if o := h.get(id); pending(o) != nil || o["mandate_id"] != cur || o["status"] != StatusActive {
		t.Fatalf("after the window: %v", o)
	}
	if m, _ := h.e.GetMandate(h.ctx, h.sc, third); m.RevokeRequestedAt == nil && m.Status != sdk.MandateRevoked {
		t.Fatalf("mandate of an expired move: %+v", m)
	}
}

// The customer ends the old mandate before approving the new one: the subscription waits, paused,
// and goes on once the new one is approved. A mandate the merchant gave is not revoked by PayMesh.
func TestMandateChangeOldMandateEndsFirst(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	old := h.get(id)["mandate_id"].(string)
	next := pending(h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"}}`))["id"].(string)

	h.setMandate(map[string]any{"mandate_id": old}, sdk.MandateRevoked)
	if o := h.get(id); o["status"] != StatusPaused || o["pause_reason"] != "mandate" || pending(o)["id"] != next {
		t.Fatalf("old mandate revoked during the move: %v", o)
	}
	h.setMandate(map[string]any{"mandate_id": next}, sdk.MandateActive)
	if o := h.get(id); o["status"] != StatusActive || o["mandate_id"] != next {
		t.Fatalf("new mandate approved: %v", o)
	}

	// A mandate of the merchant's own, already approved: the move is immediate.
	given, err := h.e.CreateMandate(h.ctx, h.sc, payments.CreateMandateParams{CustomerID: h.customer, Method: sdk.PaymentMethod{Type: sdk.MethodUPI},
		AmountRule: "max", MaxAmount: 49900, Currency: "INR", Frequency: "monthly"})
	h.must(err)
	h.setMandate(map[string]any{"mandate_id": given.ID}, sdk.MandateActive)
	o := h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, given.ID))
	if o["mandate_id"] != given.ID || pending(o) != nil {
		t.Fatalf("move to an active mandate: %v", o)
	}
	h.run()
	if m, _ := h.e.GetMandate(h.ctx, h.sc, next); m.Status != sdk.MandateRevoked {
		t.Fatalf("the mandate made for the move before: %s", m.Status)
	}
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", `{}`)
	h.run()
	if m, _ := h.e.GetMandate(h.ctx, h.sc, given.ID); m.Status != sdk.MandateActive {
		t.Fatalf("the merchant's mandate after the cancel: %s", m.Status)
	}
}

// The old mandate is gone and the new one is never approved: the subscription ends when the week
// for the approval is over.
func TestMandateChangeNeverApprovedAfterTheOldEnds(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	old := h.get(id)["mandate_id"].(string)
	h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"}}`)
	h.setMandate(map[string]any{"mandate_id": old}, sdk.MandateRevoked)
	h.wait(changeWindow + time.Minute)
	if o := h.get(id); o["status"] != StatusCancelled || o["cancellation_reason"] != "mandate_revoked" || pending(o) != nil {
		t.Fatalf("after the window: %v", o)
	}
}

// Found by the security review of December 2026: a mandate a subscription is moving to is its own,
// a move back to the old mandate keeps it, the new mandate must cover what a prorated change still
// owes, and a subscription paused for a move that is called off does not stay paused for ever.
func TestMandateChangeReview(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":100000`)
	h.run()
	old := h.get(id)["mandate_id"].(string)

	next := pending(h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"}}`))["id"].(string)
	// The same pending mandate again, and a new subscription on it, are refused.
	h.call(400, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, next))
	h.call(400, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"mandate_id":%q}`, h.customer, h.plan, next))
	h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change/cancel", `{}`)
	h.run()

	// The new mandate covers the price and what the prorated change owes (80000 + 14565).
	dearer := h.newPlan(80000, "monthly")
	h.goTo("2027-01-27T10:00:00+05:30")
	if o := h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer)); o["pending_amount"] != 14565.0 {
		t.Fatalf("plan change: %v", o)
	}
	h.call(400, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"},"max_amount":80000}`)
	small, err := h.e.CreateMandate(h.ctx, h.sc, payments.CreateMandateParams{CustomerID: h.customer, Method: sdk.PaymentMethod{Type: sdk.MethodUPI},
		AmountRule: "max", MaxAmount: 80000, Currency: "INR", Frequency: "as_presented"})
	h.must(err)
	h.setMandate(map[string]any{"mandate_id": small.ID}, sdk.MandateActive)
	h.call(422, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, small.ID))

	// Moved to the merchant's mandate and straight back: the old one, made for the subscription, stays
	// and is still the subscription's to revoke.
	given, err := h.e.CreateMandate(h.ctx, h.sc, payments.CreateMandateParams{CustomerID: h.customer, Method: sdk.PaymentMethod{Type: sdk.MethodUPI},
		AmountRule: "max", MaxAmount: 100000, Currency: "INR", Frequency: "monthly"})
	h.must(err)
	h.setMandate(map[string]any{"mandate_id": given.ID}, sdk.MandateActive)
	if o := h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, given.ID)); o["mandate_id"] != given.ID {
		t.Fatalf("move to the merchant's mandate: %v", o)
	}
	if o := h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", fmt.Sprintf(`{"mandate_id":%q}`, old)); o["mandate_id"] != old {
		t.Fatalf("move back: %v", o)
	}
	h.run() // the revocation queued by the first move finds the mandate in use
	if m, _ := h.e.GetMandate(h.ctx, h.sc, old); m.Status != sdk.MandateActive || m.RevokeRequestedAt != nil {
		t.Fatalf("the mandate moved back to: %+v", m)
	}
	if m, _ := h.e.GetMandate(h.ctx, h.sc, given.ID); m.Status != sdk.MandateActive {
		t.Fatalf("the merchant's mandate: %s", m.Status)
	}

	// The old mandate ends during a move, which is then called off: nothing is left to debit.
	h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change", `{"method":{"type":"upi"},"max_amount":100000}`)
	h.setMandate(map[string]any{"mandate_id": old}, sdk.MandateRevoked)
	h.status(id, StatusPaused)
	if o := h.call(200, "POST", "/v1/subscriptions/"+id+"/mandate_change/cancel", `{}`); o["status"] != StatusCancelled || o["cancellation_reason"] != "mandate_revoked" {
		t.Fatalf("move called off with no mandate left: %v", o)
	}
}
