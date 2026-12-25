package subscriptions

import (
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/payments"
)

// An upgrade in the middle of a period: the unused time is credited, the rest charged at the new
// price, both with the next payment. A downgrade whose credit is larger than a payment pays it, and
// the rest carries over.
func TestProration(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":100000`)
	h.run() // period 1: 11 January to 11 February, 31 days, at 49900
	path := "/v1/subscriptions/" + id
	dearer, cheap := h.newPlan(80000, "monthly"), h.newPlan(1000, "monthly")
	h.goTo("2027-01-27T10:00:00+05:30") // 15 days left
	// 49900 × 15/31 = 24145.2 and 80000 × 15/31 = 38709.7
	pv := h.call(200, "GET", path+"/plan_change_preview?plan_id="+dearer, "")
	if pv["proration_amount"] != 14565.0 || pv["next_payment_amount"] != 94565.0 || len(pv["proration"].([]any)) != 2 {
		t.Fatalf("preview %v", pv)
	}
	h.call(400, "PATCH", path, `{"proration":"next_payment"}`)
	h.call(200, "PATCH", path, `{"proration":"none","metadata":{"k":"v"}}`)
	if pv := h.call(200, "GET", path+"/plan_change_preview?plan_id="+h.plan, ""); len(pv["proration"].([]any)) != 0 {
		t.Fatalf("the same plan: %v", pv)
	}
	h.call(422, "GET", path+"/plan_change_preview?plan_id="+h.newPlan(990000, "monthly"), "") // over the mandate's limit
	h.call(400, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"later"}`, dearer))
	o := h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
	if o["pending_amount"] != 14565.0 || len(o["pending_lines"].([]any)) != 2 || o["amount"] != 80000.0 {
		t.Fatalf("%v", o)
	}
	h.goTo("2027-02-11T10:00:00+05:30")
	c := h.charges(id)[1]
	if c.Amount != 94565 || len(c.Lines) != 3 || c.Lines[0].Amount != 80000 || c.Lines[1].Amount != -24145 || c.Lines[2].Amount != 38710 {
		t.Fatalf("charge %+v", c)
	}
	p, err := h.e.Get(h.ctx, h.sc, c.PaymentID, payments.Expand{})
	if err != nil || p.Amount != 94565 {
		t.Fatalf("debit %+v %v", p, err)
	}
	if o = h.get(id); o["pending_amount"] != 0.0 || len(o["pending_lines"].([]any)) != 0 {
		t.Fatalf("after the payment %v", o)
	}

	// Period 2: 11 February to 11 March, 28 days. One day later, down to 1000: 80000 × 27/28 = 77142.9
	// credited, 1000 × 27/28 = 964.3 charged.
	h.goTo("2027-02-12T10:00:00+05:30")
	h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, cheap))
	h.goTo("2027-03-11T10:00:00+05:30")
	h.debits(2) // the credit pays period 3
	c = h.charges(id)[2]
	if c.Amount != 0 || c.Status != ChargePaid || c.PaymentID != "" || len(c.Lines) != 4 || c.Lines[3].Amount != 75179 {
		t.Fatalf("charge %+v", c)
	}
	if o = h.status(id, StatusActive); o["pending_amount"] != -75179.0 {
		t.Fatalf("carried %v", o)
	}
	h.goTo("2027-04-11T10:00:00+05:30")
	if c = h.charges(id)[3]; c.Amount != 0 || h.get(id)["pending_amount"] != -74179.0 {
		t.Fatalf("charge %+v", c)
	}
	h.debits(2)

	// A change without proration keeps the price the period is paid at: the credit of a later
	// prorated change is that price.
	id2 := h.subscribe(`,"max_amount":200000`)
	h.run()
	path2 := "/v1/subscriptions/" + id2
	h.call(200, "PATCH", path2, fmt.Sprintf(`{"plan_id":%q}`, cheap))
	o = h.call(200, "PATCH", path2, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
	lines := o["pending_lines"].([]any)
	if len(lines) != 2 || !strings.HasPrefix(lines[0].(map[string]any)["description"].(string), "Unused time on Gold (") || lines[0].(map[string]any)["amount"].(float64) > -40000 {
		t.Fatalf("%v", o)
	}
	_ = time.Second
}

func TestShare(t *testing.T) {
	start := time.Date(2027, 1, 11, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 31)
	for _, c := range []struct {
		now  time.Time
		want int64
	}{{start, 49900}, {end, 0}, {start.AddDate(0, 0, 16), 24145}, {start.Add(-time.Hour), 49900}, {end.Add(time.Hour), 0}} {
		if got := share(49900, start, end, c.now); got != c.want {
			t.Errorf("share at %v = %d, want %d", c.now, got, c.want)
		}
	}
}

// Found by the review of proration, December 2026.

// A credit that pays the last payment ends the subscription.
func TestCreditPaysLastPayment(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":100000,"total_cycles":2`)
	h.run()
	cheap := h.newPlan(1000, "monthly")
	h.goTo("2027-01-12T10:00:00+05:30")
	h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, cheap))
	h.goTo("2027-02-11T10:00:00+05:30")
	h.run()
	if o := h.get(id); o["status"] != StatusCompleted || h.p.revoked != 1 {
		t.Fatalf("status %v, revoked %d", o["status"], h.p.revoked)
	}
}

