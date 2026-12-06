package template

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Offline tests: every provider call goes to testkit's in-process fake provider, so they run
// without network access (`paymesh adapter test --suite offline`). The conformance IDs (CNF-...)
// are listed in docs/guides/adapter-development.md.
//
// TEMPLATE: the response bodies below are synthetic. Replace them with recorded fixtures
// (fixtures/README.md) as soon as you have a test account.

const (
	testKeyID         = "key_test_123"
	testKeySecret     = "sk_test_DO_NOT_LEAK_4f9a2c"
	testWebhookSecret = "whsec_test_DO_NOT_LEAK_81be"
	attemptRef        = "att_01JD6Z8Q7M4X2NABCDEFGHJKMN"
	refundRef         = "rfd_01JD6Z8Q7M4X2NABCDEFGHJKMN"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func creds() map[string]string {
	return map[string]string{credKeyID: testKeyID, credKeySecret: testKeySecret, credWebhookSecret: testWebhookSecret}
}

func newConn(ps *testkit.ProviderServer, settings map[string]string) sdk.Connection {
	var c *http.Client
	if ps != nil {
		c = ps.Client()
	}
	return testkit.Conn(sdk.EnvTest, creds(), settings, c, testkit.NewFakeClock(t0))
}

func createReq(m sdk.PaymentMethod) sdk.CreatePaymentRequest {
	return sdk.CreatePaymentRequest{
		OperationID: "op_1", AttemptID: attemptRef, ProviderReference: attemptRef,
		Amount: sdk.Money{Amount: 250000, Currency: "INR"}, Method: m, CaptureMethod: sdk.CaptureAutomatic,
		Description: "Order 42", ReturnURL: "https://paymesh.test/return/att", NotifyURL: "https://paymesh.test/hooks",
	}
}

var (
	upiIntent  = sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}
	cardHosted = sdk.PaymentMethod{Type: sdk.MethodCard}
)

