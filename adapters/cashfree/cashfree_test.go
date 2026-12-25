package cashfree

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures in this file are synthetic, shaped after the documented Cashfree PG entities
// (API version 2023-08-01, docs reviewed 2026-12-19); none were recorded against an account.

const (
	testClientID     = "TEST_FAKE_APP_ID_123"
	testClientSecret = "cfsk_fake_secret_DO_NOT_LEAK_77aa"
	attemptRef       = "att_01JD6Z8Q7M4X2NABCDEFGHJKMN"
	refundRef        = "rfd_01JD6Z8Q7M4X2NABCDEFGHJKMN"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func creds() map[string]string {
	return map[string]string{credClientID: testClientID, credClientSecret: testClientSecret}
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
		OperationID: "op_1", AttemptID: attemptRef, ProviderReference: attemptRef, IdempotencyKey: "idem_1",
		Amount: sdk.Money{Amount: 250000, Currency: "INR"}, Method: m, CaptureMethod: sdk.CaptureAutomatic,
		Customer:    &sdk.Customer{ID: "cus_42", Email: "c@example.com", Phone: "9999999999", Name: "Cee"},
		Description: "Order 42", ReturnURL: "https://paymesh.test/return/att", NotifyURL: "https://paymesh.test/hooks/cashfree/conn",
		ExpiresAt: t0.Add(30 * time.Minute),
	}
}

func orderJSON(status string) map[string]any {
	return map[string]any{"cf_order_id": 2149460581, "order_id": attemptRef, "entity": "order",
		"order_amount": json.Number("2500.00"), "order_currency": "INR", "order_status": status,
		"payment_session_id": "session_abc123", "order_expiry_time": "2026-12-04T16:00:00+05:30",
		"created_at": "2026-12-04T15:30:00+05:30"}
}

func paymentJSON(id, status, at string, extra map[string]any) map[string]any {
	p := map[string]any{"cf_payment_id": id, "order_id": attemptRef, "entity": "payment",
		"payment_status": status, "payment_amount": json.Number("2500.00"), "payment_currency": "INR",
		"payment_time": at, "payment_completion_time": at, "bank_reference": "433812345678",
		"payment_message": "msg", "payment_group": "upi", "is_captured": status == "SUCCESS",
		"payment_method": map[string]any{"upi": map[string]any{"channel": "collect", "upi_id": "someone@okbank"}}}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	m := New().Manifest()
	if m.Maturity != sdk.MaturityExperimental || New().Info().Maturity != sdk.MaturityExperimental {
		t.Fatal("maturity must be experimental")
	}
	if m.WebhookCredential() != credClientSecret || m.DocsReviewedAt != "2026-12-19" || m.Contract != "2.16" {
		t.Fatalf("manifest = %+v", m)
	}
	caps, _ := New().Capabilities(context.Background(), newConn(nil, nil))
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
	re := regexp.MustCompile(caps.Payment.ProviderReferenceCharset)
	if len(attemptRef) > caps.Payment.ProviderReferenceMaxLen || !re.MatchString(attemptRef) || !refundIDRe.MatchString(refundRef) {
		t.Fatal("PayMesh references must fit")
	}
	if !caps.Payment.CancelPending || caps.Settlement == nil || !caps.Settlement.Settlements || !caps.Settlement.Transactions || caps.Payment.SaveMethod || caps.Idempotency.CreatePayment != sdk.IdempotencyStrong {
		t.Fatalf("caps = %+v", caps)
	}
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); ok {
		t.Fatal("collect must be off by default")
	}
	caps, _ = New().Capabilities(context.Background(), newConn(nil, map[string]string{"upi_collect": "true"}))
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); !ok {
		t.Fatal("collect should be declared when enabled")
	}
}

func TestCreatePaymentPerMethod(t *testing.T) {
	methods := []sdk.PaymentMethod{
		{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}},
		{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "qr"}},
		{Type: sdk.MethodCard},
		{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "HDFC"}},
		{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "paytm"}},
		{Type: sdk.MethodEMI},
		{Type: sdk.MethodPaylater},
	}
	for _, m := range methods {
		for _, mode := range []string{"hosted", "sdk"} {
			t.Run(string(m.Type)+"/"+m.Flow()+"/"+mode, func(t *testing.T) {
				ps := testkit.NewProviderServer(t)
				ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
				obs, err := New().CreatePayment(context.Background(), newConn(ps, map[string]string{"payment_session_mode": mode}), createReq(m))
				if err != nil {
					t.Fatal(err)
				}
				if obs.State != sdk.AttemptRequiresAction || obs.ProviderOrderID != "2149460581" || obs.Source != sdk.SourceSyncResponse {
					t.Fatalf("obs = %+v", obs)
				}
				na := obs.NextAction
				if na == nil || na.Type != sdk.NextActionSDKHandoff || na.SDKHandoff.Provider != "cashfree" {
					t.Fatalf("next action = %+v", na)
				}
				p := na.SDKHandoff.ClientPayload
				if p["payment_session_id"] != "session_abc123" || p["mode"] != "sandbox" {
					t.Fatalf("payload = %v", p)
				}
				if _, ok := p["redirect_target"]; ok != (mode == "hosted") {
					t.Fatalf("redirect_target presence wrong for %s: %v", mode, p)
				}
				b, _ := json.Marshal(na)
				if strings.Contains(string(b), testClientSecret) {
					t.Fatal("next action leaks the secret")
				}
				c := ps.Calls()[0]
				if c.Header.Get("x-client-id") != testClientID || c.Header.Get("x-client-secret") != testClientSecret ||
					c.Header.Get("x-api-version") != "2023-08-01" {
					t.Fatalf("headers = %v", c.Header)
				}
				if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(c.Header.Get("x-idempotency-key")) {
					t.Fatalf("idempotency key = %q", c.Header.Get("x-idempotency-key"))
				}
				if !strings.Contains(string(c.Body), `"order_amount":2500.00,`) {
					t.Fatalf("order_amount not an exact decimal number: %s", c.Body)
				}
				var body map[string]any
				_ = json.Unmarshal(c.Body, &body)
				meta, _ := body["order_meta"].(map[string]any)
				cust, _ := body["customer_details"].(map[string]any)
				if body["order_id"] != attemptRef || body["order_currency"] != "INR" || meta["payment_methods"] != paymentMethodFilters[m.Type] ||
					meta["return_url"] != "https://paymesh.test/return/att" || meta["notify_url"] != "https://paymesh.test/hooks/cashfree/conn" ||
					cust["customer_id"] != "cus42" || cust["customer_phone"] != "9999999999" || body["order_expiry_time"] != "2026-12-04T10:30:00Z" {
					t.Fatalf("body = %s", c.Body)
				}
			})
		}
	}
}

