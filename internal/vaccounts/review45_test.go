package vaccounts

import (
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Razorpay closes an account unused for 90 days and reports it only as "closed", which the API calls
// "closed on request": the account was shown as closed by the merchant. An account the provider closed
// after IdleClose without a credit closed idle; one closed sooner, or by a provider that does not close
// idle accounts, keeps the provider's reason.
func TestReview45ProviderClosedIdleAccount(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	razorpay := &sdk.VACaps{IdleClose: 90 * 24 * time.Hour}
	old := now.Add(-100 * 24 * time.Hour)
	paid := now.Add(-10 * 24 * time.Hour)
	for _, c := range []struct {
		name     string
		a        account
		reason   string
		caps     *sdk.VACaps
		expected string
	}{
		{"unused for 100 days", account{CreatedAt: old}, sdk.VAClosedClosed, razorpay, sdk.VAClosedIdle},
		{"no reason given", account{CreatedAt: old}, "", razorpay, sdk.VAClosedIdle},
		{"paid 10 days ago", account{CreatedAt: old, LastPaidAt: &paid}, sdk.VAClosedClosed, razorpay, sdk.VAClosedClosed},
		{"opened 10 days ago", account{CreatedAt: paid}, sdk.VAClosedClosed, razorpay, sdk.VAClosedClosed},
		{"expired", account{CreatedAt: old}, sdk.VAClosedExpired, razorpay, sdk.VAClosedExpired},
		{"no idle closing", account{CreatedAt: old}, sdk.VAClosedClosed, &sdk.VACaps{}, sdk.VAClosedClosed},
	} {
		if got := providerReason(&c.a, c.reason, c.caps, now); got != c.expected {
			t.Errorf("%s: %q, want %q", c.name, got, c.expected)
		}
	}
}
