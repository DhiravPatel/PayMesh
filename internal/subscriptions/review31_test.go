package subscriptions

import (
	"fmt"
	"testing"
	"time"
)

// Found by the review of coupons, December 2026.

// Defect: a prorated plan change credited the unused time at the plan's full price, though a coupon
// had reduced what the customer paid for the period. A customer with a 100% "once" coupon paid
// nothing, downgraded the next day and got almost the whole price as a credit for later payments.
func TestProrationCreditsWhatTheDiscountLeft(t *testing.T) {
	h := newHarness(t)
	free := h.call(201, "POST", "/v1/coupons", `{"name":"Free month","percent_off":10000,"duration":"once"}`)["id"].(string)
	id := h.subscribe(fmt.Sprintf(`,"max_amount":200000,"coupon":%q`, free))
	h.run() // period 1: 11 January to 11 February, 31 days, paid by the discount
	if c := h.charges(id); len(c) != 1 || c[0].Amount != 0 || c[0].Status != ChargePaid {
		t.Fatalf("%+v", c)
	}
	cheap := h.newPlan(1000, "monthly")
	path := "/v1/subscriptions/" + id
	h.goTo("2027-01-12T10:00:00+05:30") // 30 of 31 days left
	pv := h.call(200, "GET", path+"/plan_change_preview?plan_id="+cheap, "")
	o := h.call(200, "PATCH", path, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, cheap))
	// Nothing was paid for the period, so nothing is credited; 1000 × 30/31 = 967.7 is charged.
	if o["pending_amount"] != 968.0 || pv["proration_amount"] != 968.0 {
		t.Fatalf("pending %v, preview %v", o["pending_amount"], pv)
	}

	// Half off for every payment: 24950 was paid, 24950 × 30/31 = 24145.2 is credited.
	half := h.call(201, "POST", "/v1/coupons", `{"name":"Half","percent_off":5000,"duration":"forever"}`)["id"].(string)
	h.now.Store(t0.UnixNano())
	id2 := h.subscribe(fmt.Sprintf(`,"max_amount":200000,"coupon":%q`, half))
	h.run()
	if c := h.charges(id2); len(c) != 1 || c[0].Amount != 24950 {
		t.Fatalf("%+v", c)
	}
	h.goTo("2027-01-12T10:00:00+05:30")
	o = h.call(200, "PATCH", "/v1/subscriptions/"+id2, fmt.Sprintf(`{"plan_id":%q,"proration":"next_payment"}`, cheap))
	if o["pending_amount"] != float64(-24145+968) {
		t.Fatalf("pending %v", o["pending_amount"])
	}
}

// Defect: max_redemptions beyond the int column's range reached the database and answered 500.
func TestCouponLimitsInRange(t *testing.T) {
	h := newHarness(t)
	h.call(400, "POST", "/v1/coupons", `{"name":"Many","percent_off":100,"duration":"once","max_redemptions":3000000000}`)
}

// Defect: a code that starts like an id ("cpn_spring" for the code CPN_SPRING) was looked up as an
// id and refused, though codes work in any case.
func TestCouponCodeLikeAnID(t *testing.T) {
	h := newHarness(t)
	h.call(201, "POST", "/v1/coupons", `{"code":"CPN_SPRING","name":"Spring","percent_off":1000,"duration":"once"}`)
	id := h.subscribe(`,"coupon":"cpn_spring"`)
	if o := h.get(id); o["coupon_id"] == nil {
		t.Fatalf("%v", o)
	}
}

// Not a defect: the guide says when a coupon's use is given back. A subscription cancelled in its
// trial was never billed, so it gives the use back; one billed once keeps it.
func TestCouponGivenBackBeforeFirstBilling(t *testing.T) {
	h := newHarness(t)
	one := h.call(201, "POST", "/v1/coupons", `{"name":"One","percent_off":1000,"duration":"once","max_redemptions":1}`)["id"].(string)
	plan := h.plan
	h.plan = h.call(201, "POST", "/v1/plans", `{"name":"Trial","amount":1000,"currency":"INR","frequency":"weekly","trial_days":14}`)["id"].(string)
	id := h.subscribe(fmt.Sprintf(`,"coupon":%q`, one))
	h.run()
	h.status(id, StatusActive)
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", `{}`)
	if got := h.call(200, "GET", "/v1/coupons/"+one, ""); got["times_redeemed"] != 0.0 {
		t.Fatalf("%v", got)
	}
	h.plan = plan
	id = h.subscribe(fmt.Sprintf(`,"coupon":%q`, one))
	h.run()
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", `{}`)
	if got := h.call(200, "GET", "/v1/coupons/"+one, ""); got["times_redeemed"] != 1.0 {
		t.Fatalf("%v", got)
	}
}

// Defect: customer e-mails quoted the plan price as the next payment; with a coupon or a pending
// credit the bank is asked for a different amount. nextPayment works it out like chargeLines.
func TestNextPaymentIsWhatTheChargeTakes(t *testing.T) {
	half, left := 5000, 1
	x := &sub{Amount: 49900, CouponID: "cpn_x", CouponLeft: &left}
	x.coupon = &Coupon{ID: "cpn_x", Name: "Half", PercentOff: &half, Duration: DurationOnce}
	for _, c := range []struct {
		pending int64
		want    int64
	}{{0, 24950}, {1000, 25950}, {-30000, 0}} {
		x.PendingAmount = c.pending
		got, err := x.nextPayment(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		_, amount, _ := x.chargeLines(at, at.AddDate(0, 1, 0))
		if *got != c.want || amount != c.want {
			t.Errorf("pending %d: nextPayment %d, chargeLines %d, want %d", c.pending, *got, amount, c.want)
		}
	}
}