func TestCreatePaymentLiveModeAndRedirect(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
	conn := newConn(ps, map[string]string{"hosted_checkout_url": "https://payments-test.cashfree.com/order/?s={payment_session_id}", "api_version": "2025-01-01"})
	obs, err := New().CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if err != nil {
		t.Fatal(err)
	}
	if obs.NextAction.Type != sdk.NextActionRedirect || obs.NextAction.Redirect.URL != "https://payments-test.cashfree.com/order/?s=session_abc123" || obs.NextAction.Redirect.Method != "GET" {
		t.Fatalf("next action = %+v", obs.NextAction.Redirect)
	}
	if ps.Calls()[0].Header.Get("x-api-version") != "2025-01-01" {
		t.Fatal("api_version setting ignored")
	}
	live := newConn(ps, map[string]string{"payment_session_mode": "sdk"})
	live.Environment = sdk.EnvLive
	obs, err = New().CreatePayment(context.Background(), live, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if err != nil || obs.NextAction.SDKHandoff.ClientPayload["mode"] != "production" {
		t.Fatalf("live obs = %+v err=%v", obs.NextAction, err)
	}
}

func TestIdempotencyKeyDeterministic(t *testing.T) {
	keys := map[string]bool{}
	for i := 0; i < 2; i++ {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
		if _, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard})); err != nil {
			t.Fatal(err)
		}
		keys[ps.Calls()[0].Header.Get("x-idempotency-key")] = true
	}
	if len(keys) != 1 {
		t.Fatalf("idempotency key not deterministic: %v", keys)
	}
	if idempotencyKey("create_payment", "a", "r") == idempotencyKey("create_payment", "b", "r") {
		t.Fatal("different operations share a key")
	}
}

