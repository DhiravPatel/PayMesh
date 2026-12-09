package stripe

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures in this file are synthetic, written from Stripe's public API reference
// (docs reviewed 2026-12-08); none were recorded against a Stripe account.

const (
	testSecret  = "sk_test_51SECRETkeyDoNotLeak"
	testPK      = "pk_test_51PublishableKey"
	testWHSec   = "whsec_testWebhookSecretValue"
	testRef     = "att_01JABCDEFGHJKMNPQRSTVWXYZ0"
	testOp      = "op_01JABCDEFGHJKMNPQRSTVWXYZ0"
	clientSecr  = "pi_3Abc_secret_ClientSecretValue"
	testPANLuhn = "4242424242424242"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func creds() map[string]string {
	return map[string]string{credSecretKey: testSecret, credPublishableKey: testPK, credWebhookSecret: testWHSec}
}

func newConn(ps *testkit.ProviderServer) sdk.Connection {
	var c *http.Client
	if ps != nil {
		c = ps.Client()
	}
	return testkit.Conn(sdk.EnvTest, creds(), nil, c, testkit.NewFakeClock(t0))
}

func pi(status string, extra map[string]any) map[string]any {
	m := map[string]any{
		"id": "pi_3Abc", "object": "payment_intent", "status": status, "amount": 125000,
		"amount_capturable": 0, "amount_received": 0, "currency": "usd", "capture_method": "automatic",
		"client_secret": clientSecr, "created": t0.Unix(), "livemode": false,
		"metadata": map[string]any{"paymesh_ref": testRef},
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func cardReq(flow string) sdk.CreatePaymentRequest {
	return sdk.CreatePaymentRequest{
		OperationID: testOp, AttemptID: testRef, ProviderReference: testRef,
		Amount:        sdk.Money{Amount: 125000, Currency: "USD"},
		Method:        sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{Flow: flow}},
		CaptureMethod: sdk.CaptureAutomatic, ReturnURL: "https://paymesh.test/return/att",
		Description: "Order 42",
	}
}

func form(t *testing.T, c testkit.Call) url.Values {
	t.Helper()
	v, err := url.ParseQuery(string(c.Body))
	if err != nil {
		t.Fatalf("form body: %v", err)
	}
	return v
}

func lastCall(t *testing.T, ps *testkit.ProviderServer) testkit.Call {
	t.Helper()
	cs := ps.Calls()
	if len(cs) == 0 {
		t.Fatal("no provider call")
	}
	return cs[len(cs)-1]
}

func adapterErr(t *testing.T, err error) *sdk.AdapterError {
	t.Helper()
	var ae *sdk.AdapterError
	if !errors.As(err, &ae) {
		t.Fatalf("want *AdapterError, got %T %v", err, err)
	}
	return ae
}

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	a := New()
	if a.Info().Maturity != sdk.MaturityExperimental || a.Manifest().Maturity != sdk.MaturityExperimental {
		t.Fatal("maturity must be experimental")
	}
	if got := a.Manifest().WebhookCredential(); got != credWebhookSecret {
		t.Fatalf("webhook credential = %q", got)
	}
	if a.Info().DocsReviewedAt.Format("2006-01-02") != "2026-12-08" {
		t.Fatal("docs_reviewed_at")
	}
}

func TestCapabilitiesHonest(t *testing.T) {
	caps, err := New().Capabilities(context.Background(), newConn(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range caps.Methods {
		if m.Verified != sdk.MaturityExperimental {
			t.Fatalf("%s declared %s; no test account verification exists", m.Type, m.Verified)
		}
	}
	for _, c := range caps.Currencies {
		if !sdk.ValidCurrency(c) {
			t.Fatalf("declared currency %s not in ISO table", c)
		}
	}
	if caps.Status.ByProviderReference || !caps.Status.ByProviderID {
		t.Fatal("status caps must be by-ID only")
	}
	if caps.Idempotency.CreatePayment != sdk.IdempotencyStrong || caps.Idempotency.KeyValidity != 24*time.Hour {
		t.Fatal("idempotency caps")
	}
	if _, ok := caps.SupportsMethod(sdk.MethodInternationalAPM, "ideal"); !ok {
		t.Fatal("ideal not declared")
	}
	if err := sdk.CheckInterfaces(New(), caps); err != nil {
		t.Fatal(err)
	}
}

func TestCreateCardSDK(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
	obs, err := New().CreatePayment(context.Background(), newConn(ps), cardReq("sdk"))
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.AttemptRequiresAction || obs.ProviderPaymentID != "pi_3Abc" || obs.Source != sdk.SourceSyncResponse {
		t.Fatalf("obs = %+v", obs)
	}
	na := obs.NextAction
	if na == nil || na.Type != sdk.NextActionSDKHandoff || na.SDKHandoff.Provider != "stripe" {
		t.Fatalf("next action = %+v", na)
	}
	p := na.SDKHandoff.ClientPayload
	if p["client_secret"] != clientSecr || p["publishable_key"] != testPK || p["payment_intent_id"] != "pi_3Abc" {
		t.Fatalf("payload = %v", p)
	}
	for _, v := range p {
		if s, _ := v.(string); s == testSecret || s == testWHSec {
			t.Fatal("account secret in next action")
		}
	}
	c := lastCall(t, ps)
	f := form(t, c)
	want := map[string]string{"amount": "125000", "currency": "usd", "capture_method": "automatic",
		"metadata[paymesh_ref]": testRef, "payment_method_types[0]": "card", "description": "Order 42"}
	for k, v := range want {
		if f.Get(k) != v {
			t.Fatalf("form %s = %q, want %q (%v)", k, f.Get(k), v, f)
		}
	}
	if f.Get("confirm") != "" {
		t.Fatal("sdk flow must not confirm server-side")
	}
	if c.Header.Get("Authorization") != "Bearer "+testSecret || c.Header.Get("Stripe-Version") != "2026-07-29.dahlia" {
		t.Fatal("auth/version headers")
	}
	if c.Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor(testOp, 255) {
		t.Fatalf("idempotency key %q", c.Header.Get("Idempotency-Key"))
	}
	if !strings.HasPrefix(c.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		t.Fatal("content type")
	}
}

func TestAPIVersionSetting(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/payment_intents", testkit.JSON(200, map[string]any{"data": []any{}}))
	conn := newConn(ps)
	for setting, want := range map[string]string{
		"2025-03-31.basil":  "2025-03-31.basil",
		"2026-11-18.endive": "2026-11-18.endive",
		// Older versions create a Refund for every partial capture and cancelled authorization.
		"2025-01-27.acacia": defaultAPIVersion,
		"2024-06-20":        defaultAPIVersion,
	} {
		conn.Settings = map[string]string{"api_version": setting}
		if err := New().ValidateCredentials(context.Background(), conn); err != nil {
			t.Fatal(err)
		}
		if got := lastCall(t, ps).Header.Get("Stripe-Version"); got != want {
			t.Fatalf("api_version %s sent as %s, want %s", setting, got, want)
		}
	}
}

func TestCreateSDKNeedsPublishableKeyBeforeCall(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
	c := creds()
	delete(c, credPublishableKey)
	conn := testkit.Conn(sdk.EnvTest, c, nil, ps.Client(), nil)
	_, err := New().CreatePayment(context.Background(), conn, cardReq("sdk"))
	ae := adapterErr(t, err)
	if ae.ReachedProvider != sdk.ReachNo || len(ps.Calls()) != 0 {
		t.Fatalf("must fail before calling Stripe: %+v calls=%d", ae, len(ps.Calls()))
	}
}

func TestCreateCardTokenFlows(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      map[string]any
		wantState sdk.AttemptState
		wantNA    string
		wantFail  sdk.FailureCode
	}{
		{"succeeded", 200, pi("succeeded", map[string]any{"amount_received": 125000, "latest_charge": map[string]any{
			"id": "ch_1", "payment_method_details": map[string]any{"type": "card", "card": map[string]any{
				"brand": "visa", "last4": "4242", "country": "US", "funding": "credit", "network": "visa"}}}}),
			sdk.AttemptSucceeded, "", ""},
		{"3ds redirect", 200, pi("requires_action", map[string]any{"next_action": map[string]any{
			"type": "redirect_to_url", "redirect_to_url": map[string]any{"url": "https://hooks.stripe.com/3d_secure/x"}}}),
			sdk.AttemptRequiresAction, sdk.NextActionRedirect, ""},
		{"use_stripe_sdk", 200, pi("requires_action", map[string]any{"next_action": map[string]any{"type": "use_stripe_sdk"}}),
			sdk.AttemptRequiresAction, sdk.NextActionSDKHandoff, ""},
		{"authorized", 200, pi("requires_capture", map[string]any{"amount_capturable": 125000, "capture_method": "manual"}),
			sdk.AttemptAuthorized, "", ""},
		{"402 decline with intent", 402, map[string]any{"error": map[string]any{"type": "card_error", "code": "card_declined",
			"decline_code": "insufficient_funds", "message": "Your card has insufficient funds.",
			"payment_intent": pi("requires_payment_method", map[string]any{"last_payment_error": map[string]any{
				"type": "card_error", "code": "card_declined", "decline_code": "insufficient_funds"}})}},
			sdk.AttemptFailed, "", sdk.FailInsufficientFunds},
		{"402 decline without intent", 402, map[string]any{"error": map[string]any{"type": "card_error", "code": "expired_card"}},
			sdk.AttemptFailed, "", sdk.FailExpiredCard},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/payment_intents", testkit.JSON(tc.status, tc.body))
			req := cardReq("token")
			req.SavedMethodToken = "pm_card_visa"
			obs, err := New().CreatePayment(context.Background(), newConn(ps), req)
			if err != nil {
				t.Fatalf("decline/success must be an observation, got %v", err)
			}
			if obs.State != tc.wantState {
				t.Fatalf("state %s want %s", obs.State, tc.wantState)
			}
			if tc.wantNA != "" && (obs.NextAction == nil || obs.NextAction.Type != tc.wantNA) {
				t.Fatalf("next action %+v", obs.NextAction)
			}
			if tc.wantFail != "" && (obs.Failure == nil || obs.Failure.Code != tc.wantFail) {
				t.Fatalf("failure %+v", obs.Failure)
			}
			f := form(t, lastCall(t, ps))
			if f.Get("confirm") != "true" || f.Get("payment_method") != "pm_card_visa" || f.Get("return_url") == "" {
				t.Fatalf("token form %v", f)
			}
			if tc.name == "succeeded" && (obs.AmountCaptured != 125000 || obs.MethodDetails.CardLast4 != "4242") {
				t.Fatalf("amounts/details %+v", obs)
			}
		})
	}
}

