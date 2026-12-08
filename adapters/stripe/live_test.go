package stripe

import (
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Runs against a Stripe test account with `paymesh adapter test --adapter stripe --suite full
// --live-test-account`; see docs/guides/adapter-development.md for the environment variables.
func TestLive(t *testing.T) {
	usd := sdk.Money{Amount: 1000, Currency: "USD"}
	testkit.RunLive(t, New(),
		testkit.LiveCase{Name: "card hosted", Method: sdk.PaymentMethod{Type: sdk.MethodCard}, Amount: usd},
		testkit.LiveCase{Name: "card sdk", Method: sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "sdk"}}, Amount: usd},
	)
}

// Stripe's test payment methods pay without a browser: charge, decline, refund, capture and void.
func TestLiveCharge(t *testing.T) {
	a := New()
	conn := testkit.LiveConn(t, a)
	ctx := testkit.LiveContext(t)
	usd := sdk.Money{Amount: 1000, Currency: "USD"}
	charge := func(token string, capture sdk.CaptureMethod) (sdk.PaymentObservation, sdk.PaymentRef) {
		t.Helper()
		req := testkit.LiveRequest(sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "token"}}, usd)
		req.SavedMethodToken, req.CaptureMethod = token, capture
		obs, err := a.CreatePayment(ctx, conn, req)
		if err != nil {
			t.Fatalf("%s: %v", token, err)
		}
		return obs, sdk.PaymentRef{ProviderReference: req.ProviderReference, ProviderPaymentID: obs.ProviderPaymentID, Amount: usd}
	}
	obs, paid := charge("pm_card_visa", sdk.CaptureAutomatic)
	if obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != usd.Amount {
		t.Fatalf("charge: %+v", obs)
	}
	caps, err := a.Capabilities(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	testkit.LiveRefund(t, a, conn, caps, paid)

	if obs, _ := charge("pm_card_visa_chargeDeclinedInsufficientFunds", sdk.CaptureAutomatic); obs.State != sdk.AttemptFailed ||
		obs.Failure == nil || obs.Failure.Code != sdk.FailInsufficientFunds {
		t.Fatalf("decline: %+v", obs)
	}

	obs, held := charge("pm_card_visa", sdk.CaptureManual)
	if obs.State != sdk.AttemptAuthorized {
		t.Fatalf("authorize: %+v", obs)
	}
	got, err := a.Capture(ctx, conn, sdk.CaptureRequest{OperationID: "op_cap_" + held.ProviderReference, Payment: held,
		Amount: sdk.Money{Amount: 600, Currency: "USD"}, Final: true})
	if err != nil || got.State != sdk.AttemptSucceeded || got.AmountCaptured != 600 {
		t.Fatalf("partial capture: %+v %v", got, err)
	}

	_, held = charge("pm_card_visa", sdk.CaptureManual)
	if got, err := a.Void(ctx, conn, sdk.VoidRequest{OperationID: "op_void_" + held.ProviderReference, Payment: held}); err != nil || got.State != sdk.AttemptCancelled {
		t.Fatalf("void: %+v %v", got, err)
	}
}