func TestCreatePaymentValidation(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	cases := map[string]func(*sdk.CreatePaymentRequest){
		"long reference":   func(r *sdk.CreatePaymentRequest) { r.ProviderReference = strings.Repeat("x", 46) },
		"bad charset":      func(r *sdk.CreatePaymentRequest) { r.ProviderReference = "att 01" },
		"zero amount":      func(r *sdk.CreatePaymentRequest) { r.Amount.Amount = 0 },
		"below INR 1":      func(r *sdk.CreatePaymentRequest) { r.Amount.Amount = 99 },
		"unusable phone":   func(r *sdk.CreatePaymentRequest) { r.Customer.Phone = "12345" },
		"unknown currency": func(r *sdk.CreatePaymentRequest) { r.Amount.Currency = "XXX" },
		"missing phone":    func(r *sdk.CreatePaymentRequest) { r.Customer = nil },
	}
	for name, mut := range cases {
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		mut(&req)
		_, err := New().CreatePayment(context.Background(), newConn(ps, nil), req)
		ae := sdk.AsAdapterError(err)
		if ae == nil || ae.ReachedProvider != sdk.ReachNo || !ae.Definitive() {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if len(ps.Calls()) != 0 {
		t.Fatal("invalid requests must not reach the provider")
	}
	// default_customer_phone fills a missing phone; customer_id is derived.
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	req.Customer = nil
	if _, err := New().CreatePayment(context.Background(), newConn(ps, map[string]string{"default_customer_phone": "8888888888"}), req); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	cust := body["customer_details"].(map[string]any)
	if cust["customer_phone"] != "8888888888" || !customerIDRe.MatchString(cust["customer_id"].(string)) {
		t.Fatalf("customer = %v", cust)
	}
}

func TestCreatePaymentErrors(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		hdr      http.Header
		class    sdk.ErrorClass
		reach    sdk.Reach
		definite bool
		code     string
		retry    time.Duration
	}{
		{"validation", 400, `{"message":"order_amount : invalid value","code":"order_amount_invalid","type":"invalid_request_error"}`,
			nil, sdk.ErrBadRequest, sdk.ReachYes, true, "order_amount_invalid", 0},
		{"auth", 401, `{"message":"authentication Failed","code":"request_failed","type":"authentication_error"}`,
			nil, sdk.ErrAuthentication, sdk.ReachYes, true, "request_failed", 0},
		{"not found", 404, `{"message":"order not found","code":"order_not_found","type":"invalid_request_error"}`,
			nil, sdk.ErrNotFound, sdk.ReachYes, true, "order_not_found", 0},
		{"duplicate", 409, `{"message":"order with same id is already present","code":"order_already_exists","type":"invalid_request_error"}`,
			nil, sdk.ErrBadRequest, sdk.ReachMaybe, false, "order_already_exists", 0},
		{"idempotency mismatch", 422, `{"message":"idempotency key reused","code":"request_invalid","type":"idempotency_error"}`,
			nil, sdk.ErrBadRequest, sdk.ReachMaybe, false, "request_invalid", 0},
		{"already paid", 400, `{"message":"order already paid","code":"order_already_paid","type":"invalid_request_error"}`,
			nil, sdk.ErrBadRequest, sdk.ReachMaybe, false, "order_already_paid", 0},
		{"server error as 400", 400, `{"message":"internal","code":"request_failed","type":"api_error"}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "request_failed", 0},
		{"timeout as 400", 400, `{"message":"timed out","code":"api_request_timeout","type":"invalid_request_error"}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "api_request_timeout", 0},
		{"rate limited", 429, `{"message":"Too many requests","code":"request_failed","type":"rate_limit_error"}`,
			http.Header{"X-Ratelimit-Retry": {"3"}}, sdk.ErrRateLimited, sdk.ReachYes, true, "request_failed", 3 * time.Second},
		{"rate limited retry-after", 429, `{}`,
			http.Header{"Retry-After": {"5"}}, sdk.ErrRateLimited, sdk.ReachYes, true, "", 5 * time.Second},
		{"server error", 500, `{"message":"internal","code":"internal_error","type":"api_error"}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "internal_error", 0},
		{"bank failure", 502, `{"message":"bank failed","code":"bank_processing_failure","type":"api_error"}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "bank_processing_failure", 0},
		{"unparseable 2xx", 200, `{"order_id":`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, "", 0},
		{"2xx without session", 200, `{"order_id":"x","order_status":"ACTIVE"}`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/pg/orders", func(testkit.Call) (int, http.Header, []byte) {
				h := http.Header{"Content-Type": {"application/json"}}
				for k, v := range c.hdr {
					h[k] = v
				}
				return c.status, h, []byte(c.body)
			})
			_, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
			ae := sdk.AsAdapterError(err)
			if ae == nil || ae.Class != c.class || ae.ReachedProvider != c.reach || ae.Definitive() != c.definite ||
				ae.ProviderCode != c.code || ae.RetryAfter != c.retry {
				t.Fatalf("got %+v", ae)
			}
			if strings.Contains(err.Error(), testClientSecret) {
				t.Fatal("secret in error string")
			}
		})
	}
}

func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
}