func TestCreateHostedCheckoutSession(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/checkout/sessions", testkit.JSON(200, map[string]any{
		"id": "cs_test_a1", "object": "checkout.session", "status": "open", "payment_status": "unpaid",
		"url": "https://checkout.stripe.com/c/pay/cs_test_a1", "payment_intent": nil,
		"metadata": map[string]any{"paymesh_ref": testRef}}))
	req := cardReq("hosted")
	req.CaptureMethod = sdk.CaptureManual
	obs, err := New().CreatePayment(context.Background(), newConn(ps), req)
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.AttemptRequiresAction || obs.ProviderOrderID != "cs_test_a1" ||
		obs.NextAction == nil || obs.NextAction.Redirect.URL != "https://checkout.stripe.com/c/pay/cs_test_a1" {
		t.Fatalf("obs %+v", obs)
	}
	f := form(t, lastCall(t, ps))
	if f.Get("payment_intent_data[metadata][paymesh_ref]") != testRef || f.Get("payment_intent_data[capture_method]") != "manual" ||
		f.Get("line_items[0][price_data][unit_amount]") != "125000" || f.Get("success_url") != req.ReturnURL {
		t.Fatalf("form %v", f)
	}
	if f.Get("expires_at") != "" {
		t.Fatal("expires_at would make the body clock-dependent")
	}
}

