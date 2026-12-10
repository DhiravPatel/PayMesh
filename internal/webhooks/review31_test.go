package webhooks

import (
	"errors"
	"fmt"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Review 31: inbound_webhooks.attempts is one counter for every kind of failure, and a parse
// failure is final at maxParseAttempts. The Adyen adapter fails ParseWebhook on purpose while a
// saved card is not visible yet; after four Apply failures (database errors, all inside its
// five-minute wait) one such failure ended the payment's only success webhook, so a charged
// customer's payment stayed unpaid. A ParseWebhook error of a passing class is now retried like
// other passing failures.
func TestParseFailureOfPassingClassIsRetried(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{&sdk.AdapterError{Class: sdk.ErrProviderUnavailable}, failOther},
		{fmt.Errorf("wrapped: %w", &sdk.AdapterError{Class: sdk.ErrTimeout}), failOther},
		{&sdk.AdapterError{Class: sdk.ErrConnect}, failOther},
		{&sdk.AdapterError{Class: sdk.ErrRateLimited}, failOther},
		{&sdk.AdapterError{Class: sdk.ErrProtocol}, failParse},
		{&sdk.AdapterError{Class: sdk.ErrBadRequest}, failParse},
		{errors.New("bad json"), failParse},
	} {
		if got := parseFailure(c.err); got != c.want {
			t.Errorf("%v: %d, want %d", c.err, got, c.want)
		}
	}
	// Four failures already counted: a passing parse failure is retried, a malformed payload is not.
	if n := 5; n >= maxOtherAttempts || n < maxParseAttempts {
		t.Fatalf("budgets changed: other %d, parse %d", maxOtherAttempts, maxParseAttempts)
	}
}
