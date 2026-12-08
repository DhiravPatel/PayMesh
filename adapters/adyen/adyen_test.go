package adyen

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures here are synthetic, written from Adyen's public Checkout v71 reference (reviewed
// 2026-12-08); none were recorded against an Adyen account.

const (
	testAPIKey    = "AQEyhmfxSECRETapiKEYdoNotLeak"
	testClientKey = "test_CLIENTKEYPUBLIC"
	testHMAC      = "44782DEF547AAA06C910C43932B1EB0C71FC68D9D0C057550C48EC2ACF6BA056"
	testMA        = "PayMeshECOM"
	testRef       = "att_01JABCDEFGHJKMNPQRSTVWXYZ0"
	testOp        = "op_01JABCDEFGHJKMNPQRSTVWXYZ0"
	testPAN       = "4111111111111111"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func creds() map[string]string {
	return map[string]string{credAPIKey: testAPIKey, credClientKey: testClientKey, credHMACKey: testHMAC}
}

func settings() map[string]string { return map[string]string{"merchant_account": testMA} }

func newConn(ps *testkit.ProviderServer) sdk.Connection {
	var c *http.Client
	if ps != nil {
		c = ps.Client()
	}
	return testkit.Conn(sdk.EnvTest, creds(), settings(), c, testkit.NewFakeClock(t0))
}

func req(t sdk.MethodType) sdk.CreatePaymentRequest {
	r := sdk.CreatePaymentRequest{OperationID: testOp, AttemptID: testRef, ProviderReference: testRef,
		Amount: sdk.Money{Amount: 1130, Currency: "EUR"}, CaptureMethod: sdk.CaptureAutomatic,
		ReturnURL: "https://paymesh.test/return/att", Method: sdk.PaymentMethod{Type: t}}
	return r
}

func cardReq(flow string) sdk.CreatePaymentRequest {
	r := req(sdk.MethodCard)
	r.Method.Card = &sdk.CardMethod{Flow: flow}
	return r
}

func apmReq(typ string) sdk.CreatePaymentRequest {
	r := req(sdk.MethodInternationalAPM)
	r.Method.APM = &sdk.InternationalAPM{Type: typ}
	return r
}

func jsonBody(t *testing.T, c testkit.Call) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(c.Body, &m); err != nil {
		t.Fatalf("request body: %v", err)
	}
	return m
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

var sessionOK = testkit.JSON(201, map[string]any{"id": "CS1234567890", "sessionData": "Ab02b4c0!BQABAgB...",
	"expiresAt": "2026-12-04T11:00:00+00:00", "url": "https://checkoutshopper-test.adyen.com/checkoutshopper/pay?sessionId=CS1234567890"})

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	a := New()
	if a.Info().Maturity != sdk.MaturityExperimental || a.Manifest().WebhookCredential() != credHMACKey {
		t.Fatal("manifest")
	}
	m := a.Manifest()
	if m.EgressHosts[sdk.EnvTest][0] != "checkout-test.adyen.com" || !sdk.HostAllowed("abc123-PayMesh-checkout-live.adyenpayments.com", m.EgressHosts[sdk.EnvLive]) {
		t.Fatal("egress hosts")
	}
}

func TestCapabilitiesHonest(t *testing.T) {
	caps, _ := New().Capabilities(context.Background(), newConn(nil))
	for _, m := range caps.Methods {
		if m.Verified != sdk.MaturityExperimental {
			t.Fatalf("%s %s", m.Type, m.Verified)
		}
	}
	for _, c := range caps.Currencies {
		if !sdk.ValidCurrency(c) {
			t.Fatalf("currency %s", c)
		}
	}
	if caps.Status.ByProviderReference || caps.Status.ByProviderID || caps.Refund.StatusInquiry {
		t.Fatal("Checkout API has no status inquiry")
	}
	id := caps.Idempotency
	if id.CreatePayment != sdk.IdempotencyStrong || id.KeyMaxLen != 64 || id.KeyValidity != 7*24*time.Hour || id.KeyHeader != "idempotency-key" {
		t.Fatalf("idempotency %+v", id)
	}
	if caps.Webhooks.RequiresAckBody != "[accepted]" {
		t.Fatal("ack body")
	}
}

