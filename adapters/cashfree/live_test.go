package cashfree

import (
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Runs against a Cashfree sandbox account with `paymesh adapter test --adapter cashfree --suite full
// --live-test-account`; see docs/guides/adapter-development.md for the environment variables.
func TestLive(t *testing.T) {
	inr := sdk.Money{Amount: 1000, Currency: "INR"}
	testkit.RunLive(t, New(),
		testkit.LiveCase{Name: "upi", Method: sdk.PaymentMethod{Type: sdk.MethodUPI}, Amount: inr},
		testkit.LiveCase{Name: "card", Method: sdk.PaymentMethod{Type: sdk.MethodCard}, Amount: inr},
	)
}

func TestLivePaid(t *testing.T) { testkit.RunLivePaid(t, New()) }