func payment(status string, extra map[string]any) map[string]any {
	p := map[string]any{"id": "pay_8Hq2xW", "reference": attemptRef, "status": status, "amount": "2500.00",
		"currency": "INR", "method": "upi", "rrn": "433812345678", "updated_at": "2026-12-04T10:01:30Z"}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func refund(status string) map[string]any {
	return map[string]any{"id": "rfnd_1", "reference": refundRef, "payment_id": "pay_8Hq2xW", "status": status,
		"amount": "100.00", "currency": "INR", "arn": "74332746333", "updated_at": "2026-12-04T11:00:00Z"}
}

// checkAuth asserts the request carries the expected credentials and never the webhook secret.
func checkAuth(t *testing.T, c testkit.Call) {
	t.Helper()
	req := http.Request{Header: c.Header}
	id, secret, ok := req.BasicAuth()
	if !ok || id != testKeyID || secret != testKeySecret {
		t.Errorf("bad basic auth on %s %s", c.Method, c.Path)
	}
	if strings.Contains(string(c.Body), testWebhookSecret) {
		t.Errorf("webhook secret sent on the wire")
	}
}

func authed(t *testing.T, r testkit.Route) testkit.Route {
	return func(c testkit.Call) (int, http.Header, []byte) {
		checkAuth(t, c)
		return r(c)
	}
}

// CNF-REG-01..05: manifest valid, codes agree, interfaces match capabilities, egress declared.
func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	m := New().Manifest()
	if m.Maturity != sdk.MaturityExperimental || New().Info().Maturity != sdk.MaturityExperimental {
		t.Fatal("new adapters start at maturity experimental")
	}
	if m.WebhookCredential() != credWebhookSecret {
		t.Fatalf("webhook credential = %q", m.WebhookCredential())
	}
	if New().Code() != Code || m.Code != Code {
		t.Fatal("code mismatch")
	}
	caps, err := New().Capabilities(context.Background(), newConn(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, mc := range caps.Methods {
		if mc.Verified != sdk.MaturityExperimental {
			t.Fatalf("%s declared %s", mc.Type, mc.Verified)
		}
	}
	if caps.Payment.ThreeDS {
		// Contract 2.1: ThreeDS means "honours CreatePaymentRequest.RequestThreeDS"; this
		// adapter has no per-request 3DS field (3DS runs on the provider's page on its own).
		t.Fatal("ThreeDS declared but RequestThreeDS is not mapped")
	}
	if len(attemptRef) > caps.Payment.ProviderReferenceMaxLen {
		t.Fatal("PayMesh attempt references must fit the provider reference")
	}
	for _, flow := range []struct {
		m    sdk.MethodType
		flow string
	}{{sdk.MethodUPI, "intent"}, {sdk.MethodCard, "hosted"}} {
		if _, ok := caps.SupportsMethod(flow.m, flow.flow); !ok {
			t.Fatalf("%s/%s not declared", flow.m, flow.flow)
		}
		if _, ok := methodFlows[flow.m][flow.flow]; !ok {
			t.Fatalf("%s/%s declared but not implemented", flow.m, flow.flow)
		}
	}
}

// Base URLs come from the manifest egress hosts; base_url overrides them in test only.
func TestBaseURL(t *testing.T) {
	test := testkit.Conn(sdk.EnvTest, nil, nil, nil, nil)
	live := testkit.Conn(sdk.EnvLive, nil, nil, nil, nil)
	if got, want := baseURL(test), "https://"+manifest.EgressHosts[sdk.EnvTest][0]; got != want {
		t.Fatalf("test base = %q, want %q", got, want)
	}
	if got, want := baseURL(live), "https://"+manifest.EgressHosts[sdk.EnvLive][0]; got != want {
		t.Fatalf("live base = %q, want %q", got, want)
	}
	override := map[string]string{settingBaseURL: "http://127.0.0.1:8080/"}
	test.Settings, live.Settings = override, override
	if got := baseURL(test); got != "http://127.0.0.1:8080" {
		t.Fatalf("test override = %q", got)
	}
	if got := baseURL(live); strings.Contains(got, "127.0.0.1") {
		t.Fatal("live connections must ignore base_url")
	}
	test.Settings = map[string]string{settingBaseURL: "ftp://x"}
	if got := baseURL(test); got != "https://"+manifest.EgressHosts[sdk.EnvTest][0] {
		t.Fatalf("invalid override accepted: %q", got)
	}
}

// CNF-STS: each documented status maps to exactly one normalized state, and the tables do not
// map anything undocumented.
func TestStatusMapTotal(t *testing.T) {
	for _, s := range documentedPaymentStatuses {
		if st, ok := paymentStatusMap.Lookup(s); !ok || st == sdk.AttemptUnknown {
			t.Fatalf("payment status %q unmapped", s)
		}
	}
	for _, s := range documentedRefundStatuses {
		if st, ok := refundStatusMap.Lookup(s); !ok || st == sdk.RefundUnknown {
			t.Fatalf("refund status %q unmapped", s)
		}
	}
	if len(paymentStatusMap) != len(documentedPaymentStatuses) || len(refundStatusMap) != len(documentedRefundStatuses) {
		t.Fatal("status tables and documented status lists diverged")
	}
	if st, ok := paymentStatusMap.Lookup("SOMETHING_NEW"); ok || st != "" {
		t.Fatal("undocumented status must not map")
	}
}

// CNF-ERR-01..03: every documented code maps to a known normalized code; unmapped → unknown.
func TestErrorMapTotal(t *testing.T) {
	for _, c := range documentedErrorCodes {
		code, ok := errorMap[c]
		if !ok || !code.Known() || code == sdk.FailUnknown {
			t.Fatalf("code %q → %q (ok=%v)", c, code, ok)
		}
	}
	if len(errorMap) != len(documentedErrorCodes) {
		t.Fatal("errorMap and documentedErrorCodes diverged")
	}
	f := mapFailure(&providerError{Code: "SOMETHING_NEW", Message: "new"})
	if f.Code != sdk.FailUnknown || f.ProviderCode != "SOMETHING_NEW" {
		t.Fatalf("unmapped → %+v", f)
	}
}

// CNF-CRT: UPI intent request mapping and next action.
func TestCreatePaymentUPIIntent(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments", authed(t, func(c testkit.Call) (int, http.Header, []byte) {
		var body createPaymentBody
		if err := json.Unmarshal(c.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Reference != attemptRef || body.Amount != "2500.00" || body.Currency != "INR" ||
			body.Method != "upi" || body.Flow != "intent" || body.NotifyURL != "https://paymesh.test/hooks" {
			t.Errorf("request = %+v", body)
		}
		if c.Header.Get(headerIdempotencyKey) != sdk.IdempotencyKeyFor("op_1", idempotencyKeyMaxLen) {
			t.Errorf("idempotency key = %q", c.Header.Get(headerIdempotencyKey))
		}
		return testkit.JSON(200, payment("created", map[string]any{
			"next_action": map[string]any{"type": "upi_intent", "url": "upi://pay?pa=merchant@bank&am=2500.00"}}))(c)
	}))
	obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(upiIntent))
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.AttemptRequiresAction || obs.ProviderPaymentID != "pay_8Hq2xW" || obs.Source != sdk.SourceSyncResponse ||
		obs.NextAction == nil || obs.NextAction.Type != sdk.NextActionUPIIntent || !strings.HasPrefix(obs.NextAction.UPIIntent.IntentURL, "upi://pay") {
		t.Fatalf("obs = %+v", obs)
	}
	// The same operation always sends the same idempotency key.
	if _, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(upiIntent)); err != nil {
		t.Fatal(err)
	}
	calls := ps.Calls()
	if len(calls) != 2 || calls[0].Header.Get(headerIdempotencyKey) != calls[1].Header.Get(headerIdempotencyKey) {
		t.Fatal("idempotency key not deterministic")
	}
}

