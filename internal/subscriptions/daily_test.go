package subscriptions

import (
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

func TestDailySchedule(t *testing.T) {
	for _, c := range []struct {
		anchor, zone string
		n            int
		want         string
	}{
		{"2027-01-31T10:00:00+05:30", "Asia/Kolkata", 1, "2027-02-01T10:00:00+05:30"},
		{"2028-02-28T10:00:00+05:30", "Asia/Kolkata", 1, "2028-02-29T10:00:00+05:30"},
		{"2027-12-31T23:30:00+05:30", "Asia/Kolkata", 365, "2028-12-30T23:30:00+05:30"},
		// The hour stays the same over a clock change: that day is 23 hours long.
		{"2027-03-27T09:00:00+01:00", "Europe/Berlin", 1, "2027-03-28T09:00:00+02:00"},
	} {
		if got := periodStart(at(c.anchor), "daily", c.zone, c.n); !got.Equal(at(c.want)) {
			t.Errorf("%s daily period %d = %s, want %s", c.anchor, c.n, got, c.want)
		}
	}
	if d := retryDelays("daily"); len(d) != 1 || d[0] != 6*time.Hour {
		t.Errorf("daily retries %v", d)
	}
	for d := 0; d < 40; d++ {
		if closesCycle(at("2027-01-01T10:00:00+05:30").AddDate(0, 0, d), "daily") {
			t.Fatal("a daily plan has no bank cycle to avoid")
		}
	}
	if dailyMandate("daily", sdk.MethodUPI) != "as_presented" || dailyMandate("daily", sdk.MethodCard) != "daily" ||
		dailyMandate("monthly", sdk.MethodUPI) != "monthly" {
		t.Error("dailyMandate")
	}
	x := &sub{Timezone: "Asia/Kolkata", Frequency: "daily"}
	if got := x.dates(at("2027-01-12T10:00:00+05:30"), at("2027-01-13T10:00:00+05:30")); got != "12 Jan 2027" {
		t.Errorf("one day: %q", got)
	}
	if got := x.dates(at("2027-01-12T00:00:00+05:30"), at("2027-01-13T00:00:00+05:30")); got != "12 Jan 2027" {
		t.Errorf("one day from midnight: %q", got)
	}
	if got := x.dates(at("2027-01-12T10:00:00+05:30"), at("2027-01-19T10:00:00+05:30")); got != "12 Jan – 19 Jan 2027" {
		t.Errorf("a week: %q", got)
	}
}

// A daily plan bills every day at the same hour; paid by UPI its mandate is as_presented, so no bank
// cycle moves a debit, and a failed debit is tried again once, six hours later.
func TestDailyPlan(t *testing.T) {
	h := newHarness(t)
	h.plan = h.newPlan(4900, "daily")
	id := h.subscribe(`,"total_cycles":4`)
	var freq string
	var cycles bool
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT m.frequency, s.bank_cycles FROM subscriptions s JOIN mandates m ON m.id = s.mandate_id AND m.tenant_id = s.tenant_id
			WHERE s.id=$1 AND s.tenant_id=$2 AND s.environment=$3`, id, h.sc.TenantID, h.sc.Environment).Scan(&freq, &cycles)
	}))
	if freq != "as_presented" || cycles {
		t.Fatalf("mandate of a daily UPI plan: %s, bank cycles %v", freq, cycles)
	}
	h.run()
	h.debits(1)
	if o := h.status(id, StatusActive); o["next_billing_at"] != "2027-01-12T04:30:00.000Z" || o["frequency"] != "daily" {
		t.Fatalf("after the first day: %v", o)
	}
	h.goTo("2027-01-12T09:59:00+05:30")
	h.debits(1)
	h.goTo("2027-01-12T10:00:00+05:30")
	h.debits(2)
	c := h.charges(id)[1]
	if len(c.Lines) == 0 || c.Lines[0].Description != "Gold (12 Jan 2027)" || c.Amount != 4900 {
		t.Fatalf("second day's charge %+v", c)
	}

	// The third day fails, is retried six hours later, the same day, and is paid.
	h.p.result = declined(sdk.FailInsufficientFunds)
	h.goTo("2027-01-13T10:00:00+05:30")
	h.debits(3)
	h.status(id, StatusPastDue)
	c = h.charges(id)[2]
	if c.Status != ChargeRetrying || c.NextAttemptAt == nil || !c.NextAttemptAt.Std().Equal(at("2027-01-13T16:00:00+05:30")) {
		t.Fatalf("failed day %+v", c)
	}
	h.p.result = ok
	h.goTo("2027-01-13T15:59:00+05:30")
	h.debits(3)
	h.goTo("2027-01-13T16:00:00+05:30")
	h.debits(4)
	h.status(id, StatusActive)

	// The fourth day fails twice: no second retry, billing stops until it is settled.
	h.p.result = declined(sdk.FailInsufficientFunds)
	h.goTo("2027-01-14T10:00:00+05:30")
	h.goTo("2027-01-14T16:00:00+05:30")
	h.goTo("2027-01-16T10:00:00+05:30")
	h.debits(6)
	h.status(id, StatusUnpaid)
	if c := h.charges(id)[3]; c.Status != ChargeUnpaid || c.Attempts != 2 {
		t.Fatalf("fourth day %+v", c)
	}
}

// A daily plan cannot use a UPI mandate with bank cycles: its debits would be taken a day late, in
// the next day's cycle.
func TestDailyPlanRefusesCycledUPIMandate(t *testing.T) {
	h := newHarness(t)
	h.plan = h.newPlan(4900, "daily")
	for _, f := range []string{"daily", "as_presented"} {
		m, err := h.e.CreateMandate(h.ctx, h.sc, payments.CreateMandateParams{CustomerID: h.customer, Method: sdk.PaymentMethod{Type: sdk.MethodUPI},
			AmountRule: "max", MaxAmount: 10000, Currency: "INR", Frequency: f})
		h.must(err)
		o := h.call(0, "POST", "/v1/subscriptions", `{"customer_id":"`+h.customer+`","plan_id":"`+h.plan+`","mandate_id":"`+m.ID+`"}`)
		switch f {
		case "daily":
			if msg, _ := o["error"].(map[string]any)["message"].(string); !strings.Contains(msg, "as_presented UPI mandate") {
				t.Errorf("daily UPI mandate: %v", o)
			}
		default:
			if o["status"] != "incomplete" {
				t.Errorf("as_presented UPI mandate: %v", o)
			}
		}
	}
	h.call(201, "POST", "/v1/plans", `{"name":"x","amount":100,"currency":"INR","frequency":"daily"}`)
	if o := h.call(400, "POST", "/v1/plans", `{"name":"x","amount":100,"currency":"INR","frequency":"fortnightly"}`); !strings.Contains(o["error"].(map[string]any)["message"].(string), "daily, weekly") {
		t.Errorf("bad frequency: %v", o)
	}
}