func TestCreateCardSessionSDK(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	obs, err := New().CreatePayment(context.Background(), newConn(ps), cardReq("sdk"))
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.AttemptRequiresAction || obs.ProviderOrderID != "CS1234567890" || obs.ProviderPaymentID != "" {
		t.Fatalf("obs %+v", obs)
	}
	p := obs.NextAction.SDKHandoff.ClientPayload
	if obs.NextAction.Type != sdk.NextActionSDKHandoff || p["session_id"] != "CS1234567890" || p["session_data"] == "" ||
		p["client_key"] != testClientKey || p["environment"] != "test" {
		t.Fatalf("handoff %+v", p)
	}
	// checkout.js loads one pinned Adyen Web version with Subresource Integrity (ADYEN_SDK in
	// web/checkout/src/provider-sdk.ts); asking for another version would make it refuse.
	if p["sdk_version"] != nil || obs.NextAction.SDKHandoff.SDKMinVersion != "" {
		t.Fatalf("handoff asks for an Adyen Web version: %+v", obs.NextAction.SDKHandoff)
	}
	c := lastCall(t, ps)
	b := jsonBody(t, c)
	amt := b["amount"].(map[string]any)
	if b["merchantAccount"] != testMA || b["reference"] != testRef || amt["value"] != float64(1130) || amt["currency"] != "EUR" ||
		b["returnUrl"] == "" || b["mode"] != nil || b["additionalData"] != nil {
		t.Fatalf("body %v", b)
	}
	if apm := b["allowedPaymentMethods"].([]any); len(apm) != 1 || apm[0] != "scheme" {
		t.Fatal("allowed methods")
	}
	if b["metadata"].(map[string]any)["paymesh_ref"] != testRef {
		t.Fatal("metadata ref")
	}
	if c.Header.Get("X-API-Key") != testAPIKey || c.Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor(testOp, 64) ||
		len(c.Header.Get("Idempotency-Key")) > 64 {
		t.Fatal("headers")
	}
}

func TestCreateHostedManualCapture(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	r := cardReq("hosted")
	r.CaptureMethod = sdk.CaptureManual
	r.Metadata = map[string]string{"order": "42", "this_key_is_too_long_for_adyen": "x"}
	obs, err := New().CreatePayment(context.Background(), newConn(ps), r)
	if err != nil || obs.NextAction.Type != sdk.NextActionRedirect || !strings.Contains(obs.NextAction.Redirect.URL, "sessionId=CS1234567890") {
		t.Fatalf("%+v %v", obs, err)
	}
	b := jsonBody(t, lastCall(t, ps))
	md := b["metadata"].(map[string]any)
	if b["mode"] != "hosted" || b["reference"] != testRef+"-manual" || b["additionalData"].(map[string]any)["manualCapture"] != "true" ||
		md["paymesh_capture"] != "manual" || md["order"] != "42" || md["this_key_is_too_long_for_adyen"] != nil {
		t.Fatalf("body %v", b)
	}
}

// TestRequestThreeDS: CreatePaymentRequest.RequestThreeDS (contract 2.1, 06 §6.9.5 3DS
// re-attempt) maps to authenticationData.attemptAuthentication=always on card sessions (sdk and
// hosted), and is never sent for non-card methods.
func TestRequestThreeDS(t *testing.T) {
	asks := func(t *testing.T) func(testkit.Call) bool {
		return func(c testkit.Call) bool {
			ad, ok := jsonBody(t, c)["authenticationData"].(map[string]any)
			if !ok {
				return false
			}
			if ad["attemptAuthentication"] != "always" {
				t.Fatalf("authenticationData %v, want attemptAuthentication=always", ad)
			}
			return true
		}
	}
	for _, flow := range []string{"sdk", "hosted"} {
		t.Run(flow, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v71/sessions", sessionOK)
			testkit.CheckThreeDSRequest(t, New(), newConn(ps), ps, cardReq(flow), asks(t))
		})
	}
	t.Run("wallet ignores it", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v71/sessions", sessionOK)
		w := req(sdk.MethodWallet)
		w.Method.Wallet = &sdk.WalletMethod{Provider: "google_pay"}
		w.RequestThreeDS = true
		if _, err := New().CreatePayment(context.Background(), newConn(ps), w); err != nil {
			t.Fatal(err)
		}
		if b := jsonBody(t, lastCall(t, ps)); b["authenticationData"] != nil {
			t.Fatalf("wallet request carries authenticationData: %v", b)
		}
	})
}

