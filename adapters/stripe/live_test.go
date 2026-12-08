package stripe

import (
	"bytes"
	"image"
	"image/png"
	"net/url"
	"testing"
	"time"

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

// Stripe's test card opens a dispute on its own: one is contested with a file and won, one accepted.
func TestLiveDisputes(t *testing.T) {
	a := New()
	conn := testkit.LiveConn(t, a)
	ctx := testkit.LiveContext(t)
	open := func() sdk.DisputeRef {
		t.Helper()
		req := testkit.LiveRequest(sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: "token"}}, sdk.Money{Amount: 1000, Currency: "USD"})
		req.SavedMethodToken = "pm_card_createDispute"
		paid, err := a.CreatePayment(ctx, conn, req)
		if err != nil {
			t.Fatal(err)
		}
		for range 20 {
			page, err := a.ListDisputes(ctx, conn, sdk.DisputeQuery{From: time.Now().Add(-time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range page.Disputes {
				if d.Payment.ProviderPaymentID == paid.ProviderPaymentID {
					if d.Status != sdk.DisputeNeedsResponse || d.EvidenceDueBy.IsZero() {
						t.Fatalf("new dispute: %+v", d)
					}
					return sdk.DisputeRef{ProviderDisputeID: d.ProviderDisputeID}
				}
			}
			time.Sleep(2 * time.Second)
		}
		t.Fatal("no dispute after 40 seconds")
		return sdk.DisputeRef{}
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 200, 200))); err != nil {
		t.Fatal(err)
	}
	ref := open()
	if _, err := a.SubmitEvidence(ctx, conn, sdk.EvidenceRequest{Ref: ref, Text: map[string]string{"explanation": "winning_evidence"},
		Files: []sdk.EvidenceFile{{Name: "receipt.png", ContentType: "image/png", Data: img.Bytes(), Type: sdk.EvidenceReceipt}}}); err != nil {
		t.Fatalf("submit evidence: %v", err)
	}
	for i := 0; ; i++ {
		got, err := a.GetDispute(ctx, conn, ref)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == sdk.DisputeWon {
			break
		}
		if i == 20 {
			t.Fatalf("contested dispute is %s after 40 seconds", got.Status)
		}
		time.Sleep(2 * time.Second)
	}
	if got, err := a.AcceptDispute(ctx, conn, open()); err != nil || got.Status != sdk.DisputeLost {
		t.Fatalf("accept: %+v %v", got, err)
	}
}

// The customer's approval needs a browser, so the test attaches Stripe's test card itself: set-up
// page, debit, refund, decline, revocation.
func TestLiveMandates(t *testing.T) {
	a := New()
	conn := testkit.LiveConn(t, a)
	ctx := testkit.LiveContext(t)
	usd := sdk.Money{Amount: 1000, Currency: "USD"}
	m := testkit.LiveMandate(t, a, sdk.PaymentMethod{Type: sdk.MethodCard}, usd)
	debit := func(card string) (sdk.PaymentObservation, sdk.PaymentRef) {
		t.Helper()
		_, body, err := a.call(ctx, conn, "POST", "/v1/payment_methods/"+card+"/attach", url.Values{"customer": {m.ProviderCustomerID}}, "")
		if err != nil {
			t.Fatal(err)
		}
		m.ProviderMandateID = rawID(body)
		r := testkit.LiveRequest(sdk.PaymentMethod{}, usd)
		obs, err := a.ExecuteMandate(ctx, conn, sdk.ExecuteMandateRequest{OperationID: r.OperationID, ProviderReference: r.ProviderReference, Mandate: m, Amount: usd})
		if err != nil {
			t.Fatal(err)
		}
		return obs, sdk.PaymentRef{ProviderReference: r.ProviderReference, ProviderPaymentID: obs.ProviderPaymentID, Amount: usd, Mandate: &m}
	}
	if obs, _ := debit("pm_card_chargeCustomerFail"); obs.State != sdk.AttemptFailed {
		t.Fatalf("decline: %+v", obs)
	}
	obs, paid := debit("pm_card_visa")
	if obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != usd.Amount {
		t.Fatalf("debit: %+v", obs)
	}
	caps, err := a.Capabilities(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	testkit.LiveRefund(t, a, conn, caps, paid)
	if got, err := a.RevokeMandate(ctx, conn, m); err != nil || got.State != sdk.MandateRevoked {
		t.Fatalf("revoke: %+v %v", got, err)
	}
	if got, err := a.GetMandate(ctx, conn, m); err != nil || got.State != sdk.MandateRevoked {
		t.Fatalf("after revocation: %+v %v", got, err)
	}
}
