package subscriptions

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/paymesh/paymesh/internal/payments"
)

// The credit an ended subscription had left is refunded from its payments, newest first, never more
// than the credit, within the caller's refund limits; a refund that fails gives that part back.
func TestRefundCredit(t *testing.T) {
	h := newHarness(t)
	var limit *int64
	h.svc.SetRefundControls(func(_ *http.Request, rp *payments.RefundParams) error {
		rp.ActorID, rp.RefundLimit = "key_credit", limit
		return nil
	})
	id := h.subscribe(`,"max_amount":100000`)
	h.run() // period 1, 11 January
	h.goTo("2027-02-11T10:00:00+05:30")
	h.debits(2)
	cs := h.charges(id)
	older, newer := cs[0].PaymentID, cs[1].PaymentID
	if older == "" || newer == "" || cs[1].Status != ChargePaid {
		t.Fatalf("charges: %+v %+v", cs[0], cs[1])
	}
	path := "/v1/subscriptions/" + id

	// A move to a cheaper plan gives a credit, which pays the next payments while the subscription lives.
	h.goTo("2027-02-25T10:00:00+05:30")
	o := h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, h.newPlan(1000, "monthly")))
	credit := -int64(o["pending_amount"].(float64))
	if credit <= 0 || o["refundable_credit"] != 0.0 {
		t.Fatalf("after the downgrade: %v", o)
	}
	h.call(409, "POST", path+"/refund_credit", `{}`)

	// Cancelled: the credit can be refunded.
	h.call(200, "POST", path+"/cancel", `{}`)
	if o = h.get(id); o["status"] != StatusCancelled || int64(o["refundable_credit"].(float64)) != credit {
		t.Fatalf("after the cancel: %v (credit %d)", o, credit)
	}
	h.call(422, "POST", path+"/refund_credit", fmt.Sprintf(`{"amount":%d}`, credit+1))
	h.call(400, "POST", path+"/refund_credit", `{"amount":0}`)
	h.call(400, "POST", path+"/refund_credit", `{"reason":"because"}`)

	// The newest payment was refunded in full by hand: the credit comes from the older one.
	_, err := h.e.CreateRefund(h.ctx, h.sc, payments.RefundParams{PaymentID: newer})
	h.must(err)
	r := h.call(200, "POST", path+"/refund_credit", `{"amount":1000}`)
	refunds := r["refunds"].([]any)
	if r["amount"] != 1000.0 || len(refunds) != 1 || refunds[0].(map[string]any)["payment_id"] != older ||
		int64(r["refundable_credit"].(float64)) != credit-1000 || r["object"] != "subscription_credit_refund" {
		t.Fatalf("first credit refund: %v", r)
	}
	first := refunds[0].(map[string]any)["id"].(string)
	if md := refunds[0].(map[string]any)["metadata"].(map[string]any); md["subscription_id"] != id {
		t.Fatalf("refund metadata: %v", md)
	}

	// The caller's refund limit applies.
	small := int64(500)
	limit = &small
	h.call(0, "POST", path+"/refund_credit", `{}`)
	if o = h.get(id); int64(o["refundable_credit"].(float64)) != credit-1000 {
		t.Fatalf("a refund over the limit counted: %v", o)
	}
	limit = nil

	// The rest; then nothing is left.
	if r = h.call(200, "POST", path+"/refund_credit", `{}`); int64(r["amount"].(float64)) != credit-1000 || r["refundable_credit"] != 0.0 {
		t.Fatalf("the rest: %v", r)
	}
	h.call(409, "POST", path+"/refund_credit", `{}`)

	// A refund that failed at the provider gives its part of the credit back.
	h.system(`UPDATE refunds SET status='failed' WHERE id=$1`, first)
	if o = h.get(id); o["refundable_credit"] != 1000.0 {
		t.Fatalf("after a failed refund: %v", o)
	}
	if ev := h.events(id); ev == "" {
		t.Fatal("no events")
	}
}
