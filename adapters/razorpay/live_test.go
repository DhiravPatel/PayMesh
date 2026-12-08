package razorpay

import (
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Runs against a Razorpay test account with `paymesh adapter test --adapter razorpay --suite full
// --live-test-account`; see docs/guides/adapter-development.md for the environment variables.
func TestLive(t *testing.T) {
	inr := sdk.Money{Amount: 1000, Currency: "INR"}
	testkit.RunLive(t, New(),
		testkit.LiveCase{Name: "upi", Method: sdk.PaymentMethod{Type: sdk.MethodUPI}, Amount: inr},
		testkit.LiveCase{Name: "card", Method: sdk.PaymentMethod{Type: sdk.MethodCard}, Amount: inr},
	)
}

func TestLivePaid(t *testing.T) { testkit.RunLivePaid(t, New()) }

// Razorpay does not document a way to open a test dispute, so only the list is read.
func TestLiveDisputes(t *testing.T) {
	a := New()
	conn := testkit.LiveConn(t, a)
	if _, err := a.ListDisputes(testkit.LiveContext(t), conn, sdk.DisputeQuery{From: time.Now().AddDate(0, 0, -30)}); err != nil {
		t.Fatal(err)
	}
}

func TestLiveMandates(t *testing.T) {
	for _, m := range []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard} {
		t.Run(string(m), func(t *testing.T) {
			testkit.LiveMandate(t, New(), sdk.PaymentMethod{Type: m}, sdk.Money{Amount: 50000, Currency: "INR"})
		})
	}
}
