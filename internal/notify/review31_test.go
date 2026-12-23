package notify

import (
	"strings"
	"testing"
	"time"
)

// Review 31: subscription e-mails quoted the plan price as the next payment even when a coupon or a
// credit made the next payment smaller, which misstates what the customer's bank will be asked for.
func TestSubscriptionMailQuotesNextPayment(t *testing.T) {
	on := time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)
	next := int64(24950)
	base := Subscription{To: "a@example.com", Tenant: "Shop", Plan: "Pro", Amount: 49900, Currency: "INR", Timezone: "Asia/Kolkata", Next: &next}
	for name, c := range map[string]struct {
		in   Subscription
		want []string
	}{
		"starts":    {Subscription{StartsAt: &on}, []string{"for INR 499.00", "The first payment, of INR 249.50, is due on 5 January 2027"}},
		"continues": {Subscription{Continues: &on}, []string{"The next payment of INR 249.50 is due"}},
		"new price": {Subscription{NewPrice: &on}, []string{"costs INR 499.00 from 5 January 2027", "the next payment is INR 249.50"}},
	} {
		in := base
		in.StartsAt, in.Continues, in.NewPrice = c.in.StartsAt, c.in.Continues, c.in.NewPrice
		msg, err := in.message()
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(msg.Text, w) {
				t.Errorf("%s: %q missing from %q", name, w, msg.Text)
			}
		}
	}
	// Without a discount the e-mails read as before.
	in := base
	in.Next, in.NewPrice = &in.Amount, &on
	msg, err := in.message()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.Text, "discount") {
		t.Errorf("no discount, but: %q", msg.Text)
	}
}

// A daily plan asks for approval "every day", and its failed payment is retried the same day, so the
// e-mail says at what time.
func TestDailySubscriptionMail(t *testing.T) {
	retry := time.Date(2027, 1, 13, 10, 30, 0, 0, time.UTC)
	in := Subscription{To: "a@example.com", Tenant: "Dairy", Plan: "Milk", Amount: 4900, Currency: "INR", Frequency: "daily",
		Timezone: "Asia/Kolkata", URL: "https://pay.example/approve"}
	msg, err := in.message()
	if err != nil || !strings.Contains(msg.Text, "INR 49.00 every day for: Milk") {
		t.Fatalf("approval: %q %v", msg.Text, err)
	}
	in.Failed, in.RetryAt, in.URL = true, &retry, ""
	if msg, err = in.message(); err != nil || !strings.Contains(msg.Text, "tried again on 13 January 2027 at 16:00") {
		t.Fatalf("failed: %q %v", msg.Text, err)
	}
	in.Frequency = "monthly"
	if msg, _ = in.message(); strings.Contains(msg.Text, " at 16:00") {
		t.Fatalf("monthly retry quotes a time: %q", msg.Text)
	}
}