// statement_descriptor goes to Adyen as shopperStatement; characters Adyen refuses must not fail
// the payment.
func TestStatementDescriptor(t *testing.T) {
	for descriptor, want := range map[string]any{"ACME Store 42": "ACME Store 42", "": nil, "ACME <b>": nil, "more than 22 characters long": nil} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v71/sessions", sessionOK)
		r := cardReq("sdk")
		r.StatementDescriptor = descriptor
		if _, err := New().CreatePayment(context.Background(), newConn(ps), r); err != nil {
			t.Fatal(err)
		}
		if got := jsonBody(t, lastCall(t, ps))["shopperStatement"]; got != want {
			t.Errorf("%q: shopperStatement %v, want %v", descriptor, got, want)
		}
	}
}

func TestCreateNeedsConfigBeforeCall(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	c := creds()
	delete(c, credClientKey)
	conns := []sdk.Connection{
		testkit.Conn(sdk.EnvTest, c, settings(), ps.Client(), nil),       // no client key
		testkit.Conn(sdk.EnvTest, creds(), nil, ps.Client(), nil),        // no merchant account
		testkit.Conn(sdk.EnvLive, creds(), settings(), ps.Client(), nil), // live without prefix
		testkit.Conn(sdk.EnvLive, creds(), map[string]string{"merchant_account": testMA, "live_url_prefix": "evil.com/x"}, ps.Client(), nil),
	}
	for i, conn := range conns {
		_, err := New().CreatePayment(context.Background(), conn, cardReq("sdk"))
		if ae := adapterErr(t, err); ae.ReachedProvider != sdk.ReachNo || !ae.Definitive() {
			t.Fatalf("case %d: %+v", i, ae)
		}
	}
	if len(ps.Calls()) != 0 {
		t.Fatal("misconfigured requests must not be sent")
	}
}

type hostCapture struct{ host, path string }

func (h *hostCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	h.host, h.path = r.URL.Host, r.URL.Path
	return nil, errors.New("stop")
}

func TestLiveEndpoint(t *testing.T) {
	hc := &hostCapture{}
	conn := testkit.Conn(sdk.EnvLive, creds(), map[string]string{"merchant_account": testMA, "live_url_prefix": "1797a841fbb37ca7-AdyenDemo"},
		&http.Client{Transport: hc}, nil)
	_, _ = New().CreatePayment(context.Background(), conn, cardReq("sdk"))
	if hc.host != "1797a841fbb37ca7-AdyenDemo-checkout-live.adyenpayments.com" || hc.path != "/checkout/v71/sessions" {
		t.Fatalf("live url %s%s", hc.host, hc.path)
	}
}

func TestCreateWalletAndSessionAPM(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	a, conn := New(), newConn(ps)
	w := req(sdk.MethodWallet)
	w.Method.Wallet = &sdk.WalletMethod{Provider: "google_pay"}
	if _, err := a.CreatePayment(context.Background(), conn, w); err != nil {
		t.Fatal(err)
	}
	if jsonBody(t, lastCall(t, ps))["allowedPaymentMethods"].([]any)[0] != "googlepay" {
		t.Fatal("google pay type")
	}
	if _, err := a.CreatePayment(context.Background(), conn, apmReq("bancontact")); err != nil {
		t.Fatal(err)
	}
	b := jsonBody(t, lastCall(t, ps))
	if b["allowedPaymentMethods"].([]any)[0] != "bcmc" || b["countryCode"] != "BE" {
		t.Fatalf("bancontact %v", b)
	}
	n := len(ps.Calls())
	usd := apmReq("ideal")
	usd.Amount.Currency = "USD"
	for _, r := range []sdk.CreatePaymentRequest{usd, apmReq("pix"), cardReq("token")} {
		if _, err := a.CreatePayment(context.Background(), conn, r); adapterErr(t, err).Class != sdk.ErrUnsupported {
			t.Fatalf("%+v should be unsupported", r.Method)
		}
	}
	if len(ps.Calls()) != n {
		t.Fatal("unsupported requests reached Adyen")
	}
}