// TestRequestThreeDS: CreatePaymentRequest.RequestThreeDS (contract 2.1, 06 §6.9.5 3DS
// re-attempt) maps to payment_method_options[card][request_three_d_secure]=any on every card
// flow (Checkout Session and PaymentIntent), and is never sent for non-card methods.
func TestRequestThreeDS(t *testing.T) {
	const key = "payment_method_options[card][request_three_d_secure]"
	asks := func(t *testing.T) func(testkit.Call) bool {
		return func(c testkit.Call) bool {
			v := form(t, c).Get(key)
			if v != "" && v != "any" {
				t.Fatalf("%s=%q, want any", key, v)
			}
			return v == "any"
		}
	}
	for _, flow := range []string{"hosted", "sdk", "token"} {
		t.Run(flow, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/checkout/sessions", testkit.JSON(200, map[string]any{
				"id": "cs_test_a1", "object": "checkout.session", "status": "open", "payment_status": "unpaid",
				"url": "https://checkout.stripe.com/c/pay/cs_test_a1", "payment_intent": nil}))
			ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
			req := cardReq(flow)
			if flow == "token" {
				req.SavedMethodToken = "pm_card_visa"
			}
			testkit.CheckThreeDSRequest(t, New(), newConn(ps), ps, req, asks(t))
		})
	}
	t.Run("wallet ignores it", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
		req := cardReq("sdk")
		req.Method = sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "apple_pay"}}
		req.RequestThreeDS = true
		if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
			t.Fatal(err)
		}
		if v := form(t, lastCall(t, ps)).Get(key); v != "" {
			t.Fatalf("wallet request carries %s=%q", key, v)
		}
	})
}

func TestCreateWalletAndAPM(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
	a, conn := New(), newConn(ps)

	w := cardReq("")
	w.Method = sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "apple_pay"}}
	obs, err := a.CreatePayment(context.Background(), conn, w)
	if err != nil || obs.NextAction.SDKHandoff.ClientPayload["wallet"] != "apple_pay" {
		t.Fatalf("wallet: %v %+v", err, obs.NextAction)
	}
	if form(t, lastCall(t, ps)).Get("payment_method_types[0]") != "card" {
		t.Fatal("wallets confirm as card")
	}

	ap := cardReq("")
	ap.Amount = sdk.Money{Amount: 1000, Currency: "EUR"}
	ap.Method = sdk.PaymentMethod{Type: sdk.MethodInternationalAPM, APM: &sdk.InternationalAPM{Type: "ideal"}}
	obs, err = a.CreatePayment(context.Background(), conn, ap)
	if err != nil || obs.NextAction.Type != sdk.NextActionSDKHandoff {
		t.Fatalf("ideal: %v %+v", err, obs)
	}
	if form(t, lastCall(t, ps)).Get("payment_method_types[0]") != "ideal" {
		t.Fatal("ideal pm type")
	}

	n := len(ps.Calls())
	ap.Amount.Currency = "USD"
	_, err = a.CreatePayment(context.Background(), conn, ap)
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("ideal USD: %+v", ae)
	}
	ap.Method.APM.Type = "pix"
	_, err = a.CreatePayment(context.Background(), conn, ap)
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported {
		t.Fatalf("pix: %+v", ae)
	}
	w.Method.Wallet.Provider = "paytm"
	if _, err = a.CreatePayment(context.Background(), conn, w); adapterErr(t, err).Class != sdk.ErrUnsupported {
		t.Fatal("paytm wallet")
	}
	if len(ps.Calls()) != n {
		t.Fatal("unsupported requests must not reach Stripe")
	}
}

func TestIdempotencyKeyStableAcrossRetries(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	n := 0
	ps.Handle("POST", "/v1/payment_intents", func(c testkit.Call) (int, http.Header, []byte) {
		n++
		if n == 1 {
			return 500, http.Header{"Content-Type": {"application/json"}}, []byte(`{"error":{"type":"api_error"}}`)
		}
		return testkit.JSON(200, pi("requires_payment_method", nil))(c)
	})
	a, conn := New(), newConn(ps)
	_, err := a.CreatePayment(context.Background(), conn, cardReq("sdk"))
	ae := adapterErr(t, err)
	if ae.ReachedProvider != sdk.ReachMaybe || !ae.RetryableSameOp || ae.Definitive() {
		t.Fatalf("500: %+v", ae)
	}
	if _, err := a.CreatePayment(context.Background(), conn, cardReq("sdk")); err != nil {
		t.Fatal(err)
	}
	other := cardReq("sdk")
	other.OperationID = "op_other"
	if _, err := a.CreatePayment(context.Background(), conn, other); err != nil {
		t.Fatal(err)
	}
	cs := ps.Calls()
	k0, k1, k2 := cs[0].Header.Get("Idempotency-Key"), cs[1].Header.Get("Idempotency-Key"), cs[2].Header.Get("Idempotency-Key")
	if k0 == "" || k0 != k1 || string(cs[0].Body) != string(cs[1].Body) {
		t.Fatal("retry of the same operation must resend the same key and body")
	}
	if k2 == k0 {
		t.Fatal("different operation must use a different key")
	}
	long := cardReq("sdk")
	long.OperationID = strings.Repeat("x", 400)
	if _, err := a.CreatePayment(context.Background(), conn, long); err != nil {
		t.Fatal(err)
	}
	if k := lastCall(t, ps).Header.Get("Idempotency-Key"); len(k) > 255 || k == "" {
		t.Fatalf("key length %d", len(k))
	}
	empty := cardReq("sdk")
	empty.OperationID = ""
	if _, err := a.CreatePayment(context.Background(), conn, empty); adapterErr(t, err).ReachedProvider != sdk.ReachNo {
		t.Fatal("empty operation id must be rejected before sending")
	}
}