// A subscription billed before the period's price was kept: the credit is still at the price paid.
func TestPeriodPriceOfOlderSubscriptions(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":200000`)
	h.run()
	h.system(`UPDATE subscriptions SET period_amount=NULL, period_plan=NULL WHERE id=$1`, id)
	cheap, dearer := h.newPlan(1000, "monthly"), h.newPlan(80000, "monthly")
	h.goTo("2027-01-27T10:00:00+05:30")
	h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q}`, cheap))
	if o := h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer)); o["pending_amount"] != 14565.0 {
		t.Fatalf("%v", o)
	}
}

// Nothing is prorated without a next payment, or for a period that was not paid; and a pending
// difference keeps the next payment.
func TestProrationRefused(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":200000`)
	h.run()
	dearer := h.newPlan(80000, "monthly")
	path := "/v1/subscriptions/" + id
	h.goTo("2027-01-12T10:00:00+05:30")
	h.call(200, "POST", path+"/cancel", `{"at_period_end":true}`)
	h.call(409, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
	h.call(200, "PATCH", path, `{"cancel_at_period_end":false}`)
	h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
	h.call(400, "PATCH", path, `{"total_cycles":1}`)

	h.p.result = declined(sdk.FailExpiredCard)
	id2 := h.subscribe(`,"max_amount":200000`)
	h.run()
	h.status(id2, StatusUnpaid)
	h.call(409, "PATCH", "/v1/subscriptions/"+id2, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
}

// A UPI period billed a day early is prorated as a whole.
func TestProrationOfPeriodBilledEarly(t *testing.T) {
	h := newHarness(t)
	h.now.Store(at("2027-01-30T10:00:00+05:30").UnixNano())
	id := h.subscribe(`,"max_amount":200000`)
	h.run()
	dearer := h.newPlan(80000, "monthly")
	h.goTo("2027-02-27T10:00:00+05:30")
	if o := h.call(200, "PATCH", "/v1/subscriptions/"+id, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer)); o["pending_amount"] != 30100.0 {
		t.Fatalf("%v", o)
	}
}

// An upgrade owed with the next payment, then a cancellation at the end of the period: the next
// payment never comes, so what the upgrade owes is taken on the last day, before the end.
func TestProrationOwedAtCancellation(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":100000`)
	h.run()
	path := "/v1/subscriptions/" + id
	dearer := h.newPlan(80000, "monthly")
	h.goTo("2027-01-27T10:00:00+05:30")
	h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
	if c := h.post(id, "cancel", "later", h.e.PageToken(id)); c != 303 {
		t.Fatalf("customer cancel: %d", c)
	}
	h.goTo("2027-02-11T10:00:00+05:30")
	h.debits(2)
	list := h.charges(id)
	c := list[len(list)-1]
	if c.Amount != 14565 || len(c.Lines) != 2 || c.Status != ChargePaid {
		t.Fatalf("closing charge %+v", c)
	}
	o := h.get(id)
	if o["status"] != StatusCancelled || o["cancellation_reason"] != "requested_by_customer" || o["pending_amount"] != 0.0 {
		t.Fatalf("after the closing charge: %v", o)
	}
	h.wait(40 * day)
	h.debits(2)

	// The merchant's cancellation at the period end collects it too, and while the last payment is
	// open nothing can be changed or taken back.
	id = h.subscribe(`,"max_amount":200000`)
	h.run()
	path = "/v1/subscriptions/" + id
	h.wait(10 * day)
	h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, dearer))
	h.call(200, "POST", path+"/cancel", `{"at_period_end":true}`)
	h.p.mu.Lock()
	h.p.result = processing // the debit stays open
	h.p.mu.Unlock()
	h.wait(25 * day)
	if o := h.get(id); o["status"] == StatusCancelled || o["next_billing_at"] != nil || o["cancel_at_period_end"] != true {
		t.Fatalf("while the closing charge is open: %v", o)
	}
	h.call(409, "PATCH", path, `{"cancel_at_period_end":false}`)
	h.call(409, "POST", path+"/pause", "")
	h.call(200, "PATCH", path, `{"metadata":{"k":"v"}}`)
	list = h.charges(id)
	h.resolve(list[len(list)-1].PaymentID, ok)
	if o := h.get(id); o["status"] != StatusCancelled || o["cancellation_reason"] != "requested_by_merchant" {
		t.Fatalf("after the closing charge was paid: %v", o)
	}
}