func TestMissingCredentials(t *testing.T) {
	conn := testkit.Conn(sdk.EnvTest, map[string]string{credClientID: testClientID}, nil, testkit.NewProviderServer(t).Client(), nil)
	_, err := New().CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateCredentials(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/pg/orders/", testkit.Raw(404, "application/json", []byte(`{"message":"order not found","code":"order_not_found"}`)))
	if err := New().ValidateCredentials(context.Background(), newConn(ps, nil)); err != nil {
		t.Fatal(err)
	}
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/pg/orders/", testkit.Raw(401, "application/json", []byte(`{"message":"authentication Failed","code":"request_failed","type":"authentication_error"}`)))
	err := New().ValidateCredentials(context.Background(), newConn(ps2, nil))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication || strings.Contains(err.Error(), testClientSecret) {
		t.Fatalf("err = %v", err)
	}
	if err := New().Probe(context.Background(), newConn(ps, nil)); err != nil {
		t.Fatal(err)
	}
}

func TestStatusMapTotality(t *testing.T) {
	for _, s := range orderStatuses {
		if _, ok := orderStatusMap.Lookup(s); !ok {
			t.Fatalf("order status %q unmapped", s)
		}
	}
	for _, s := range paymentStatuses {
		if _, ok := paymentStatusMap.Lookup(s); !ok {
			t.Fatalf("payment status %q unmapped", s)
		}
	}
	for _, s := range refundStatuses {
		if _, ok := refundStatusMap.Lookup(s); !ok {
			t.Fatalf("refund status %q unmapped", s)
		}
	}
	if len(orderStatusMap) != len(orderStatuses) || len(paymentStatusMap) != len(paymentStatuses) || len(refundStatusMap) != len(refundStatuses) {
		t.Fatal("status tables and documented lists diverged")
	}
}

func TestErrorMapTotality(t *testing.T) {
	for _, c := range listedErrorCodes {
		code, ok := errorMap[c]
		if !ok || !code.Known() || code == sdk.FailUnknown {
			t.Fatalf("code %q mapped to %q (ok=%v)", c, code, ok)
		}
	}
	for k, c := range errorMap {
		if !c.Known() {
			t.Fatalf("%q maps to unknown normalized code %q", k, c)
		}
	}
	f := mapFailure(payment{PaymentStatus: "FAILED", PaymentGroup: "credit_card", ErrorDetails: &errorDetails{ErrorCode: "SOMETHING_NEW"}}, nil)
	if f.Code != sdk.FailUnknown || f.ProviderCode != "SOMETHING_NEW" {
		t.Fatalf("unmapped → %+v", f)
	}
}

func getServer(t *testing.T, order map[string]any, payments ...any) *testkit.ProviderServer {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/pg/orders/"+attemptRef, testkit.JSON(200, order))
	if payments == nil {
		payments = []any{}
	}
	ps.Handle("GET", "/pg/orders/"+attemptRef+"/payments", testkit.JSON(200, payments))
	return ps
}

func TestGetPaymentStatusMapping(t *testing.T) {
	ref := sdk.PaymentRef{ProviderReference: attemptRef}
	for status, want := range paymentStatusMap {
		t.Run("payment/"+status, func(t *testing.T) {
			ps := getServer(t, orderJSON("ACTIVE"), paymentJSON("5114910000001", status, "2026-12-04T15:31:00+05:30", map[string]any{
				"error_details": map[string]any{"error_code": "TRANSACTION_DECLINED", "error_description": "declined", "error_reason": "user_decline", "error_source": "bank"}}))
			obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
			if err != nil {
				t.Fatal(err)
			}
			if obs.State != want || obs.ProviderPaymentID != "5114910000001" || obs.Source != sdk.SourceStatusInquiry {
				t.Fatalf("obs = %+v", obs)
			}
			switch {
			case status == "FAILED" && obs.Failure.Code != sdk.FailUPICustomerDeclined:
				t.Fatalf("failure = %+v", obs.Failure)
			case status == "CANCELLED" && obs.Failure.Code != sdk.FailExpired:
				t.Fatalf("failure = %+v", obs.Failure)
			case status == "USER_DROPPED" && obs.Failure.Code != sdk.FailCancelled:
				t.Fatalf("failure = %+v", obs.Failure)
			case want == sdk.AttemptSucceeded && (obs.AmountCaptured != 250000 || obs.UTR != "433812345678" || obs.MethodDetails.PayerVPAMasked != "so****@okbank"):
				t.Fatalf("succeeded obs = %+v", obs)
			}
		})
	}
	for status, want := range orderStatusMap {
		t.Run("order/"+status, func(t *testing.T) {
			ps := getServer(t, orderJSON(status))
			obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
			if err != nil || obs.State != want || obs.ProviderOrderID != "2149460581" {
				t.Fatalf("obs = %+v err=%v", obs, err)
			}
			if status == "PAID" && obs.AmountCaptured != 250000 {
				t.Fatalf("paid amount = %d", obs.AmountCaptured)
			}
		})
	}
	t.Run("undocumented", func(t *testing.T) {
		ps := getServer(t, orderJSON("WEIRD"))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
		if err != nil || obs.State != sdk.AttemptUnknown {
			t.Fatalf("obs=%+v err=%v", obs, err)
		}
	})
}

func TestGetPaymentPrecedence(t *testing.T) {
	ref := sdk.PaymentRef{ProviderReference: attemptRef}
	// SUCCESS wins over a later FAILED; a second SUCCESS is a duplicate.
	ps := getServer(t, orderJSON("PAID"),
		paymentJSON("1", "FAILED", "2026-12-04T15:30:00+05:30", nil),
		paymentJSON("2", "SUCCESS", "2026-12-04T15:31:00+05:30", nil),
		paymentJSON("3", "SUCCESS", "2026-12-04T15:32:00+05:30", nil),
		paymentJSON("4", "FAILED", "2026-12-04T15:33:00+05:30", nil))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.ProviderPaymentID != "2" || len(obs.DuplicateProviderPayments) != 1 || obs.DuplicateProviderPayments[0] != "3" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	// ACTIVE: the latest payment decides (customer retried after a failure).
	ps = getServer(t, orderJSON("ACTIVE"),
		paymentJSON("1", "FAILED", "2026-12-04T15:30:00+05:30", nil),
		paymentJSON("2", "PENDING", "2026-12-04T15:31:00+05:30", nil))
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.State != sdk.AttemptProcessing || obs.ProviderPaymentID != "2" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	// EXPIRED order with a failed payment → expired.
	ps = getServer(t, orderJSON("EXPIRED"), paymentJSON("1", "FAILED", "2026-12-04T15:30:00+05:30", nil))
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.State != sdk.AttemptExpired || obs.Failure.Code != sdk.FailExpired {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	// Numeric cf_payment_id (older API versions) decodes.
	ps = getServer(t, orderJSON("ACTIVE"), paymentJSON("x", "PENDING", "2026-12-04T15:30:00+05:30", map[string]any{"cf_payment_id": 885473311}))
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.ProviderPaymentID != "885473311" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestGetPaymentFailureMapping(t *testing.T) {
	cases := []struct {
		group, code, reason string
		want                sdk.FailureCode
	}{
		{"upi", "TRANSACTION_DECLINED", "user_decline", sdk.FailUPICustomerDeclined},
		{"upi_credit_card", "TRANSACTION_DECLINED", "daily_amount_limit", sdk.FailUPIDailyLimitExceeded},
		{"upi", "TRANSACTION_DECLINED", "debit_failed", sdk.FailProcessingError},
		{"upi", "TRANSACTION_CANCELLED", "request_expired", sdk.FailUPITimeoutCustomer},
		{"upi", "VALIDATION_FAILURE", "VPA_not_exist", sdk.FailUPIVPAInvalid},
		{"upi", "NETWORK_ERROR", "system_error", sdk.FailUPIBankUnavailable},
		{"credit_card", "TRANSACTION_DECLINED", "", sdk.FailCardDeclined},
		{"credit_card", "TRANSACTION_DECLINED", "auth_failure", sdk.FailAuthenticationFailed},
		{"credit_card", "TRANSACTION_DECLINED", "fraud_detected", sdk.FailRiskRejectedByProvider},
		{"credit_card", "VALIDATION_FAILURE", "invalid_cvv", sdk.FailIncorrectCVC},
		{"debit_card", "TRANSACTION_DECLINED", "insufficient_funds", sdk.FailInsufficientFunds},
		{"net_banking", "NETWORK_ERROR", "bank_offline", sdk.FailNetbankingBankUnavailable},
		{"net_banking", "NETWORK_ERROR", "response_awaited", sdk.FailUnknown},
		{"credit_card", "NEW_CODE_X", "new_reason", sdk.FailUnknown},
	}
	for _, c := range cases {
		ps := getServer(t, orderJSON("ACTIVE"), paymentJSON("1", "FAILED", "2026-12-04T15:30:00+05:30", map[string]any{
			"payment_group": c.group, "error_details": map[string]any{"error_code": c.code, "error_reason": c.reason, "error_description": "failed"}}))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != c.want || obs.Failure.ProviderCode != c.code {
			t.Fatalf("%s/%s/%s: %+v err=%v", c.group, c.code, c.reason, obs.Failure, err)
		}
	}
}

func TestGetPaymentNotFound(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/pg/orders/", testkit.Raw(404, "application/json", []byte(`{"message":"order not found","code":"order_not_found","type":"invalid_request_error"}`)))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || !obs.NotFound || obs.State != sdk.AttemptUnknown {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestGetPaymentBadAmount(t *testing.T) {
	ps := getServer(t, orderJSON("ACTIVE"), paymentJSON("1", "SUCCESS", "2026-12-04T15:30:00+05:30", map[string]any{"payment_amount": json.Number("2500.001")}))
	_, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrProtocol {
		t.Fatalf("err = %v", err)
	}
}

func TestCancelPending(t *testing.T) {
	cases := map[string]sdk.AttemptState{
		"TERMINATED": sdk.AttemptCancelled, "TERMINATION_REQUESTED": sdk.AttemptProcessing, "PAID": sdk.AttemptSucceeded, "ACTIVE": sdk.AttemptProcessing,
	}
	for status, want := range cases {
		pay := map[string]string{"PAID": "SUCCESS", "ACTIVE": "PENDING"}[status]
		ps := getServer(t, orderJSON(status), paymentJSON("5114910000001", pay, "2026-12-04T15:31:00+05:30", nil))
		ps.Handle("PATCH", "/pg/orders/"+attemptRef, testkit.JSON(200, orderJSON(status)))
		obs, err := New().CancelPending(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != want {
			t.Fatalf("%s: obs=%+v err=%v", status, obs, err)
		}
		if status == "PAID" && obs.ProviderPaymentID != "5114910000001" {
			t.Fatalf("paid order without its payment: %+v", obs)
		}
		var body map[string]any
		_ = json.Unmarshal(ps.Calls()[0].Body, &body)
		if body["order_status"] != "TERMINATED" {
			t.Fatalf("body = %v", body)
		}
	}
}

func refundJSON(status string) map[string]any {
	return map[string]any{"cf_refund_id": "refund_cf_1", "cf_payment_id": "5114910000001", "refund_id": refundRef,
		"order_id": attemptRef, "entity": "refund", "refund_amount": json.Number("1000.00"), "refund_currency": "INR",
		"refund_status": status, "refund_arn": "ARN123", "status_description": "desc", "refund_type": "MERCHANT_INITIATED",
		"refund_speed": map[string]any{"requested": "INSTANT", "accepted": "INSTANT", "processed": "INSTANT"},
		"created_at":   "2026-12-04T15:40:00+05:30"}
}

func TestCreateRefund(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders/"+attemptRef+"/refunds", testkit.JSON(200, refundJSON("PENDING")))
	req := sdk.CreateRefundRequest{OperationID: "op_r", ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderReference: attemptRef},
		Amount: sdk.Money{Amount: 100000, Currency: "INR"}, Speed: "instant", Reason: "customer request"}
	obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), req)
	if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "refund_cf_1" || obs.Amount.Amount != 100000 ||
		obs.SpeedProcessed != "instant" || obs.ARN != "ARN123" || obs.Origin != "" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	c := ps.Calls()[0]
	if !strings.Contains(string(c.Body), `"refund_amount":1000.00`) {
		t.Fatalf("body = %s", c.Body)
	}
	var body map[string]any
	_ = json.Unmarshal(c.Body, &body)
	if body["refund_id"] != refundRef || body["refund_speed"] != "INSTANT" || body["refund_note"] != "customer request" || c.Header.Get("x-idempotency-key") == "" {
		t.Fatalf("body = %v", body)
	}
	// Over-refund: a definitive 400.
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("POST", "/pg/orders/", testkit.Raw(400, "application/json", []byte(`{"message":"refund amount greater than refundable","code":"refund_amount_invalid","type":"invalid_request_error"}`)))
	_, err = New().CreateRefund(context.Background(), newConn(ps2, nil), req)
	if ae := sdk.AsAdapterError(err); ae == nil || !ae.Definitive() || ae.ProviderCode != "refund_amount_invalid" {
		t.Fatalf("err = %v", err)
	}
	// Duplicate refund_id: not definitive.
	ps3 := testkit.NewProviderServer(t)
	ps3.Handle("POST", "/pg/orders/", testkit.Raw(409, "application/json", []byte(`{"message":"duplicate","code":"refund_already_exists","type":"invalid_request_error"}`)))
	_, err = New().CreateRefund(context.Background(), newConn(ps3, nil), req)
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Definitive() {
		t.Fatalf("err = %v", err)
	}
	bad := req
	bad.ProviderReference = "r"
	if _, err := New().CreateRefund(context.Background(), newConn(ps, nil), bad); sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
		t.Fatalf("short refund id err = %v", err)
	}
}

