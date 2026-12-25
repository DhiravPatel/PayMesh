package subscriptions

import (
	"fmt"
	"testing"
)

// A move to a plan of another frequency: the running month stays as it was paid, and the new
// yearly schedule starts on the next billing date.
func TestFrequencyChange(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe(`,"max_amount":500000`)
	h.run() // period 1: 11 January to 11 February
	path := "/v1/subscriptions/" + id
	yearly, weekly := h.newPlan(400000, "yearly"), h.newPlan(10000, "weekly")
	h.goTo("2027-01-27T10:00:00+05:30")

	pv := h.call(200, "GET", path+"/plan_change_preview?plan_id="+yearly, "")
	if pv["frequency"] != "yearly" || len(pv["proration"].([]any)) != 0 || pv["next_payment_amount"] != 400000.0 || pv["next_billing_at"] != "2027-02-11T04:30:00.000Z" {
		t.Fatalf("preview %v", pv)
	}
	h.call(400, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, yearly))
	h.call(400, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, weekly)) // a monthly mandate allows no weekly debits
	o := h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, yearly))
	if o["frequency"] != "yearly" || o["amount"] != 400000.0 || o["next_billing_at"] != "2027-02-11T04:30:00.000Z" || o["current_period_end"] != "2027-02-11T04:30:00.000Z" {
		t.Fatalf("after the change: %v", o)
	}
	// Found by the security review of December 2026: the running month was billed monthly, so a
	// prorated change now (yearly to yearly) would price its rest at yearly prices. It waits.
	yearly2 := h.newPlan(480000, "yearly")
	h.call(400, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, yearly2))
	if pv := h.call(200, "GET", path+"/plan_change_preview?plan_id="+yearly2, ""); len(pv["proration"].([]any)) != 0 {
		t.Fatalf("preview prorates across frequencies: %v", pv)
	}
	h.goTo("2027-02-11T10:00:00+05:30")
	h.debits(2)
	c := h.charges(id)[1]
	if c.Amount != 400000 || c.PeriodStart.Std().Format("2006-01-02") != "2027-02-11" || c.PeriodEnd.Std().Format("2006-01-02") != "2028-02-11" {
		t.Fatalf("first yearly charge %+v", c)
	}
	if o := h.get(id); o["next_billing_at"] != "2028-02-11T04:30:00.000Z" || o["cycles"] != 2.0 {
		t.Fatalf("next year: %v", o)
	}
	h.wait(300 * day)
	h.debits(2) // nothing until the year is over
	if ev := h.events(id); ev == "" {
		t.Fatal("no events")
	}

	// Not while paused, nor with a cancellation planned: there is no next period to start from.
	h.call(200, "POST", path+"/pause", "")
	h.call(409, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, h.plan))
	h.call(200, "POST", path+"/resume", "")
	h.call(200, "POST", path+"/cancel", `{"at_period_end":true}`)
	h.call(409, "PATCH", path, fmt.Sprintf(`{"plan_id":%q}`, h.plan))
}