// documentedResultCodes lists the resultCode vocabulary (spec 11.8 + Adyen result-codes page).
var documentedResultCodes = []string{"Authorised", "Refused", "Pending", "Received", "RedirectShopper",
	"IdentifyShopper", "ChallengeShopper", "Error", "Cancelled", "PresentToShopper", "PartiallyAuthorised",
	"AuthenticationFinished", "AuthenticationNotRequired"}

func TestResultCodeMapTotal(t *testing.T) {
	for _, c := range documentedResultCodes {
		if _, ok := resultCodes.Lookup(c); !ok {
			t.Fatalf("%s unmapped", c)
		}
	}
	if len(resultCodes) != len(documentedResultCodes) {
		t.Fatal("undocumented entries in resultCodes")
	}
	for code := range eventCodes {
		if eventCodes[code] == evDispute {
			if _, ok := disputeEvents.Lookup(code); !ok {
				t.Fatalf("dispute event %s unmapped", code)
			}
		}
	}
	for k, v := range refusalReasonCodes {
		if !v.Known() {
			t.Fatalf("refusal %s → %s", k, v)
		}
	}
	for k, v := range refusalReasons {
		if !v.Known() {
			t.Fatalf("refusal %s → %s", k, v)
		}
	}
	if f, ok := refusalReasonCodes.Map("999", "x"); ok || f.Code != sdk.FailUnknown {
		t.Fatal("unmapped refusal must be unknown")
	}
}

func TestPaymentsResultMapping(t *testing.T) {
	cases := []struct {
		name    string
		body    map[string]any
		capture string // "account": the merchant account uses manual capture
		state   sdk.AttemptState
		na      string
		fail    sdk.FailureCode
	}{
		{"redirect GET", map[string]any{"resultCode": "RedirectShopper", "pspReference": "PSP1", "action": map[string]any{
			"type": "redirect", "method": "GET", "url": "https://test.adyen.com/hpp/ideal?x=1"}}, "", sdk.AttemptRequiresAction, sdk.NextActionRedirect, ""},
		{"redirect POST", map[string]any{"resultCode": "RedirectShopper", "pspReference": "PSP1", "action": map[string]any{
			"type": "redirect", "method": "POST", "url": "https://bank.test/acs", "data": map[string]any{"PaReq": "abc", "MD": "def"}}}, "", sdk.AttemptRequiresAction, sdk.NextActionRedirect, ""},
		{"qr action", map[string]any{"resultCode": "Pending", "pspReference": "PSP1", "action": map[string]any{"type": "qrCode"}}, "", sdk.AttemptProcessing, "", ""},
		{"threeDS2", map[string]any{"resultCode": "IdentifyShopper", "pspReference": "PSP1", "action": map[string]any{"type": "threeDS2", "token": "t"}}, "", sdk.AttemptRequiresAction, sdk.NextActionSDKHandoff, ""},
		{"authorised auto", map[string]any{"resultCode": "Authorised", "pspReference": "PSP1"}, "", sdk.AttemptSucceeded, "", ""},
		{"authorised, manual account", map[string]any{"resultCode": "Authorised", "pspReference": "PSP1"}, "account", sdk.AttemptSucceeded, "", ""}, // iDEAL captures at once, also on a manual-capture account
		{"refused cvc", map[string]any{"resultCode": "Refused", "pspReference": "PSP1", "refusalReason": "CVC Declined", "refusalReasonCode": "24"}, "", sdk.AttemptFailed, "", sdk.FailIncorrectCVC},
		{"refused text only", map[string]any{"resultCode": "Refused", "refusalReason": "Not enough balance"}, "", sdk.AttemptFailed, "", sdk.FailInsufficientFunds},
		{"error", map[string]any{"resultCode": "Error", "pspReference": "PSP1"}, "", sdk.AttemptFailed, "", sdk.FailProcessingError},
		{"cancelled", map[string]any{"resultCode": "Cancelled", "pspReference": "PSP1"}, "", sdk.AttemptCancelled, "", sdk.FailCancelled},
		{"received", map[string]any{"resultCode": "Received", "pspReference": "PSP1"}, "", sdk.AttemptProcessing, "", ""},
		{"unknown code", map[string]any{"resultCode": "SomethingNew", "pspReference": "PSP1"}, "", sdk.AttemptUnknown, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v71/payments", testkit.JSON(200, tc.body))
			conn := newConn(ps)
			if tc.capture == "account" {
				conn.Settings = map[string]string{"merchant_account": testMA, "capture_mode": "manual"}
			}
			obs, err := New().CreatePayment(context.Background(), conn, apmReq("ideal"))
			if err != nil {
				t.Fatal(err)
			}
			if obs.State != tc.state {
				t.Fatalf("state %s want %s", obs.State, tc.state)
			}
			if tc.na != "" && (obs.NextAction == nil || obs.NextAction.Type != tc.na) {
				t.Fatalf("next action %+v", obs.NextAction)
			}
			if tc.fail != "" && (obs.Failure == nil || obs.Failure.Code != tc.fail) {
				t.Fatalf("failure %+v", obs.Failure)
			}
			if tc.name == "redirect POST" && (obs.NextAction.Redirect.Method != "POST" || obs.NextAction.Redirect.FormFields["MD"] != "def") {
				t.Fatalf("post redirect %+v", obs.NextAction.Redirect)
			}
			b := jsonBody(t, lastCall(t, ps))
			if b["paymentMethod"].(map[string]any)["type"] != "ideal" || b["countryCode"] != "NL" || b["reference"] != testRef+"-direct" {
				t.Fatalf("payments body %v", b)
			}
		})
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/payments", testkit.Raw(200, "application/json", []byte(`{"pspReference":"x"}`)))
	_, err := New().CreatePayment(context.Background(), newConn(ps), apmReq("ideal"))
	if ae := adapterErr(t, err); ae.Class != sdk.ErrProtocol || ae.ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("protocol %+v", ae)
	}
}