func TestGetRefund(t *testing.T) {
	ref := sdk.RefundRef{ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderReference: attemptRef}}
	for status, want := range refundStatusMap {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/pg/orders/"+attemptRef+"/refunds/"+refundRef, testkit.JSON(200, refundJSON(status)))
		obs, err := New().GetRefund(context.Background(), newConn(ps, nil), ref)
		if err != nil || obs.State != want || obs.Source != sdk.SourceStatusInquiry {
			t.Fatalf("%s: obs=%+v err=%v", status, obs, err)
		}
		if want == sdk.RefundFailed && obs.Failure == nil {
			t.Fatal("failed refund without failure")
		}
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/pg/orders/", testkit.Raw(404, "application/json", []byte(`{"message":"refund not found","code":"refund_get_not_found"}`)))
	obs, err := New().GetRefund(context.Background(), newConn(ps, nil), ref)
	if err != nil || !obs.NotFound {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	auto := refundJSON("SUCCESS")
	auto["refund_type"] = "PAYMENT_AUTO_REFUND"
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/pg/orders/", testkit.JSON(200, auto))
	obs, err = New().GetRefund(context.Background(), newConn(ps2, nil), ref)
	if err != nil || obs.Origin != "provider_auto" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func sign(ts string, body []byte, secret string) string {
	return base64.StdEncoding.EncodeToString(sdk.HMACSHA256([]byte(secret), append([]byte(ts), body...)))
}

func webhookInput(body []byte) sdk.WebhookInput {
	ts := strconv.FormatInt(t0.Unix(), 10)
	return sdk.WebhookInput{RawBody: body, ReceivedAt: t0, Headers: http.Header{
		"X-Webhook-Timestamp": {ts},
		"X-Webhook-Signature": {sign(ts, body, testClientSecret)},
		"Content-Type":        {"application/json"},
	}}
}

func paymentEvent(typ, status string) []byte {
	b, _ := json.Marshal(map[string]any{
		"data": map[string]any{
			"order":   map[string]any{"order_id": attemptRef, "order_amount": json.Number("2500.00"), "order_currency": "INR"},
			"payment": paymentJSON("5114910000001", status, "2026-12-04T15:31:00+05:30", nil),
			"error_details": map[string]any{"error_code": "TRANSACTION_DECLINED", "error_description": "declined",
				"error_reason": "user_decline", "error_source": "bank"},
			"customer_details": map[string]any{"customer_phone": "9999999999"},
		},
		"event_time": "2026-12-04T15:31:05+05:30", "type": typ})
	return b
}

func refundEvent(typ, status string) []byte {
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"refund": refundJSON(status)},
		"event_time": "2026-12-04T15:41:00+05:30", "type": typ})
	return b
}

