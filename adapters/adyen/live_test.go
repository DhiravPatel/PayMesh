package adyen

import (
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Runs against an Adyen test account with `paymesh adapter test --adapter adyen --suite full
// --live-test-account`; see docs/guides/adapter-development.md for the environment variables.
func TestLive(t *testing.T) {
	eur := sdk.Money{Amount: 1000, Currency: "EUR"}
	testkit.RunLive(t, New(),
		testkit.LiveCase{Name: "card hosted", Method: sdk.PaymentMethod{Type: sdk.MethodCard}, Amount: eur},
		testkit.LiveCase{Name: "card sdk", Method: sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "sdk"}}, Amount: eur},
	)
}

// TestLiveMandates needs the role "API tokenise payment details".
func TestLiveMandates(t *testing.T) {
	testkit.LiveMandate(t, New(), sdk.PaymentMethod{Type: sdk.MethodCard}, sdk.Money{Amount: 4900, Currency: "EUR"})
}

func TestLivePaid(t *testing.T) { testkit.RunLivePaid(t, New()) }