// CNF-CRT: card hosted page as a redirect.
func TestCreatePaymentCardRedirect(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments", authed(t, testkit.JSON(200, payment("created", map[string]any{"method": "card",
		"next_action": map[string]any{"type": "redirect", "url": "https://pay.provider.example/hosted/pay_8Hq2xW"}}))))
	obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(cardHosted))
	if err != nil {
		t.Fatal(err)
	}
	if obs.NextAction == nil || obs.NextAction.Type != sdk.NextActionRedirect || obs.NextAction.Redirect.Method != "GET" {
		t.Fatalf("obs = %+v", obs)
	}
	var body createPaymentBody
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	if body.Method != "card" || body.Flow != "redirect" || body.ReturnURL == "" {
		t.Fatalf("request = %+v", body)
	}
}

// A decline is a failed observation with a nil error, never a Go error.
func TestCreatePaymentDeclined(t *testing.T) {
	for _, code := range documentedErrorCodes {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/payments", testkit.JSON(200, payment("failed",
			map[string]any{"error": map[string]any{"code": code, "message": "declined by issuer"}})))
		obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(upiIntent))
		if err != nil {
			t.Fatalf("%s: decline returned an error: %v", code, err)
		}
		if obs.State != sdk.AttemptFailed || obs.Failure == nil || obs.Failure.Code != errorMap[code] || obs.Failure.ProviderCode != code {
			t.Fatalf("%s: obs = %+v failure = %+v", code, obs, obs.Failure)
		}
	}
}