func wrongSecretConn() sdk.Connection {
	c := creds()
	c[credClientSecret] = "another_secret"
	return testkit.Conn(sdk.EnvTest, c, nil, nil, testkit.NewFakeClock(t0))
}

func TestWebhookTamper(t *testing.T) {
	body := paymentEvent("PAYMENT_SUCCESS_WEBHOOK", "SUCCESS")
	testkit.CheckWebhookTamper(t, New(), newConn(nil, nil), webhookInput(body), wrongSecretConn())
	// The signature has no separator between timestamp and body.
	in := webhookInput(body)
	ts := in.Headers.Get("X-Webhook-Timestamp")
	in.Headers.Set("X-Webhook-Signature", sign(ts+".", body, testClientSecret))
	if _, err := New().VerifyWebhook(context.Background(), newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("dotted signature: err = %v", err)
	}
}

func TestWebhookVerifyEdgeCases(t *testing.T) {
	a := New()
	ctx := context.Background()
	body := paymentEvent("PAYMENT_SUCCESS_WEBHOOK", "SUCCESS")

	// Replay window: 24 hours either way, so that late retries are still taken.
	for _, skew := range []time.Duration{25 * time.Hour, -25 * time.Hour} {
		conn := testkit.Conn(sdk.EnvTest, creds(), nil, nil, testkit.NewFakeClock(t0.Add(skew)))
		if _, err := a.VerifyWebhook(ctx, conn, webhookInput(body)); !errors.Is(err, sdk.ErrReplayWindow) {
			t.Fatalf("skew %s: err = %v", skew, err)
		}
	}
	conn := testkit.Conn(sdk.EnvTest, creds(), nil, nil, testkit.NewFakeClock(t0.Add(43*time.Minute)))
	v, err := a.VerifyWebhook(ctx, conn, webhookInput(body))
	if err != nil || !v.Timestamp.Equal(t0) || v.DedupeKey == "" {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	// Millisecond timestamps.
	ms := strconv.FormatInt(t0.UnixMilli(), 10)
	in := sdk.WebhookInput{RawBody: body, Headers: http.Header{"X-Webhook-Timestamp": {ms}, "X-Webhook-Signature": {sign(ms, body, testClientSecret)}}}
	if v, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); err != nil || !v.Timestamp.Equal(t0) {
		t.Fatalf("ms timestamp: v=%+v err=%v", v, err)
	}
	// Garbled timestamp with a matching signature → invalid.
	in = sdk.WebhookInput{RawBody: body, Headers: http.Header{"X-Webhook-Timestamp": {"abc"}, "X-Webhook-Signature": {sign("abc", body, testClientSecret)}}}
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("garbled ts err = %v", err)
	}
	// Signature over a different timestamp.
	in = webhookInput(body)
	in.Headers.Set("X-Webhook-Timestamp", strconv.FormatInt(t0.Unix()+1, 10))
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("ts tamper err = %v", err)
	}
	// Missing headers / secret.
	in = webhookInput(body)
	in.Headers.Del("X-Webhook-Signature")
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("missing sig err = %v", err)
	}
	noSecret := testkit.Conn(sdk.EnvTest, map[string]string{credClientID: testClientID}, nil, nil, testkit.NewFakeClock(t0))
	if _, err := a.VerifyWebhook(ctx, noSecret, webhookInput(body)); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing secret err = %v", err)
	}
	// Dedupe: a hash of the signed body. The unsigned x-idempotency-key header is recorded but never
	// changes the key (a replay inside the window with new ids is still one webhook), and the
	// key is stable across redeliveries with new timestamps.
	v1, _ := a.VerifyWebhook(ctx, newConn(nil, nil), webhookInput(body))
	for _, id := range []string{"wh_1", "wh_forged_2"} {
		in = webhookInput(body)
		in.Headers.Set("X-Idempotency-Key", id)
		if v, err := a.VerifyWebhook(ctx, newConn(nil, nil), in); err != nil || v.DedupeKey != v1.DedupeKey || v.ProviderEventID != id {
			t.Fatalf("x-idempotency-key %s: dedupe = %q, event id %q, err %v", id, v.DedupeKey, v.ProviderEventID, err)
		}
	}
	if v1.DedupeKey != sdk.DedupeHash(Code, string(body)) {
		t.Fatalf("dedupe = %q", v1.DedupeKey)
	}
	ts2 := strconv.FormatInt(t0.Unix()+30, 10)
	in2 := sdk.WebhookInput{RawBody: body, Headers: http.Header{"X-Webhook-Timestamp": {ts2}, "X-Webhook-Signature": {sign(ts2, body, testClientSecret)}}}
	v2, err := a.VerifyWebhook(ctx, newConn(nil, nil), in2)
	if err != nil || v1.DedupeKey != v2.DedupeKey {
		t.Fatalf("redelivery dedupe differs: %v", err)
	}
}