func TestMetadataDeterministic(t *testing.T) {
	md := map[string]string{"paymesh_ref": "attacker", "order": "42", "a": "1", strings.Repeat("k", 41): "skip"}
	var first string
	for i := 0; i < 20; i++ {
		f := url.Values{}
		setMetadata(f, "metadata", testRef, md)
		if i == 0 {
			first = f.Encode()
		} else if f.Encode() != first {
			t.Fatal("metadata encoding not deterministic")
		}
		if f.Get("metadata[paymesh_ref]") != testRef || f.Get("metadata["+strings.Repeat("k", 41)+"]") != "" {
			t.Fatal("metadata rules")
		}
	}
}

// documentedPIStatuses is Stripe's PaymentIntent status vocabulary (spec 11.6).
var documentedPIStatuses = []string{"requires_payment_method", "requires_confirmation", "requires_action",
	"processing", "requires_capture", "canceled", "succeeded"}

func TestStatusMapTotal(t *testing.T) {
	for _, s := range documentedPIStatuses {
		if _, ok := paymentIntentStatuses.Lookup(s); !ok {
			t.Fatalf("PaymentIntent status %s unmapped", s)
		}
	}
	if len(paymentIntentStatuses) != len(documentedPIStatuses) {
		t.Fatal("map has undocumented entries")
	}
	for _, s := range []string{"pending", "requires_action", "succeeded", "failed", "canceled"} {
		if _, ok := refundStatuses.Lookup(s); !ok {
			t.Fatalf("refund status %s unmapped", s)
		}
	}
	for _, s := range []string{"warning_needs_response", "warning_under_review", "warning_closed", "needs_response",
		"under_review", "won", "lost"} {
		if _, ok := disputeStatuses.Lookup(s); !ok {
			t.Fatalf("dispute status %s unmapped", s)
		}
	}
	for _, s := range []string{"open", "complete", "expired"} {
		if _, ok := checkoutSessionStatuses.Lookup(s); !ok {
			t.Fatalf("session status %s unmapped", s)
		}
	}
}

func TestGetPaymentStatusMapping(t *testing.T) {
	want := map[string]sdk.AttemptState{
		"requires_payment_method": sdk.AttemptRequiresAction, "requires_confirmation": sdk.AttemptRequiresAction,
		"requires_action": sdk.AttemptRequiresAction, "processing": sdk.AttemptProcessing,
		"requires_capture": sdk.AttemptAuthorized, "canceled": sdk.AttemptCancelled, "succeeded": sdk.AttemptSucceeded,
		"brand_new_status": sdk.AttemptUnknown,
	}
	for status, st := range want {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/payment_intents/pi_3Abc", testkit.JSON(200, pi(status, nil)))
		obs, err := New().GetPayment(context.Background(), newConn(ps), sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"})
		if err != nil || obs.State != st || obs.Source != sdk.SourceStatusInquiry || obs.ProviderStatusRaw != status {
			t.Fatalf("%s → %s (%v), want %s", status, obs.State, err, st)
		}
		if lastCall(t, ps).Header.Get("Idempotency-Key") != "" {
			t.Fatal("GET must not carry an idempotency key")
		}
	}
	// requires_payment_method after a failed confirmation is a failed attempt.
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/payment_intents/pi_3Abc", testkit.JSON(200, pi("requires_payment_method", map[string]any{
		"last_payment_error": map[string]any{"type": "card_error", "code": "card_declined", "decline_code": "do_not_honor"}})))
	obs, err := New().GetPayment(context.Background(), newConn(ps), sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"})
	if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != sdk.FailDoNotHonor {
		t.Fatalf("failed attempt: %+v %v", obs, err)
	}
}

func TestGetPaymentNotFoundAndUnsupported(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/payment_intents/", testkit.JSON(404, map[string]any{"error": map[string]any{
		"type": "invalid_request_error", "code": "resource_missing"}}))
	obs, err := New().GetPayment(context.Background(), newConn(ps), sdk.PaymentRef{ProviderPaymentID: "pi_missing"})
	if err != nil || !obs.NotFound {
		t.Fatalf("404: %+v %v", obs, err)
	}
	_, err = New().GetPayment(context.Background(), newConn(ps), sdk.PaymentRef{ProviderReference: testRef})
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("by reference: %+v", ae)
	}
}