func TestErrorMappingAndIdempotency(t *testing.T) {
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
		{"401", 401, nil, `{"status":401,"errorCode":"000","errorType":"security"}`, sdk.ErrAuthentication, sdk.ReachYes, true, false},
		{"403", 403, nil, `{"status":403,"errorCode":"010","errorType":"security"}`, sdk.ErrAuthentication, sdk.ReachYes, true, false},
		{"422 validation", 422, nil, `{"status":422,"errorCode":"14_012","errorType":"validation"}`, sdk.ErrBadRequest, sdk.ReachYes, true, false},
		{"422 704 in flight", 422, nil, `{"status":422,"errorCode":"704","errorType":"validation"}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
		{"409 without code", 409, nil, `{}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
		{"409 704 in flight", 409, nil, `{"status":409,"errorCode":"704"}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
		{"429", 429, http.Header{"Retry-After": {"3"}}, `{"status":429}`, sdk.ErrRateLimited, sdk.ReachYes, true, true},
		{"500 not transient", 500, nil, `{"status":500,"errorCode":"905"}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, false},
		{"500 transient", 500, http.Header{"Transient-Error": {"true"}}, `{"status":500}`, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v71/sessions", func(testkit.Call) (int, http.Header, []byte) {
				h := http.Header{"Content-Type": {"application/json"}}
				for k, v := range tc.hdr {
					h[k] = v
				}
				return tc.status, h, []byte(tc.body)
			})
			a, conn := New(), newConn(ps)
			_, err := a.CreatePayment(context.Background(), conn, cardReq("sdk"))
			ae := adapterErr(t, err)
			if ae.Class != tc.class || ae.ReachedProvider != tc.reach || ae.Definitive() != tc.definitive || ae.RetryableSameOp != tc.retryable {
				t.Fatalf("got %+v", ae)
			}
			testkit.AssertNoSecrets(t, err.Error(), testAPIKey, testHMAC)
			// Retrying the same operation resends the same key and body.
			_, _ = a.CreatePayment(context.Background(), conn, cardReq("sdk"))
			cs := ps.Calls()
			if len(cs) != 2 || cs[0].Header.Get("Idempotency-Key") != cs[1].Header.Get("Idempotency-Key") || string(cs[0].Body) != string(cs[1].Body) {
				t.Fatal("idempotency key/body not stable across retries")
			}
		})
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	long := cardReq("sdk")
	long.OperationID = strings.Repeat("o", 200)
	if _, err := New().CreatePayment(context.Background(), newConn(ps), long); err != nil {
		t.Fatal(err)
	}
	if k := lastCall(t, ps).Header.Get("Idempotency-Key"); len(k) != 64 {
		t.Fatalf("key len %d", len(k))
	}
	other := cardReq("sdk")
	other.OperationID = "op_other"
	_, _ = New().CreatePayment(context.Background(), newConn(ps), other)
	if lastCall(t, ps).Header.Get("Idempotency-Key") == sdk.IdempotencyKeyFor(testOp, 64) {
		t.Fatal("different operations share a key")
	}
}