func parse(t *testing.T, body []byte) sdk.Observation {
	t.Helper()
	a := New()
	v, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), webhookInput(body))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), newConn(nil, nil), v)
	if err != nil || len(obs) != 1 {
		t.Fatalf("obs=%v err=%v", obs, err)
	}
	return obs[0]
}

func TestParseWebhookEvents(t *testing.T) {
	cases := []struct {
		typ, status string
		want        sdk.AttemptState
		fail        sdk.FailureCode
	}{
		{"PAYMENT_SUCCESS_WEBHOOK", "SUCCESS", sdk.AttemptSucceeded, ""},
		{"PAYMENT_FAILED_WEBHOOK", "FAILED", sdk.AttemptFailed, sdk.FailUPICustomerDeclined},
		{"PAYMENT_USER_DROPPED_WEBHOOK", "USER_DROPPED", sdk.AttemptFailed, sdk.FailCancelled},
	}
	for _, c := range cases {
		o := parse(t, paymentEvent(c.typ, c.status))
		if o.Kind != sdk.ObsPayment || o.Ignored || o.EventType != c.typ || o.Payment.State != c.want || o.Payment.Source != sdk.SourceWebhook ||
			o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.ProviderPaymentID != "5114910000001" || o.PaymentRef.Amount.Amount != 250000 {
			t.Fatalf("%s: %+v %+v", c.typ, o.Payment, o.PaymentRef)
		}
		if c.fail != "" && (o.Payment.Failure == nil || o.Payment.Failure.Code != c.fail) {
			t.Fatalf("%s failure = %+v", c.typ, o.Payment.Failure)
		}
		if !o.Payment.ObservedAt.Equal(time.Date(2026, 12, 4, 10, 1, 5, 0, time.UTC)) {
			t.Fatalf("observed at = %v", o.Payment.ObservedAt)
		}
	}
	for status, want := range refundStatusMap {
		o := parse(t, refundEvent("REFUND_STATUS_WEBHOOK", status))
		if o.Kind != sdk.ObsRefund || o.Refund.State != want || o.RefundRef.ProviderReference != refundRef || o.RefundRef.ProviderRefundID != "refund_cf_1" ||
			o.RefundRef.Payment.ProviderReference != attemptRef || o.RefundRef.Payment.ProviderPaymentID != "5114910000001" || o.Refund.Origin != "" {
			t.Fatalf("%s: %+v %+v", status, o.Refund, o.RefundRef)
		}
	}
	for _, typ := range []string{"PAYMENT_CHARGES_WEBHOOK", "SETTLEMENT_STATUS_WEBHOOK", "AUTO_REFUND_STATUS_WEBHOOK", ""} {
		if o := parse(t, paymentEvent(typ, "SUCCESS")); !o.Ignored {
			t.Fatalf("%q not ignored", typ)
		}
	}
}