// Requests the adapter refuses are ReachNo and definitive: nothing was sent.
func TestCreatePaymentValidation(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	cases := map[string]sdk.CreatePaymentRequest{}
	r := createReq(upiIntent)
	r.Amount.Currency = "USD"
	cases["currency"] = r
	r = createReq(upiIntent)
	r.Amount.Amount = 0
	cases["amount"] = r
	r = createReq(upiIntent)
	r.ProviderReference = "has space"
	cases["reference"] = r
	r = createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect"}})
	cases["flow"] = r
	r = createReq(sdk.PaymentMethod{Type: sdk.MethodNetbanking})
	cases["method"] = r
	r = createReq(cardHosted)
	r.ReturnURL = ""
	cases["return_url"] = r
	for name, req := range cases {
		_, err := New().CreatePayment(context.Background(), newConn(ps, nil), req)
		if ae := sdk.AsAdapterError(err); ae == nil || ae.ReachedProvider != sdk.ReachNo || !ae.Definitive() {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if n := len(ps.Calls()); n != 0 {
		t.Fatalf("%d requests sent for invalid input", n)
	}
}

// CNF-RCH-03..06 and error classification of provider responses.
func TestHTTPErrors(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		hdr      http.Header
		class    sdk.ErrorClass
		reach    sdk.Reach
		definite bool
		retry    time.Duration
	}{
		{"400", 400, `{"error":{"code":"INVALID_AMOUNT","message":"bad"}}`, nil, sdk.ErrBadRequest, sdk.ReachYes, true, 0},
		{"401", 401, `{"error":{"code":"UNAUTHORIZED","message":"no"}}`, nil, sdk.ErrAuthentication, sdk.ReachYes, true, 0},
		{"409 duplicate", 409, `{"error":{"code":"DUPLICATE_REFERENCE","message":"exists"}}`, nil, sdk.ErrBadRequest, sdk.ReachMaybe, false, 0},
		{"429", 429, `{"error":{"code":"RATE_LIMITED"}}`, http.Header{"Retry-After": {"7"}}, sdk.ErrRateLimited, sdk.ReachYes, true, 7 * time.Second},
		{"500", 500, `oops`, nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, 0},
		{"unparseable 2xx", 200, `{"id":`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, 0},
		{"2xx without our reference", 200, `{"id":"pay_1","reference":"other","status":"created"}`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, 0},
		{"requires action without next_action", 200, `{"id":"pay_1","reference":"` + attemptRef + `","status":"created"}`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/payments", func(testkit.Call) (int, http.Header, []byte) {
				h := http.Header{"Content-Type": {"application/json"}}
				for k, v := range c.hdr {
					h[k] = v
				}
				return c.status, h, []byte(c.body)
			})
			_, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(upiIntent))
			ae := sdk.AsAdapterError(err)
			if ae == nil || ae.Class != c.class || ae.ReachedProvider != c.reach || ae.Definitive() != c.definite || ae.RetryAfter != c.retry {
				t.Fatalf("err = %+v", ae)
			}
		})
	}
}

// CNF-RCH-01..02: connect refused → ReachNo; timeout after write → ReachMaybe.
func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil, nil), createReq(upiIntent))
}

// CNF-STS: by ID, by reference, every documented status, not found.
func TestGetPayment(t *testing.T) {
	for _, s := range documentedPaymentStatuses {
		extra := map[string]any{}
		if s == "created" {
			extra["next_action"] = map[string]any{"type": "upi_intent", "url": "upi://pay?pa=x@y"}
		}
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/payments/by-reference/"+attemptRef, authed(t, testkit.JSON(200, payment(s, extra))))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if obs.State != paymentStatusMap[s] || obs.Source != sdk.SourceStatusInquiry || obs.ProviderStatusRaw != s {
			t.Fatalf("%s: obs = %+v", s, obs)
		}
		if s == "paid" && (obs.AmountCaptured != 250000 || obs.UTR != "433812345678") {
			t.Fatalf("paid: obs = %+v", obs)
		}
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/payments/pay_8Hq2xW", testkit.JSON(200, payment("paid", nil)))
	ps.Handle("GET", "/v1/payments/by-reference/", testkit.Raw(404, "application/json", []byte(`{"error":{"code":"NOT_FOUND"}}`)))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderPaymentID: "pay_8Hq2xW", ProviderReference: attemptRef})
	if err != nil || obs.State != sdk.AttemptSucceeded {
		t.Fatalf("by id: obs = %+v err = %v", obs, err)
	}
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || !obs.NotFound || obs.State != sdk.AttemptUnknown {
		t.Fatalf("not found: obs = %+v err = %v", obs, err)
	}
	// Undocumented status → unknown (the core keeps asking; it never guesses).
	ps.Handle("GET", "/v1/payments/pay_new", testkit.JSON(200, payment("SOMETHING_NEW", map[string]any{"id": "pay_new"})))
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderPaymentID: "pay_new"})
	if err != nil || obs.State != sdk.AttemptUnknown {
		t.Fatalf("undocumented: obs = %+v err = %v", obs, err)
	}
}