func TestNoStatusInquiry(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	a, conn := New(), newConn(ps)
	_, err := a.GetPayment(context.Background(), conn, sdk.PaymentRef{ProviderReference: testRef, ProviderPaymentID: "PSP1"})
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("%+v", ae)
	}
	_, err = a.GetRefund(context.Background(), conn, sdk.RefundRef{ProviderRefundID: "PSP2"})
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported {
		t.Fatalf("%+v", ae)
	}
	if len(ps.Calls()) != 0 {
		t.Fatal("no calls expected")
	}
}

func TestModifications(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	mod := func(c testkit.Call) (int, http.Header, []byte) {
		return testkit.JSON(201, map[string]any{"merchantAccount": testMA, "paymentPspReference": "PSP1",
			"pspReference": "MOD" + string(rune('0'+len(c.Path)%10)), "status": "received"})(c)
	}
	ps.Handle("POST", "/v71/payments/PSP1/", mod)
	a, conn := New(), newConn(ps)
	pay := sdk.PaymentRef{ProviderPaymentID: "PSP1", ProviderReference: testRef, Amount: sdk.Money{Amount: 1130, Currency: "EUR"}}

	obs, err := a.Capture(context.Background(), conn, sdk.CaptureRequest{OperationID: "op_cap", Payment: pay, Amount: sdk.Money{Amount: 500, Currency: "EUR"}})
	if err != nil || obs.State != sdk.AttemptProcessing || obs.ProviderPaymentID != "PSP1" || obs.ProviderStatusRaw != "capture:received" {
		t.Fatalf("capture %+v %v", obs, err)
	}
	c := lastCall(t, ps)
	b := jsonBody(t, c)
	if c.Path != "/v71/payments/PSP1/captures" || b["amount"].(map[string]any)["value"] != float64(500) || b["reference"] != testRef ||
		b["merchantAccount"] != testMA || c.Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor("op_cap", 64) {
		t.Fatalf("capture call %s %v", c.Path, b)
	}
	if _, err := a.Capture(context.Background(), conn, sdk.CaptureRequest{OperationID: "op_cap2", Payment: pay}); err != nil {
		t.Fatal(err)
	}
	if jsonBody(t, lastCall(t, ps))["amount"].(map[string]any)["value"] != float64(1130) {
		t.Fatal("full capture defaults to payment amount")
	}

	obs, err = a.Void(context.Background(), conn, sdk.VoidRequest{OperationID: "op_void", Payment: pay})
	if err != nil || obs.State != sdk.AttemptProcessing || lastCall(t, ps).Path != "/v71/payments/PSP1/cancels" {
		t.Fatalf("void %+v %v", obs, err)
	}

	ro, err := a.CreateRefund(context.Background(), conn, sdk.CreateRefundRequest{OperationID: "op_rfd", ProviderReference: "rfd_ref_1",
		Payment: pay, Amount: sdk.Money{Amount: 300, Currency: "EUR"}, Reason: "duplicate"})
	if err != nil || ro.State != sdk.RefundProcessing || ro.ProviderRefundID == "" || ro.Amount.Amount != 300 {
		t.Fatalf("refund %+v %v", ro, err)
	}
	c = lastCall(t, ps)
	b = jsonBody(t, c)
	if c.Path != "/v71/payments/PSP1/refunds" || b["reference"] != "rfd_ref_1" || b["merchantRefundReason"] != "DUPLICATE" ||
		c.Header.Get("Idempotency-Key") != sdk.IdempotencyKeyFor("op_rfd", 64) {
		t.Fatalf("refund call %v", b)
	}
	if _, err := a.Void(context.Background(), conn, sdk.VoidRequest{OperationID: "op"}); adapterErr(t, err).ReachedProvider != sdk.ReachNo {
		t.Fatal("void without psp")
	}
}

