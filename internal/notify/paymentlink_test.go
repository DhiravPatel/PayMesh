package notify

import (
	"strings"
	"testing"
)

// A reminder says so in its subject; a link paid in parts asks for what is still due.
func TestPaymentLinkMessages(t *testing.T) {
	base := PaymentLink{To: "a@example.com", Tenant: "Shop", Amount: "₹600.00", Description: "Rent", URL: "https://pay.example/pay/x"}
	m := base.message()
	if !strings.Contains(m.Subject, "sent you a payment request") || !strings.Contains(m.Text, "Shop asks you to pay ₹600.00 for: Rent.") ||
		strings.Contains(m.Text, "parts") {
		t.Fatalf("first e-mail: %q %q", m.Subject, m.Text)
	}
	r := base
	r.Reminder, r.Partial, r.Total = true, true, "₹900.00"
	m = r.message()
	if !strings.HasPrefix(m.Subject, "Reminder: Shop") || !strings.Contains(m.Text, "this is a reminder") ||
		!strings.Contains(m.Text, "₹600.00, which is what is still due of ₹900.00") || !strings.Contains(m.Text, "You can pay it in parts.") {
		t.Fatalf("reminder: %q %q", m.Subject, m.Text)
	}
}

func TestPaymentLinkChoiceMessage(t *testing.T) {
	m := PaymentLink{To: "a@example.com", Tenant: "Trust", Amount: "₹500.00", Description: "Annual appeal", URL: "https://x", Choice: true}.message()
	if !containsAll(m.Text, "Trust invites you to pay an amount of your choice (suggested: ₹500.00) for: Annual appeal.") {
		t.Fatal(m.Text)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