// A recorded fixture served by the fake provider (fixtures/README.md).
func TestFixturePaymentPaid(t *testing.T) {
	b, err := os.ReadFile("fixtures/payment_paid.json")
	if err != nil {
		t.Fatal(err)
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/payments/", testkit.Raw(200, "application/json", b))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != 250000 {
		t.Fatalf("obs = %+v err = %v", obs, err)
	}
}

// CNF-RFD: create, status by ID and by reference, every documented status, not found.
func TestRefunds(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments/pay_8Hq2xW/refunds", authed(t, func(c testkit.Call) (int, http.Header, []byte) {
		var body createRefundBody
		_ = json.Unmarshal(c.Body, &body)
		if body.Reference != refundRef || body.Amount != "100.00" || body.Currency != "INR" || c.Header.Get(headerIdempotencyKey) == "" {
			t.Errorf("refund request = %+v", body)
		}
		return testkit.JSON(200, refund("pending"))(c)
	}))
	ps.Handle("GET", "/v1/payments/by-reference/", testkit.JSON(200, payment("paid", nil)))
	req := sdk.CreateRefundRequest{OperationID: "op_r1", RefundID: refundRef, ProviderReference: refundRef,
		Payment: sdk.PaymentRef{ProviderReference: attemptRef}, Amount: sdk.Money{Amount: 10000, Currency: "INR"}}
	obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), req)
	if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "rfnd_1" || obs.Amount.Amount != 10000 {
		t.Fatalf("create: obs = %+v err = %v", obs, err)
	}

	for _, s := range documentedRefundStatuses {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/refunds/rfnd_1", testkit.JSON(200, refund(s)))
		ps.Handle("GET", "/v1/refunds/by-reference/"+refundRef, testkit.JSON(200, refund(s)))
		for _, ref := range []sdk.RefundRef{{ProviderRefundID: "rfnd_1"}, {ProviderReference: refundRef}} {
			obs, err := New().GetRefund(context.Background(), newConn(ps, nil), ref)
			if err != nil || obs.State != refundStatusMap[s] || (s == "failed") != (obs.Failure != nil) {
				t.Fatalf("%s %+v: obs = %+v err = %v", s, ref, obs, err)
			}
		}
	}
	ps = testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/refunds/", testkit.Raw(404, "application/json", []byte(`{"error":{"code":"NOT_FOUND"}}`)))
	obs, err = New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef})
	if err != nil || !obs.NotFound {
		t.Fatalf("not found: obs = %+v err = %v", obs, err)
	}
}

// CNF-CRD-01..04: valid credentials accepted, rejected ones → ErrAuthentication, missing ones
// never sent, and no secret in errors or logs.
func TestCredentialsAndRedaction(t *testing.T) {
	ok := testkit.NewProviderServer(t)
	ok.Handle("GET", "/v1/account", authed(t, testkit.JSON(200, map[string]any{"id": "acct_1"})))
	if err := New().ValidateCredentials(context.Background(), newConn(ok, nil)); err != nil {
		t.Fatal(err)
	}

	var logs testkit.LogCapture
	a := New(WithLogger(logs.Logger()))
	bad := testkit.NewProviderServer(t)
	bad.Handle("GET", "/v1/account", testkit.Raw(401, "application/json",
		[]byte(`{"error":{"code":"UNAUTHORIZED","message":"key rejected (last card 4111 1111 1111 1111)"}}`)))
	err := a.ValidateCredentials(context.Background(), newConn(bad, nil))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication {
		t.Fatalf("err = %v", err)
	}
	testkit.AssertNoSecrets(t, err.Error(), testKeySecret, testWebhookSecret) // PANs are scrubbed from provider text

	// Request and response bodies are logged only through the redactor (CNF-RED-01..03).
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments", testkit.JSON(200, payment("created", map[string]any{
		"next_action": map[string]any{"type": "upi_intent", "url": "upi://pay?pa=x@y"},
		"card_number": "4111111111111111", "signature": testWebhookSecret})))
	if _, err := a.CreatePayment(context.Background(), newConn(ps, nil), createReq(upiIntent)); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "provider response") {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testKeySecret, testWebhookSecret)

	// Missing credentials: refused before anything is sent.
	none := testkit.NewProviderServer(t)
	conn := testkit.Conn(sdk.EnvTest, map[string]string{credKeyID: testKeyID}, nil, none.Client(), nil)
	_, err = New().CreatePayment(context.Background(), conn, createReq(upiIntent))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication || ae.ReachedProvider != sdk.ReachNo || len(none.Calls()) != 0 {
		t.Fatalf("err = %v", err)
	}
}