func TestGetPaymentByCheckoutSession(t *testing.T) {
	cases := map[string]struct {
		body map[string]any
		want sdk.AttemptState
	}{
		"expired":         {map[string]any{"id": "cs_1", "status": "expired", "payment_intent": nil}, sdk.AttemptExpired},
		"complete paid":   {map[string]any{"id": "cs_1", "status": "complete", "payment_status": "paid", "payment_intent": "pi_9"}, sdk.AttemptSucceeded},
		"complete unpaid": {map[string]any{"id": "cs_1", "status": "complete", "payment_status": "unpaid"}, sdk.AttemptProcessing},
		"expanded intent": {map[string]any{"id": "cs_1", "status": "complete", "payment_status": "unpaid",
			"payment_intent": pi("requires_capture", map[string]any{"amount_capturable": 125000})}, sdk.AttemptAuthorized},
	}
	for name, tc := range cases {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/checkout/sessions/cs_1", testkit.JSON(200, tc.body))
		obs, err := New().GetPayment(context.Background(), newConn(ps), sdk.PaymentRef{ProviderOrderID: "cs_1"})
		if err != nil || obs.State != tc.want || obs.ProviderOrderID != "cs_1" {
			t.Fatalf("%s: %+v %v", name, obs, err)
		}
	}
}

func TestCaptureAndVoid(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents/pi_3Abc/capture", testkit.JSON(200, pi("succeeded", map[string]any{"amount_received": 100000})))
	ps.Handle("POST", "/v1/payment_intents/pi_3Abc/cancel", testkit.JSON(200, pi("canceled", map[string]any{"cancellation_reason": "requested_by_customer"})))
	a, conn := New(), newConn(ps)
	obs, err := a.Capture(context.Background(), conn, sdk.CaptureRequest{OperationID: "op_cap", Final: true,
		Payment: sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}, Amount: sdk.Money{Amount: 100000, Currency: "USD"}})
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != 100000 {
		t.Fatalf("capture: %+v %v", obs, err)
	}
	c := lastCall(t, ps)
	if form(t, c).Get("amount_to_capture") != "100000" || c.Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor("op_cap", 255) {
		t.Fatal("partial capture request")
	}
	obs, err = a.Void(context.Background(), conn, sdk.VoidRequest{OperationID: "op_void", Payment: sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}})
	if err != nil || obs.State != sdk.AttemptCancelled {
		t.Fatalf("void: %+v %v", obs, err)
	}
	if lastCall(t, ps).Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor("op_void", 255) {
		t.Fatal("void idempotency")
	}
	if _, err := a.Capture(context.Background(), conn, sdk.CaptureRequest{OperationID: "op"}); adapterErr(t, err).ReachedProvider != sdk.ReachNo {
		t.Fatal("capture without id")
	}
}

func refundJSON(status string, extra map[string]any) map[string]any {
	m := map[string]any{"id": "re_1", "object": "refund", "amount": 5000, "currency": "usd", "status": status,
		"payment_intent": "pi_3Abc", "metadata": map[string]any{"paymesh_ref": "rfd_ref_1"}}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestRefunds(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/refunds", testkit.JSON(200, refundJSON("pending", nil)))
	a, conn := New(), newConn(ps)
	req := sdk.CreateRefundRequest{OperationID: "op_rfd", RefundID: "rfd_1", ProviderReference: "rfd_ref_1",
		Payment: sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}, Amount: sdk.Money{Amount: 5000, Currency: "USD"},
		Reason: "requested_by_customer"}
	obs, err := a.CreateRefund(context.Background(), conn, req)
	if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "re_1" || obs.Amount.Amount != 5000 {
		t.Fatalf("create refund %+v %v", obs, err)
	}
	c := lastCall(t, ps)
	f := form(t, c)
	if f.Get("payment_intent") != "pi_3Abc" || f.Get("amount") != "5000" || f.Get("metadata[paymesh_ref]") != "rfd_ref_1" ||
		f.Get("reason") != "requested_by_customer" || c.Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor("op_rfd", 255) {
		t.Fatalf("refund form %v", f)
	}

	want := map[string]sdk.RefundState{"pending": sdk.RefundProcessing, "requires_action": sdk.RefundProcessing,
		"succeeded": sdk.RefundSucceeded, "failed": sdk.RefundFailed, "canceled": sdk.RefundFailed, "weird": sdk.RefundUnknown}
	for st, ws := range want {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/refunds/re_1", testkit.JSON(200, refundJSON(st, map[string]any{"failure_reason": "expired_or_canceled_card"})))
		o, err := a.GetRefund(context.Background(), newConn(ps), sdk.RefundRef{ProviderRefundID: "re_1"})
		if err != nil || o.State != ws {
			t.Fatalf("refund %s → %s %v", st, o.State, err)
		}
		if st == "failed" && o.Failure.Code != sdk.FailExpiredCard {
			t.Fatalf("refund failure %+v", o.Failure)
		}
	}

	// Lost create response: list by PaymentIntent and match our reference.
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/v1/refunds", testkit.JSON(200, map[string]any{"has_more": false, "data": []any{
		refundJSON("succeeded", map[string]any{"id": "re_other", "metadata": map[string]any{"paymesh_ref": "other"}}),
		refundJSON("succeeded", nil)}}))
	o, err := a.GetRefund(context.Background(), newConn(ps2), sdk.RefundRef{ProviderReference: "rfd_ref_1",
		Payment: sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}})
	if err != nil || o.ProviderRefundID != "re_1" || o.State != sdk.RefundSucceeded {
		t.Fatalf("list fallback %+v %v", o, err)
	}
	o, err = a.GetRefund(context.Background(), newConn(ps2), sdk.RefundRef{ProviderReference: "nope",
		Payment: sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}})
	if err != nil || !o.NotFound {
		t.Fatalf("not found %+v %v", o, err)
	}
}

func TestErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		hdr        http.Header
		body       string
		class      sdk.ErrorClass
		reach      sdk.Reach
		definitive bool
		retryable  bool
	}{
		{"400 invalid", 400, nil, `{"error":{"type":"invalid_request_error","code":"parameter_invalid_integer","param":"amount"}}`, sdk.ErrBadRequest, sdk.ReachYes, true, false},
		{"401", 401, nil, `{"error":{"type":"authentication_error"}}`, sdk.ErrAuthentication, sdk.ReachYes, true, false},
		{"403", 403, nil, `{"error":{"type":"permission_error"}}`, sdk.ErrAuthentication, sdk.ReachYes, true, false},
		{"429", 429, http.Header{"Retry-After": {"2"}}, `{"error":{"type":"rate_limit_error","code":"rate_limit"}}`, sdk.ErrRateLimited, sdk.ReachYes, true, true},
		{"409 concurrent key", 409, nil, `{"error":{"type":"idempotency_error"}}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
		{"400 key reuse", 400, nil, `{"error":{"type":"idempotency_error","message":"Keys for idempotent requests can only be used with the same parameters"}}`, sdk.ErrBadRequest, sdk.ReachMaybe, false, false},
		{"500", 500, nil, `{"error":{"type":"api_error"}}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
		{"503 should-retry false", 503, http.Header{"Stripe-Should-Retry": {"false"}}, `{}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, false},
		{"502 html", 502, nil, `<html>bad gateway</html>`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/payment_intents", func(testkit.Call) (int, http.Header, []byte) {
				h := http.Header{"Content-Type": {"application/json"}}
				for k, v := range tc.hdr {
					h[k] = v
				}
				return tc.status, h, []byte(tc.body)
			})
			_, err := New().CreatePayment(context.Background(), newConn(ps), cardReq("sdk"))
			ae := adapterErr(t, err)
			if ae.Class != tc.class || ae.ReachedProvider != tc.reach || ae.Definitive() != tc.definitive || ae.RetryableSameOp != tc.retryable {
				t.Fatalf("got %+v", ae)
			}
			if ae.ProviderHTTPStatus != tc.status {
				t.Fatal("http status not recorded")
			}
			if tc.status == 429 && ae.RetryAfter != 2*time.Second {
				t.Fatal("retry-after")
			}
			testkit.AssertNoSecrets(t, err.Error(), testSecret, testPK, testWHSec)
		})
	}
	// Unparseable 2xx → protocol error, Maybe.
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.Raw(200, "application/json", []byte(`{"id":`)))
	_, err := New().CreatePayment(context.Background(), newConn(ps), cardReq("sdk"))
	if ae := adapterErr(t, err); ae.Class != sdk.ErrProtocol || ae.ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("protocol: %+v", ae)
	}
}

func TestDeclineCodeTable(t *testing.T) {
	for code, fc := range declineCodes {
		if !fc.Known() {
			t.Fatalf("%s maps to unknown normalized code %s", code, fc)
		}
	}
	if f := mapDecline("never_heard_of_it", "", "msg"); f.Code != sdk.FailUnknown || f.ProviderCode != "never_heard_of_it" {
		t.Fatalf("unmapped → %+v", f)
	}
	if f := mapDecline("insufficient_funds", "card_declined", ""); f.Code != sdk.FailInsufficientFunds {
		t.Fatal("decline_code must win over code")
	}
	if f := mapDecline("odd_decline", "card_declined", ""); f.Code != sdk.FailCardDeclined {
		t.Fatal("fall back to error code")
	}
	if f := mapDecline("", "", "card "+testPANLuhn); strings.Contains(f.Message, testPANLuhn) {
		t.Fatal("PAN in failure message")
	}
	for code, fc := range refundFailureReasons {
		if !fc.Known() {
			t.Fatalf("refund reason %s → %s", code, fc)
		}
	}
}

func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil), cardReq("sdk"))
	conn := newConn(nil)
	conn.HTTPClient = &http.Client{Transport: testkit.FaultTransport{Mode: "timeout_after_write"}}
	_, err := New().CreatePayment(context.Background(), conn, cardReq("sdk"))
	if !adapterErr(t, err).RetryableSameOp {
		t.Fatal("strong idempotency: timeout must be retryable with the same key")
	}
}

func TestKeyModeMustMatchEnvironment(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	c := creds()
	c[credSecretKey] = "sk_live_REALKEY"
	conn := testkit.Conn(sdk.EnvTest, c, nil, ps.Client(), nil)
	err := New().ValidateCredentials(context.Background(), conn)
	ae := adapterErr(t, err)
	if ae.Class != sdk.ErrAuthentication || ae.ReachedProvider != sdk.ReachNo || len(ps.Calls()) != 0 {
		t.Fatalf("%+v", ae)
	}
	testkit.AssertNoSecrets(t, err.Error(), "sk_live_REALKEY")
	conn = testkit.Conn(sdk.EnvLive, map[string]string{credSecretKey: "rk_live_restricted"}, nil, ps.Client(), nil)
	ps.Handle("GET", "/v1/payment_intents", testkit.JSON(200, map[string]any{"data": []any{}}))
	if err := New().ValidateCredentials(context.Background(), conn); err != nil {
		t.Fatalf("restricted live key on live connection: %v", err)
	}
	ps401 := testkit.NewProviderServer(t)
	ps401.Handle("GET", "/v1/payment_intents", testkit.JSON(401, map[string]any{"error": map[string]any{"type": "authentication_error"}}))
	conn.HTTPClient = ps401.Client()
	if ae := adapterErr(t, New().ValidateCredentials(context.Background(), conn)); ae.Class != sdk.ErrAuthentication {
		t.Fatal("401")
	}
}

func TestMoney(t *testing.T) {
	// CNF-MNY on the inbound direction (Stripe integer → PayMesh minor units → decimal).
	testkit.CheckMoney(t, func(m sdk.Money) (string, error) {
		se, err := stripeExponent(m.Currency)
		if err != nil {
			return "", err
		}
		iso, _ := sdk.CurrencyExponent(m.Currency)
		stripeAmt := m.Amount
		for i := iso; i < se; i++ {
			stripeAmt *= 10
		}
		back, err := fromStripeAmount(stripeAmt, strings.ToLower(m.Currency))
		if err != nil {
			return "", err
		}
		return sdk.FormatDecimal(back.Amount, back.Currency)
	})
	cases := []struct {
		m       sdk.Money
		want    int64
		wantErr bool
	}{
		{sdk.Money{Amount: 1099, Currency: "USD"}, 1099, false},
		{sdk.Money{Amount: 500, Currency: "JPY"}, 500, false},
		{sdk.Money{Amount: 5, Currency: "ISK"}, 500, false}, // ISO 0 → Stripe two-decimal
		{sdk.Money{Amount: 5, Currency: "UGX"}, 500, false},
		{sdk.Money{Amount: 1500, Currency: "MGA"}, 15, false}, // ISO 2 → Stripe zero-decimal
		{sdk.Money{Amount: 1550, Currency: "MGA"}, 0, true},
		{sdk.Money{Amount: 1230, Currency: "KWD"}, 1230, false},
		{sdk.Money{Amount: 1234, Currency: "KWD"}, 0, true}, // last digit must be 0
		{sdk.Money{Amount: 0, Currency: "USD"}, 0, true},
		{sdk.Money{Amount: 100, Currency: "XXX"}, 0, true},
	}
	for _, c := range cases {
		got, err := toStripeAmount(c.m)
		if (err != nil) != c.wantErr || (!c.wantErr && got != c.want) {
			t.Fatalf("%v → %d %v", c.m, got, err)
		}
		if !c.wantErr {
			back, err := fromStripeAmount(got, strings.ToLower(c.m.Currency))
			if err != nil || back != c.m {
				t.Fatalf("round trip %v → %v %v", c.m, back, err)
			}
		}
	}
	if _, err := fromStripeAmount(501, "isk"); err == nil {
		t.Fatal("fractional ISK from Stripe must be rejected")
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
	req := cardReq("sdk")
	req.Amount = sdk.Money{Amount: 1234, Currency: "KWD"}
	_, err := New().CreatePayment(context.Background(), newConn(ps), req)
	if adapterErr(t, err).ReachedProvider != sdk.ReachNo || len(ps.Calls()) != 0 {
		t.Fatal("unrepresentable amount must not be sent")
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", map[string]any{
		"description": "card " + testPANLuhn})))
	a := New(WithLogger(lc.Logger()))
	req := cardReq("sdk")
	req.Description = "customer typed " + testPANLuhn
	if _, err := a.CreatePayment(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	ps.Handle("POST", "/v1/refunds", testkit.JSON(401, map[string]any{"error": map[string]any{"type": "authentication_error"}}))
	_, err := a.CreateRefund(context.Background(), newConn(ps), sdk.CreateRefundRequest{OperationID: "op", ProviderReference: "r",
		Payment: sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}, Amount: sdk.Money{Amount: 1, Currency: "USD"}})
	if err == nil {
		t.Fatal("want error")
	}
	out := lc.String()
	if out == "" {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testSecret, testWHSec, clientSecr)
	testkit.AssertNoSecrets(t, err.Error(), testSecret, testWHSec)
}

func TestReconciliation(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/balance_transactions", testkit.JSON(200, map[string]any{"has_more": true, "data": []any{
		map[string]any{"id": "txn_1", "amount": 10000, "fee": 320, "net": 9680, "currency": "usd", "type": "charge",
			"reporting_category": "charge", "status": "available", "created": t0.Unix(), "available_on": t0.Unix(),
			"source": map[string]any{"id": "ch_1", "object": "charge", "status": "succeeded", "payment_intent": "pi_3Abc",
				"metadata": map[string]any{"paymesh_ref": testRef}}},
		map[string]any{"id": "txn_2", "amount": -5000, "fee": 0, "net": -5000, "currency": "usd", "type": "refund",
			"reporting_category": "refund", "status": "pending", "created": t0.Unix(),
			"source": map[string]any{"id": "re_1", "object": "refund", "status": "succeeded", "payment_intent": "pi_3Abc",
				"metadata": map[string]any{"paymesh_ref": "rfd_ref_1"}}},
		map[string]any{"id": "txn_3", "amount": -10000, "currency": "usd", "reporting_category": "mystery", "created": t0.Unix(), "source": "x"},
	}}))
	ps.Handle("GET", "/v1/payouts", testkit.JSON(200, map[string]any{"has_more": false, "data": []any{
		map[string]any{"id": "po_1", "amount": 9680, "currency": "usd", "status": "paid", "arrival_date": t0.Unix()}}}))
	a, conn := New(), newConn(ps)
	page, err := a.ListTransactions(context.Background(), conn, sdk.TxnQuery{From: t0.Add(-time.Hour), To: t0})
	if err != nil || len(page.Items) != 3 || page.NextCursor != "txn_3" {
		t.Fatalf("txns %+v %v", page, err)
	}
	p0, p1 := page.Items[0], page.Items[1]
	if p0.Kind != sdk.TxnPayment || p0.ProviderReference != testRef || p0.ProviderPaymentID != "pi_3Abc" || p0.Fee != 320 || p0.Net != 9680 {
		t.Fatalf("payment record %+v", p0)
	}
	if p1.Kind != sdk.TxnRefund || p1.ProviderRefundID != "re_1" || p1.State != string(sdk.RefundSucceeded) {
		t.Fatalf("refund record %+v", p1)
	}
	if page.Items[2].Kind != sdk.TxnAdjustment {
		t.Fatal("unknown category → adjustment")
	}
	q := lastCall(t, ps).Query
	if q.Get("created[gte]") == "" || q.Get("created[lt]") == "" || q.Get("expand[]") != "data.source" {
		t.Fatalf("query %v", q)
	}
	sp, err := a.ListSettlements(context.Background(), conn, sdk.SettlementQuery{})
	if err != nil || len(sp.Items) != 1 || sp.Items[0].Amount.Amount != 9680 || sp.NextCursor != "" {
		t.Fatalf("payouts %+v %v", sp, err)
	}
	items, err := a.ListSettlementItems(context.Background(), conn, "po_1", "")
	if err != nil || items.Items[0].SettlementID != "po_1" || lastCall(t, ps).Query.Get("payout") != "po_1" {
		t.Fatalf("settlement items %+v %v", items, err)
	}
	// The payout's own ledger entry is not one of its transactions.
	ps = testkit.NewProviderServer(t)
	conn = newConn(ps)
	ps.Handle("GET", "/v1/balance_transactions", testkit.JSON(200, map[string]any{"has_more": true, "data": []any{
		map[string]any{"id": "txn_po", "amount": -9680, "net": -9680, "currency": "usd", "type": "payout", "reporting_category": "payout",
			"status": "available", "created": t0.Unix(), "source": "po_1"}}}))
	items, err = a.ListSettlementItems(context.Background(), conn, "po_1", "")
	if err != nil || len(items.Items) != 0 || items.NextCursor != "txn_po" {
		t.Fatalf("payout entry %+v %v", items, err)
	}
	// A dollar payment on a euro account, a failed payout that came back, and a manual payout.
	ps = testkit.NewProviderServer(t)
	conn = newConn(ps)
	ps.Handle("GET", "/v1/balance_transactions", testkit.JSON(200, map[string]any{"data": []any{
		map[string]any{"id": "txn_5", "amount": 921, "fee": 40, "net": 881, "currency": "eur", "type": "charge", "reporting_category": "charge", "created": t0.Unix(),
			"source": map[string]any{"id": "ch_5", "object": "charge", "status": "succeeded", "amount": 1000, "currency": "usd", "payment_intent": "pi_5"}},
		map[string]any{"id": "txn_6", "amount": 5000, "net": 5000, "currency": "eur", "type": "payout_failure", "reporting_category": "payout_reversal", "created": t0.Unix(), "source": "po_0"}}}))
	ps.Handle("GET", "/v1/payouts", testkit.JSON(200, map[string]any{"data": []any{
		map[string]any{"id": "po_m", "amount": 100, "currency": "eur", "status": "paid", "automatic": false, "arrival_date": t0.Unix()}}}))
	items, err = a.ListSettlementItems(context.Background(), conn, "po_2", "")
	if err != nil || items.Items[0].Amount != (sdk.Money{Amount: 1000, Currency: "USD"}) || items.Items[0].BalanceCurrency != "EUR" || items.Items[0].Net != 881 ||
		items.Items[1].Kind != sdk.TxnAdjustment {
		t.Fatalf("%+v %v", items, err)
	}
	if sp, err = a.ListSettlements(context.Background(), conn, sdk.SettlementQuery{}); err != nil || !sp.Items[0].ItemsIncluded {
		t.Fatalf("manual payout %+v %v", sp, err)
	}
}

func TestCancelPending(t *testing.T) {
	ctx := context.Background()
	refused := testkit.JSON(400, map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "not in an expireable state"}})
	open := sdk.PaymentRef{ProviderOrderID: "cs_1", ProviderPaymentID: "pi_3Abc"}

	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/checkout/sessions/cs_1/expire", testkit.JSON(200, map[string]any{"id": "cs_1", "status": "expired",
		"payment_status": "unpaid", "payment_intent": "pi_3Abc"}))
	obs, err := New().CancelPending(ctx, newConn(ps), open)
	if err != nil || obs.State != sdk.AttemptExpired || obs.NextAction != nil || len(ps.Calls()) != 1 {
		t.Fatalf("open session: %+v %v", obs, err)
	}

	// Paid meanwhile: Stripe refuses, the session says what happened.
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/checkout/sessions/cs_1/expire", refused)
	ps.Handle("GET", "/v1/checkout/sessions/cs_1", testkit.JSON(200, map[string]any{"id": "cs_1", "status": "complete", "payment_status": "paid",
		"payment_intent": pi("succeeded", map[string]any{"amount_received": 125000})}))
	if obs, err = New().CancelPending(ctx, newConn(ps), open); err != nil || obs.State != sdk.AttemptSucceeded {
		t.Fatalf("paid session: %+v %v", obs, err)
	}

	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents/pi_3Abc/cancel", testkit.JSON(200, pi("canceled", nil)))
	if obs, err = New().CancelPending(ctx, newConn(ps), sdk.PaymentRef{ProviderPaymentID: "pi_3Abc"}); err != nil || obs.State != sdk.AttemptCancelled {
		t.Fatalf("payment intent: %+v %v", obs, err)
	}

	// A lost answer is not a refusal.
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/checkout/sessions/cs_1/expire", testkit.JSON(503, map[string]any{}))
	if _, err = New().CancelPending(ctx, newConn(ps), open); err == nil || len(ps.Calls()) != 1 {
		t.Fatalf("503: %v after %d calls", err, len(ps.Calls()))
	}
	if _, err = New().CancelPending(ctx, newConn(ps), sdk.PaymentRef{}); adapterErr(t, err).ReachedProvider != sdk.ReachNo {
		t.Fatal("cancel without an id")
	}
}