func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil), cardReq("sdk"))
}

func TestMoney(t *testing.T) {
	testkit.CheckMoney(t, func(m sdk.Money) (string, error) {
		ae, err := adyenExponent(m.Currency)
		if err != nil {
			return "", err
		}
		iso, _ := sdk.CurrencyExponent(m.Currency)
		v := m.Amount
		for i := iso; i < ae; i++ {
			v *= 10
		}
		back, err := fromAdyenAmount(v, m.Currency)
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
		{sdk.Money{Amount: 1130, Currency: "EUR"}, 1130, false},
		{sdk.Money{Amount: 500, Currency: "JPY"}, 500, false},
		{sdk.Money{Amount: 1234, Currency: "KWD"}, 1234, false},
		{sdk.Money{Amount: 500, Currency: "CLP"}, 50000, false}, // Adyen CLP has 2 decimals
		{sdk.Money{Amount: 5, Currency: "ISK"}, 500, false},
		{sdk.Money{Amount: 10000, Currency: "IDR"}, 100, false}, // Adyen IDR has 0 decimals
		{sdk.Money{Amount: 10050, Currency: "IDR"}, 0, true},
		{sdk.Money{Amount: 1000, Currency: "CVE"}, 10, false},
		{sdk.Money{Amount: -1, Currency: "EUR"}, 0, true},
	}
	for _, c := range cases {
		got, err := toAdyenAmount(c.m)
		if (err != nil) != c.wantErr || (!c.wantErr && got.Value != c.want) {
			t.Fatalf("%v → %v %v", c.m, got, err)
		}
		if !c.wantErr {
			if back, err := fromAdyenAmount(got.Value, got.Currency); err != nil || back != c.m {
				t.Fatalf("round trip %v → %v %v", c.m, back, err)
			}
		}
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	ps.Handle("POST", "/v71/payments", testkit.JSON(422, map[string]any{"status": 422, "errorCode": "101",
		"message": "Invalid card number " + testPAN}))
	a := New(WithLogger(lc.Logger()))
	r := cardReq("sdk")
	r.Metadata = map[string]string{"note": testPAN}
	if _, err := a.CreatePayment(context.Background(), newConn(ps), r); err != nil {
		t.Fatal(err)
	}
	_, err := a.CreatePayment(context.Background(), newConn(ps), apmReq("ideal"))
	if err == nil {
		t.Fatal("want error")
	}
	if lc.String() == "" {
		t.Fatal("expected logs")
	}
	testkit.AssertNoSecrets(t, lc.String(), testAPIKey, testHMAC)
	testkit.AssertNoSecrets(t, err.Error(), testAPIKey, testHMAC)
}

func TestValidateCredentials(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/paymentMethods", testkit.JSON(200, map[string]any{"paymentMethods": []any{}}))
	if err := New().ValidateCredentials(context.Background(), newConn(ps)); err != nil {
		t.Fatal(err)
	}
	c := lastCall(t, ps)
	if jsonBody(t, c)["merchantAccount"] != testMA || c.Header.Get("Idempotency-Key") != "" {
		t.Fatal("validate call")
	}
	ps401 := testkit.NewProviderServer(t)
	ps401.Handle("POST", "/v71/paymentMethods", testkit.JSON(401, map[string]any{"status": 401}))
	if ae := adapterErr(t, New().ValidateCredentials(context.Background(), newConn(ps401))); ae.Class != sdk.ErrAuthentication {
		t.Fatal("401")
	}
}

func TestManualCaptureOnlyWhereSupported(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/", sessionOK)
	for _, apm := range []string{"ideal", "eps", "alipay", "bancontact", "blik"} {
		r := apmReq(apm)
		r.CaptureMethod = sdk.CaptureManual
		if apm == "blik" {
			r.Amount.Currency = "PLN"
		}
		_, err := New().CreatePayment(context.Background(), newConn(ps), r)
		if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo {
			t.Fatalf("%s: %+v", apm, ae)
		}
	}
	if len(ps.Calls()) != 0 {
		t.Fatal("refused requests reached Adyen")
	}
	r := apmReq("sepa_debit")
	r.CaptureMethod = sdk.CaptureManual
	if _, err := New().CreatePayment(context.Background(), newConn(ps), r); err != nil {
		t.Fatal(err)
	}
}

func TestAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		in   *sdk.Address
		want *address
	}{
		"none": {nil, nil},
		"us": {&sdk.Address{Line1: "1600 Amphitheatre Pkwy", Line2: "Unit 4", City: "Mountain View", State: "ca", PostalCode: "94043-1351", Country: "us"},
			&address{"Amphitheatre Pkwy Unit 4", "1600", "Mountain View", "94043", "CA", "US"}},
		"number last": {&sdk.Address{Line1: "Hauptstr. 12a", City: "Berlin", State: "Berlin", PostalCode: "10115", Country: "DE"},
			&address{"Hauptstr.", "12a", "Berlin", "10115", "", "DE"}},
		"no house number":  {&sdk.Address{Line1: "Rose Cottage", City: "Bath", PostalCode: "BA1 1AA", Country: "GB"}, nil},
		"no city":          {&sdk.Address{Line1: "1 Main St", PostalCode: "10115", Country: "DE"}, nil},
		"no postal code":   {&sdk.Address{Line1: "1 Main St", City: "Berlin", Country: "DE"}, nil},
		"invalid country":  {&sdk.Address{Line1: "1 Main St", City: "Berlin", PostalCode: "10115", Country: "XX"}, nil},
		"us without state": {&sdk.Address{Line1: "1 Main St", City: "Reno", PostalCode: "89501", Country: "US"}, nil},
		"us state name":    {&sdk.Address{Line1: "1 Main St", City: "Reno", State: "Nevada", PostalCode: "89501", Country: "US"}, nil},
		"us bad zip":       {&sdk.Address{Line1: "1 Main St", City: "Reno", State: "NV", PostalCode: "895", Country: "US"}, nil},
		"long postal code": {&sdk.Address{Line1: "1 Main St", City: "Berlin", PostalCode: "12345678901", Country: "DE"}, nil},
	} {
		got := toAddress(tc.in)
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
	full := &sdk.Address{Line1: "Hauptstr. 12", City: "Berlin", PostalCode: "10115", Country: "DE"}
	for _, wallet := range []bool{false, true} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v71/sessions", sessionOK)
		r := cardReq("hosted")
		if wallet {
			r.Method = sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "google_pay"}}
		}
		r.BillingAddress, r.ShippingAddress = full, full
		if _, err := New().CreatePayment(context.Background(), newConn(ps), r); err != nil {
			t.Fatal(err)
		}
		if b := jsonBody(t, lastCall(t, ps)); (b["billingAddress"] == nil) != wallet || (b["deliveryAddress"] == nil) != wallet {
			t.Fatalf("addresses are for cards only: %v", b)
		}
	}
}