// CNF-MNY-01..04: exact decimal conversion for exponents 0, 2 and 3; unknown currencies fail.
func TestMoney(t *testing.T) {
	testkit.CheckMoney(t, formatAmount)
	if _, err := formatAmount(sdk.Money{Amount: 1, Currency: "XXX"}); err == nil {
		t.Fatal("unknown currency accepted")
	}
	for s, want := range map[string]int64{"2500.00": 250000, "0.01": 1, "2500": 250000} {
		if got, err := parseAmount(s, "INR"); err != nil || got != want {
			t.Fatalf("%q → %d (%v)", s, got, err)
		}
	}
	if _, err := parseAmount("1.001", "INR"); err == nil {
		t.Fatal("excess precision accepted")
	}
}

// ---- webhooks ----

func webhookEventBody(typ string, data any) []byte {
	b, _ := json.Marshal(map[string]any{"id": "evt_1", "type": typ, "created": t0.Unix(), "data": data})
	return b
}

func signedInput(body []byte, secret string, at time.Time) sdk.WebhookInput {
	ts := strconv.FormatInt(at.Unix(), 10)
	return sdk.WebhookInput{RawBody: body, ReceivedAt: t0, Headers: http.Header{
		headerTimestamp: {ts},
		headerSignature: {hex.EncodeToString(sign([]byte(secret), ts, body))},
	}}
}

func connWithWebhookSecret(secret string) sdk.Connection {
	c := creds()
	c[credWebhookSecret] = secret
	return testkit.Conn(sdk.EnvTest, c, nil, nil, testkit.NewFakeClock(t0))
}

// CNF-WHK-01..03, 06, 07: valid accepted, tampered and wrong-secret rejected, stable dedupe key.
func TestWebhookTamper(t *testing.T) {
	body := webhookEventBody(eventPaymentUpdated, payment("paid", nil))
	testkit.CheckWebhookTamper(t, New(), newConn(nil, nil), signedInput(body, testWebhookSecret, t0),
		connWithWebhookSecret("whsec_wrong"))
}

// CNF-WHK-04, 05: rotation overlap and replay window.
func TestWebhookRotationAndReplay(t *testing.T) {
	a := New()
	ctx := context.Background()
	body := webhookEventBody(eventPaymentUpdated, payment("paid", nil))

	// Rotation: a delivery signed with the previous secret fails against the current one with
	// ErrInvalidSignature (so the core retries), and passes when the core supplies the previous
	// version of the webhook credential.
	const previous = "whsec_previous_DO_NOT_LEAK"
	in := signedInput(body, previous, t0)
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("current secret: err = %v", err)
	}
	if v, err := a.VerifyWebhook(ctx, connWithWebhookSecret(previous), in); err != nil || v.DedupeKey == "" {
		t.Fatalf("previous secret: v = %+v err = %v", v, err)
	}

	// Replay window: a correctly signed but stale or future delivery is rejected.
	for _, skew := range []time.Duration{replayWindow + time.Second, -replayWindow - time.Second} {
		if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), signedInput(body, testWebhookSecret, t0.Add(skew))); !errors.Is(err, sdk.ErrReplayWindow) {
			t.Fatalf("skew %s: err = %v", skew, err)
		}
	}
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), signedInput(body, testWebhookSecret, t0.Add(replayWindow-time.Second))); err != nil {
		t.Fatalf("inside window: %v", err)
	}

	// A redelivery (same body, new timestamp) has the same dedupe key.
	v1, err1 := a.VerifyWebhook(ctx, newConn(nil, nil), signedInput(body, testWebhookSecret, t0))
	v2, err2 := a.VerifyWebhook(ctx, newConn(nil, nil), signedInput(body, testWebhookSecret, t0.Add(time.Minute)))
	if err1 != nil || err2 != nil || v1.DedupeKey != v2.DedupeKey {
		t.Fatalf("redelivery dedupe differs: %v %v", err1, err2)
	}

	// Malformed headers and missing secrets.
	in = signedInput(body, testWebhookSecret, t0)
	in.Headers.Del(headerSignature)
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("missing signature: err = %v", err)
	}
	in = signedInput(body, testWebhookSecret, t0)
	in.Headers.Set(headerTimestamp, strconv.FormatInt(t0.Unix()+1, 10))
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("timestamp not covered by the signature: err = %v", err)
	}
	noSecret := testkit.Conn(sdk.EnvTest, map[string]string{credKeyID: testKeyID}, nil, nil, testkit.NewFakeClock(t0))
	if _, err := a.VerifyWebhook(ctx, noSecret, signedInput(body, testWebhookSecret, t0)); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing secret: err = %v", err)
	}
}

