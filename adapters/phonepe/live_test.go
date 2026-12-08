package phonepe

import (
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Runs against a PhonePe UAT account with `paymesh adapter test --adapter phonepe --suite full
// --live-test-account`; see docs/guides/adapter-development.md for the environment variables.
func TestLive(t *testing.T) {
	inr := sdk.Money{Amount: 1000, Currency: "INR"}
	testkit.RunLive(t, New(),
		testkit.LiveCase{Name: "upi", Method: sdk.PaymentMethod{Type: sdk.MethodUPI}, Amount: inr},
		testkit.LiveCase{Name: "card", Method: sdk.PaymentMethod{Type: sdk.MethodCard}, Amount: inr},
	)
}

func TestLiveMandates(t *testing.T) {
	testkit.LiveMandate(t, New(), sdk.PaymentMethod{Type: sdk.MethodUPI}, sdk.Money{Amount: 49900, Currency: "INR"})
}

func TestLivePaid(t *testing.T) { testkit.RunLivePaid(t, New()) }