func TestParseWebhookMalformed(t *testing.T) {
	bodies := [][]byte{
		[]byte(`not json`),
		[]byte(`{"type":"PAYMENT_SUCCESS_WEBHOOK","data":{}}`),
		[]byte(`{"type":"REFUND_STATUS_WEBHOOK","data":{"refund":{}}}`),
		[]byte(`{"type":"PAYMENT_SUCCESS_WEBHOOK","data":{"order":{"order_id":"a"},"payment":{"payment_status":"SUCCESS","payment_amount":"1.234","payment_currency":"INR"}}}`),
	}
	for _, b := range bodies {
		if _, err := New().ParseWebhook(context.Background(), newConn(nil, nil), sdk.VerifiedWebhook{RawBody: b}); err == nil {
			t.Fatalf("expected error for %s", b)
		}
	}
}

func TestMoney(t *testing.T) {
	testkit.CheckMoney(t, func(m sdk.Money) (string, error) { return sdk.FormatDecimal(m.Amount, m.Currency) })
	for _, c := range []struct {
		m    sdk.Money
		want string
	}{{sdk.Money{Amount: 100, Currency: "INR"}, `"order_amount":1.00,`}, {sdk.Money{Amount: 123456789, Currency: "INR"}, `"order_amount":1234567.89,`}} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		req.Amount = c.m
		_, _ = New().CreatePayment(context.Background(), newConn(ps, nil), req) // the canned answer has another amount
		if !strings.Contains(string(ps.Calls()[0].Body), c.want) {
			t.Fatalf("body = %s", ps.Calls()[0].Body)
		}
	}
	for _, c := range []struct {
		s    string
		want int64
	}{{"2500.00", 250000}, {"0.01", 1}, {"10", 1000}, {"10.5", 1050}} {
		got, err := amountOf(json.Number(c.s), "INR")
		if err != nil || got != c.want {
			t.Fatalf("%s → %d err=%v", c.s, got, err)
		}
	}
	if _, err := amountOf("1.001", "INR"); err == nil {
		t.Fatal("over-precise amount accepted")
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	a := New(WithLogger(lc.Logger()))
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/orders/"+attemptRef+"/refunds", testkit.Raw(400, "application/json",
		[]byte(`{"message":"card 4111 1111 1111 1111 refused","code":"refund_invalid","type":"invalid_request_error"}`)))
	ps.Handle("POST", "/pg/orders", testkit.JSON(200, orderJSON("ACTIVE")))
	ps.Handle("GET", "/pg/orders/"+attemptRef, testkit.JSON(200, orderJSON("ACTIVE")))
	ps.Handle("GET", "/pg/orders/"+attemptRef+"/payments", testkit.JSON(200, []any{paymentJSON("1", "FAILED", "2026-12-04T15:30:00+05:30", map[string]any{
		"payment_method": map[string]any{"card": map[string]any{"card_number": "4111111111111111", "card_network": "visa"}},
		"error_details":  map[string]any{"error_code": "TRANSACTION_DECLINED", "error_description": "card 4111111111111111 declined"},
		"payment_group":  "credit_card"})}))
	conn := newConn(ps, nil)
	if _, err := a.CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodUPI})); err != nil {
		t.Fatal(err)
	}
	obs, err := a.GetPayment(context.Background(), conn, sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := a.CreateRefund(context.Background(), conn, sdk.CreateRefundRequest{ProviderReference: refundRef,
		Payment: sdk.PaymentRef{ProviderReference: attemptRef}, Amount: sdk.Money{Amount: 100, Currency: "INR"}})
	if rerr == nil {
		t.Fatal("expected refund error")
	}
	out := lc.String()
	if !strings.Contains(out, "cashfree response") {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testClientSecret, "c@example.com", "9999999999", "someone@okbank")
	testkit.AssertNoSecrets(t, rerr.Error(), testClientSecret)
	testkit.AssertNoSecrets(t, obs.Failure.Message)
	if obs.MethodDetails.CardLast4 != "1111" {
		t.Fatalf("last4 = %q", obs.MethodDetails.CardLast4)
	}
}