// CNF-PRF-01: VerifyWebhook must stay under 1 ms p99 on a 64 KiB body.
//
//	go test -run '^$' -bench VerifyWebhook ./adapters/template/
func BenchmarkVerifyWebhook64KiB(b *testing.B) {
	body := webhookEventBody(eventPaymentUpdated, map[string]any{"pad": strings.Repeat("x", 64<<10)})
	in := signedInput(body, testWebhookSecret, t0)
	a, conn := New(), newConn(nil, nil)
	for b.Loop() {
		if _, err := a.VerifyWebhook(context.Background(), conn, in); err != nil {
			b.Fatal(err)
		}
	}
}

// CNF-WHK-07, 08: every subscribed event parses; unknown events are ignored, not errors.
func TestParseWebhook(t *testing.T) {
	a, conn := New(), newConn(nil, nil)
	parse := func(body []byte) []sdk.Observation {
		t.Helper()
		v, err := a.VerifyWebhook(context.Background(), conn, signedInput(body, testWebhookSecret, t0))
		if err != nil {
			t.Fatal(err)
		}
		obs, err := a.ParseWebhook(context.Background(), conn, v)
		if err != nil || len(obs) != 1 {
			t.Fatalf("obs = %+v err = %v", obs, err)
		}
		return obs
	}
	obs := parse(webhookEventBody(eventPaymentUpdated, payment("paid", nil)))
	o := obs[0]
	if o.Ignored || o.Kind != sdk.ObsPayment || o.Payment.State != sdk.AttemptSucceeded || o.Payment.Source != sdk.SourceWebhook ||
		o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.Amount.Amount != 250000 || o.Payment.Sequence != t0.Unix() {
		t.Fatalf("payment event = %+v / %+v", o, o.Payment)
	}
	obs = parse(webhookEventBody(eventPaymentUpdated, payment("failed", map[string]any{"error": map[string]any{"code": "UPI_TIMEOUT"}})))
	if obs[0].Payment.Failure == nil || obs[0].Payment.Failure.Code != sdk.FailUPITimeoutCustomer {
		t.Fatalf("failed event = %+v", obs[0].Payment)
	}
	obs = parse(webhookEventBody(eventRefundUpdated, refund("processed")))
	if obs[0].Kind != sdk.ObsRefund || obs[0].Refund.State != sdk.RefundSucceeded || obs[0].RefundRef.ProviderReference != refundRef {
		t.Fatalf("refund event = %+v", obs[0])
	}
	for _, body := range [][]byte{
		webhookEventBody("account.updated", map[string]any{}),
		webhookEventBody(eventPaymentUpdated, payment("SOMETHING_NEW", nil)),
		webhookEventBody(eventPaymentUpdated, "not an object"),
		[]byte(`not json`),
	} {
		if obs := parse(body); !obs[0].Ignored {
			t.Fatalf("%s not ignored: %+v", body, obs[0])
		}
	}
	for _, e := range subscribedEvents {
		if e != eventPaymentUpdated && e != eventRefundUpdated {
			t.Fatalf("subscribed event %q has no parser", e)
		}
	}
}