func TestInstallments(t *testing.T) {
	for _, tc := range []struct {
		cur  string
		n    int
		sent bool
	}{{"BRL", 3, true}, {"BRL", 1, false}, {"BRL", 100, false}, {"MXN", 3, false}, {"EUR", 3, false}} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v71/sessions", sessionOK)
		r := cardReq("sdk")
		r.Amount.Currency, r.Method.Card.Installments = tc.cur, &tc.n
		if _, err := New().CreatePayment(context.Background(), newConn(ps), r); err != nil {
			t.Fatal(err)
		}
		body := string(lastCall(t, ps).Body)
		want := `"installmentOptions":{"card":{"values":[1,3],"preselectedValue":3}}`
		if strings.Contains(body, "installmentOptions") != tc.sent || (tc.sent && !strings.Contains(body, want)) {
			t.Fatalf("%+v: %s", tc, body)
		}
	}
}

// TestRefusalCatalogue: code and text of every documented refusal reason are mapped.
func TestRefusalCatalogue(t *testing.T) {
	for i := range 51 {
		switch i {
		case 0, 1, 13, 30, 43, 44, 45, 47, 48, 49: // not in the catalogue
			continue
		}
		if f := refusal(strconv.Itoa(i), "", ""); f.Code == sdk.FailUnknown {
			t.Errorf("refusal reason code %d is not mapped", i)
		}
	}
	if f := refusal("0", "Token Revoked", ""); f.Code != sdk.FailCardDeclined {
		t.Errorf("code 0 must fall back to the text: %+v", f)
	}
}
