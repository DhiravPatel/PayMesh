package razorpay

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures in this file are synthetic, shaped after the documented Razorpay entities
// (docs reviewed 2026-12-19); none were recorded against a Razorpay account.

const (
	testKeyID         = "rzp_test_FAKEKEY1234"
	testKeySecret     = "fake_key_secret_DO_NOT_LEAK_9f8e7d"
	testWebhookSecret = "fake_webhook_secret_DO_NOT_LEAK_1a2b"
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
		Customer:    &sdk.Customer{Email: "c@example.com", Phone: "+919999999999", Name: "C"},
		Description: "Order 42", ReturnURL: "https://paymesh.test/return/att", NotifyURL: "https://paymesh.test/hooks",
		BrowserInfo: &sdk.BrowserInfo{IP: "203.0.113.9", UserAgent: "UA"},
	}
}

func orderJSON(id, status string) map[string]any {
	return map[string]any{"id": id, "entity": "order", "amount": 250000, "amount_paid": 0, "amount_due": 250000,
		"currency": "INR", "receipt": attemptRef, "status": status, "attempts": 0, "notes": []any{}, "created_at": 1764842400}
}

func paymentJSON(id, status string, extra map[string]any) map[string]any {
	p := map[string]any{"id": id, "entity": "payment", "amount": 250000, "currency": "INR", "status": status,
		"order_id": "order_X1", "method": "upi", "captured": status == "captured" || status == "refunded", "vpa": "someone@okbank",
		"fee": 5900, "tax": 900, "notes": map[string]any{noteRef: attemptRef},
		"acquirer_data": map[string]any{"rrn": "433812345678"}, "created_at": 1764842500,
		"error_code": nil, "error_description": nil, "error_reason": nil}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func list(items ...any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"entity": "collection", "count": len(items), "items": items}
}

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	m := New().Manifest()
	if m.Maturity != sdk.MaturityExperimental || New().Info().Maturity != sdk.MaturityExperimental {
		t.Fatal("maturity must be experimental")
	}
	if m.WebhookCredential() != credWebhookSecret {
		t.Fatalf("webhook credential = %q", m.WebhookCredential())
	}
	if m.DocsReviewedAt != "2026-12-19" {
		t.Fatalf("docs_reviewed_at = %q", m.DocsReviewedAt)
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
	if len(attemptRef) > caps.Payment.ProviderReferenceMaxLen || len(refundRef) > caps.Payment.ProviderReferenceMaxLen {
		t.Fatal("PayMesh references must fit")
	}
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); ok {
		t.Fatal("collect must be off by default")
	}
	caps, _ = New().Capabilities(context.Background(), newConn(nil, map[string]string{"upi_s2s": "true", "upi_collect": "true"}))
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); !ok {
		t.Fatal("collect should be declared when enabled")
	}
}

func TestCreatePaymentCheckoutHandoff(t *testing.T) {
	methods := []sdk.PaymentMethod{
		{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}},
		{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "qr"}},
		{Type: sdk.MethodCard},
		{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "HDFC"}},
		{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "mobikwik"}},
		{Type: sdk.MethodEMI},
		{Type: sdk.MethodPaylater},
	}
	for _, m := range methods {
		t.Run(string(m.Type)+"/"+m.Flow(), func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
			obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(m))
			if err != nil {
				t.Fatal(err)
			}
			if obs.State != sdk.AttemptRequiresAction || obs.ProviderOrderID != "order_X1" || obs.Source != sdk.SourceSyncResponse {
				t.Fatalf("obs = %+v", obs)
			}
			na := obs.NextAction
			if na == nil || na.Type != sdk.NextActionSDKHandoff || na.SDKHandoff.Provider != "razorpay" {
				t.Fatalf("next action = %+v", na)
			}
			p := na.SDKHandoff.ClientPayload
			if p["key"] != testKeyID || p["order_id"] != "order_X1" || p["currency"] != "INR" || p["amount"] != int64(250000) {
				t.Fatalf("payload = %v", p)
			}
			// callback_url is POSTed to and skips our handler; prefill is customer data.
			for _, k := range []string{"callback_url", "prefill", "method", "key_id"} {
				if _, ok := p[k]; ok {
					t.Fatalf("payload has %q", k)
				}
			}
			if r, _ := p["retry"].(map[string]any); r["enabled"] != false {
				t.Fatalf("retry = %v", p["retry"])
			}
			b, _ := json.Marshal(na)
			if strings.Contains(string(b), testKeySecret) {
				t.Fatal("next action leaks the key secret")
			}
			calls := ps.Calls()
			if len(calls) != 1 {
				t.Fatalf("calls = %d", len(calls))
			}
			var body map[string]any
			_ = json.Unmarshal(calls[0].Body, &body)
			if body["amount"] != float64(250000) || body["receipt"] != attemptRef || body["currency"] != "INR" || body["unique_receipt"] != true {
				t.Fatalf("order body = %v", body)
			}
			if pay, _ := body["payment"].(map[string]any); pay["capture"] != "automatic" ||
				fmt.Sprint(pay["capture_options"]) != "map[automatic_expiry_period:4320 manual_expiry_period:4320 refund_speed:normal]" {
				t.Fatalf("capture settings = %v", body["payment"])
			}
			if notes, _ := body["notes"].(map[string]any); notes[noteRef] != attemptRef || notes[noteCapture] != "automatic" {
				t.Fatalf("notes = %v", body["notes"])
			}
			user, pass, ok := (&http.Request{Header: calls[0].Header}).BasicAuth()
			if !ok || user != testKeyID || pass != testKeySecret {
				t.Fatal("basic auth not sent")
			}
		})
	}
}

func TestCreatePaymentManualCapture(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	req.CaptureMethod = sdk.CaptureManual
	if _, err := New().CreatePayment(context.Background(), newConn(ps, nil), req); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	if fmt.Sprint(body["payment"]) != "map[capture:manual capture_options:map[manual_expiry_period:4320 refund_speed:normal]]" {
		t.Fatalf("capture settings = %v", body["payment"])
	}
	if notes, _ := body["notes"].(map[string]any); notes[noteCapture] != nil {
		t.Fatalf("notes = %v", notes)
	}
}

func TestCreatePaymentS2SUPI(t *testing.T) {
	settings := map[string]string{"upi_s2s": "true", "upi_collect": "true"}
	t.Run("intent", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
		ps.Handle("POST", "/v1/payments/create/upi", testkit.JSON(200, map[string]any{
			"razorpay_payment_id": "pay_S2S1", "link": "upi://pay?pa=merchant@razorpay&am=2500.00&tr=x"}))
		obs, err := New().CreatePayment(context.Background(), newConn(ps, settings),
			createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}))
		if err != nil {
			t.Fatal(err)
		}
		if obs.NextAction.Type != sdk.NextActionUPIIntent || !strings.HasPrefix(obs.NextAction.UPIIntent.IntentURL, "upi://pay") ||
			obs.ProviderPaymentID != "pay_S2S1" || obs.ProviderOrderID != "order_X1" {
			t.Fatalf("obs = %+v", obs)
		}
		var body map[string]any
		_ = json.Unmarshal(ps.Calls()[1].Body, &body)
		upi, _ := body["upi"].(map[string]any)
		if body["order_id"] != "order_X1" || body["method"] != "upi" || upi["flow"] != "intent" || body["callback_url"] != nil ||
			body["ip"] != "203.0.113.9" || body["user_agent"] != "UA" || body["referer"] != "https://paymesh.test/" || body["description"] != "Order 42" {
			t.Fatalf("s2s body = %v", body)
		}
	})
	t.Run("collect", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
		ps.Handle("POST", "/v1/payments/create/upi", testkit.JSON(200, map[string]any{"razorpay_payment_id": "pay_S2S2"}))
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "payer@okbank"}})
		req.ExpiresAt = t0.Add(10 * time.Minute)
		obs, err := New().CreatePayment(context.Background(), newConn(ps, settings), req)
		if err != nil {
			t.Fatal(err)
		}
		if obs.NextAction.Type != sdk.NextActionUPICollectPending || obs.NextAction.UPICollectPending.VPAMasked != "pa****@okbank" {
			t.Fatalf("obs = %+v", obs.NextAction)
		}
		var body map[string]any
		_ = json.Unmarshal(ps.Calls()[1].Body, &body)
		upi, _ := body["upi"].(map[string]any)
		if upi["vpa"] != "payer@okbank" || upi["expiry_time"] != float64(10) {
			t.Fatalf("upi = %v", upi)
		}
	})
	t.Run("collect requires vpa", func(t *testing.T) {
		_, err := New().CreatePayment(context.Background(), newConn(nil, settings),
			createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect"}}))
		if ae := sdk.AsAdapterError(err); ae == nil || ae.ReachedProvider != sdk.ReachNo {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestCreatePaymentValidation(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	cases := map[string]func(*sdk.CreatePaymentRequest){
		"long reference":   func(r *sdk.CreatePaymentRequest) { r.ProviderReference = strings.Repeat("x", 41) },
		"non-ascii ref":    func(r *sdk.CreatePaymentRequest) { r.ProviderReference = "att_é" },
		"zero amount":      func(r *sdk.CreatePaymentRequest) { r.Amount.Amount = 0 },
		"unknown currency": func(r *sdk.CreatePaymentRequest) { r.Amount.Currency = "XXX" },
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
}

func TestCreatePaymentErrors(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		hdr       http.Header
		class     sdk.ErrorClass
		reach     sdk.Reach
		definite  bool
		code      string
		retryWait time.Duration
	}{
		{"validation", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"The amount must be an integer.","source":"business","step":"payment_initiation","reason":"input_validation_failed"}}`,
			nil, sdk.ErrBadRequest, sdk.ReachYes, true, "input_validation_failed", 0},
		{"duplicate receipt", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Duplicate request. This request has already been processed.","reason":"NA"}}`,
			nil, sdk.ErrBadRequest, sdk.ReachMaybe, false, codeDuplicate, 0},
		{"auth", 401, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Authentication failed"}}`,
			nil, sdk.ErrAuthentication, sdk.ReachYes, true, "BAD_REQUEST_ERROR", 0},
		{"rate limited", 429, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Too many requests"}}`,
			http.Header{"Retry-After": {"2"}}, sdk.ErrRateLimited, sdk.ReachYes, true, "BAD_REQUEST_ERROR", 2 * time.Second},
		{"server error", 500, `{"error":{"code":"SERVER_ERROR","description":"We are facing some trouble"}}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "SERVER_ERROR", 0},
		{"bad gateway html", 502, `<html>bad gateway</html>`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "", 0},
		{"lock conflict", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Request failed because another order operation is in progress"}}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, codeInFlight, 0},
		{"same process", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Another request in progress for the same process."}}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, codeInFlight, 0},
		{"receipt not unique", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Order receipt should be unique.","reason":"input_validation_failed","metadata":{"order_id":"order_X0"}}}`,
			nil, sdk.ErrBadRequest, sdk.ReachMaybe, false, codeDuplicate, 0},
		{"server error with 400", 400, `{"error":{"code":"SERVER_ERROR","description":"We are facing some trouble"}}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "SERVER_ERROR", 0},
		{"gateway error with 400", 400, `{"error":{"code":"GATEWAY_ERROR","description":"Payment failed","reason":"bank_technical_error"}}`,
			nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "bank_technical_error", 0},
		{"auth with 400", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Authentication failed"}}`,
			nil, sdk.ErrAuthentication, sdk.ReachYes, true, "BAD_REQUEST_ERROR", 0},
		{"unparseable 2xx", 200, `{"id": "order_`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/orders", func(testkit.Call) (int, http.Header, []byte) {
				h := http.Header{"Content-Type": {"application/json"}}
				for k, v := range c.hdr {
					h[k] = v
				}
				return c.status, h, []byte(c.body)
			})
			_, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
			ae := sdk.AsAdapterError(err)
			if ae == nil || ae.Class != c.class || ae.ReachedProvider != c.reach || ae.Definitive() != c.definite ||
				ae.ProviderCode != c.code || ae.RetryAfter != c.retryWait {
				t.Fatalf("got %+v", ae)
			}
			if strings.Contains(err.Error(), testKeySecret) || strings.Contains(err.Error(), testKeyID) {
				t.Fatal("credential in error string")
			}
		})
	}
}

func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
}

func TestMissingCredentials(t *testing.T) {
	conn := testkit.Conn(sdk.EnvTest, map[string]string{credKeyID: testKeyID}, nil, testkit.NewProviderServer(t).Client(), nil)
	_, err := New().CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	ae := sdk.AsAdapterError(err)
	if ae == nil || ae.Class != sdk.ErrAuthentication || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateCredentials(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders", testkit.JSON(200, list()))
	if err := New().ValidateCredentials(context.Background(), newConn(ps, nil)); err != nil {
		t.Fatal(err)
	}
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/v1/orders", testkit.Raw(401, "application/json", []byte(`{"error":{"code":"BAD_REQUEST_ERROR","description":"The api key provided is invalid"}}`)))
	err := New().ValidateCredentials(context.Background(), newConn(ps2, nil))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testKeySecret) {
		t.Fatal("secret in error")
	}
}

// TestStatusMapTotality asserts every documented status is mapped (CNF-STS).
func TestStatusMapTotality(t *testing.T) {
	for _, s := range []string{"created", "authorized", "captured", "refunded", "failed"} {
		if _, ok := paymentStatusMap.Lookup(s); !ok {
			t.Fatalf("payment status %q unmapped", s)
		}
	}
	for _, s := range []string{"created", "attempted", "paid"} {
		if _, ok := orderStatusMap.Lookup(s); !ok {
			t.Fatalf("order status %q unmapped", s)
		}
	}
	for _, s := range []string{"pending", "processed", "failed"} {
		if _, ok := refundStatusMap.Lookup(s); !ok {
			t.Fatalf("refund status %q unmapped", s)
		}
	}
	if len(paymentStatusMap) != 5 || len(orderStatusMap) != 3 || len(refundStatusMap) != 3 || len(settlementStatuses) != 3 {
		t.Fatal("status tables changed: update the documented lists and README")
	}
}

func TestErrorMapTotality(t *testing.T) {
	for _, r := range documentedErrorReasons {
		c, ok := errorMap[r]
		if !ok {
			t.Fatalf("documented reason %q unmapped", r)
		}
		if !c.Known() || c == sdk.FailUnknown {
			t.Fatalf("reason %q maps to invalid code %q", r, c)
		}
	}
	for k, c := range errorMap {
		if !c.Known() {
			t.Fatalf("%q maps to unknown normalized code %q", k, c)
		}
	}
	f := mapFailure(payment{Method: "card", ErrorReason: "some_new_reason", ErrorDescription: "x"})
	if f.Code != sdk.FailUnknown || f.ProviderCode != "some_new_reason" {
		t.Fatalf("unmapped → %+v", f)
	}
}

func TestGetPaymentStatusMapping(t *testing.T) {
	for status, want := range paymentStatusMap {
		t.Run(status, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "attempted")))
			ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(paymentJSON("pay_1", status, map[string]any{
				"error_code": "BAD_REQUEST_ERROR", "error_reason": "payment_cancelled", "error_description": "Payment was cancelled"}))))
			obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef, ProviderOrderID: "order_X1"})
			if err != nil {
				t.Fatal(err)
			}
			if obs.State != want || obs.ProviderPaymentID != "pay_1" || obs.ProviderOrderID != "order_X1" || obs.Source != sdk.SourceStatusInquiry {
				t.Fatalf("obs = %+v", obs)
			}
			if want == sdk.AttemptFailed && (obs.Failure == nil || obs.Failure.Code != sdk.FailUPICustomerDeclined) {
				t.Fatalf("failure = %+v", obs.Failure)
			}
			if want == sdk.AttemptSucceeded {
				if obs.AmountCaptured != 250000 || obs.ProviderFee.Amount != 5000 || obs.ProviderTax.Amount != 900 || obs.RRN != "433812345678" {
					t.Fatalf("succeeded obs = %+v", obs)
				}
				if obs.MethodDetails.PayerVPAMasked != "so****@okbank" {
					t.Fatalf("vpa = %q", obs.MethodDetails.PayerVPAMasked)
				}
			}
		})
	}
	t.Run("undocumented status", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "attempted")))
		ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(paymentJSON("pay_1", "weird", nil))))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
		if err != nil || obs.State != sdk.AttemptUnknown {
			t.Fatalf("obs = %+v err=%v", obs, err)
		}
	})
}

func TestGetPaymentOrderOnly(t *testing.T) {
	for status, want := range orderStatusMap {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", status)))
		ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list()))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
		if err != nil || obs.State != want {
			t.Fatalf("%s: obs = %+v err = %v", status, obs, err)
		}
	}
}

func TestGetPaymentPrecedenceAndDuplicates(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "paid")))
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(
		paymentJSON("pay_failed", "failed", map[string]any{"created_at": 1764842400, "error_reason": "incorrect_pin"}),
		paymentJSON("pay_ok", "captured", map[string]any{"created_at": 1764842450}),
		paymentJSON("pay_dup", "captured", map[string]any{"created_at": 1764842460}),
	)))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.AttemptSucceeded || obs.ProviderPaymentID != "pay_ok" || len(obs.DuplicateProviderPayments) != 1 || obs.DuplicateProviderPayments[0] != "pay_dup" {
		t.Fatalf("obs = %+v", obs)
	}
	// Razorpay lists the newest first: the first payment stays the order's. A refunded extra payment is settled.
	ps = testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "paid")))
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(
		paymentJSON("pay_back", "refunded", map[string]any{"created_at": 1764842470}),
		paymentJSON("pay_dup", "captured", map[string]any{"created_at": 1764842460}),
		paymentJSON("pay_ok", "captured", map[string]any{"created_at": 1764842450}),
	)))
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
	if err != nil || obs.ProviderPaymentID != "pay_ok" || len(obs.DuplicateProviderPayments) != 1 || obs.DuplicateProviderPayments[0] != "pay_dup" {
		t.Fatalf("newest first: %+v %v", obs, err)
	}
	// Latest failed payment wins when nothing succeeded or authorized.
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "attempted")))
	ps2.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(
		paymentJSON("pay_a", "failed", map[string]any{"created_at": 1764842400, "method": "card", "error_reason": "insufficient_funds"}),
		paymentJSON("pay_b", "created", map[string]any{"created_at": 1764842470}),
	)))
	obs, err = New().GetPayment(context.Background(), newConn(ps2, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
	if err != nil || obs.State != sdk.AttemptRequiresAction || obs.ProviderPaymentID != "pay_b" {
		t.Fatalf("obs = %+v err=%v", obs, err)
	}
}

func TestGetPaymentFailureMapping(t *testing.T) {
	cases := []struct {
		method, reason string
		want           sdk.FailureCode
	}{
		{"card", "insufficient_funds", sdk.FailInsufficientFunds},
		{"card", "incorrect_cvv", sdk.FailIncorrectCVC},
		{"card", "payment_cancelled", sdk.FailCancelled},
		{"upi", "payment_cancelled", sdk.FailUPICustomerDeclined},
		{"upi", "payment_timed_out", sdk.FailUPITimeoutCustomer},
		{"upi", "invalid_vpa", sdk.FailUPIVPAInvalid},
		{"upi", "bank_technical_error", sdk.FailUPIBankUnavailable},
		{"netbanking", "bank_not_available", sdk.FailNetbankingBankUnavailable},
		{"card", "payment_risk_check_failed", sdk.FailRiskRejectedByProvider},
		{"card", "brand_new_reason", sdk.FailUnknown},
	}
	for _, c := range cases {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/payments/pay_1", testkit.JSON(200, paymentJSON("pay_1", "failed", map[string]any{
			"order_id": nil, "method": c.method, "error_code": "BAD_REQUEST_ERROR", "error_reason": c.reason,
			"error_description": "Payment failed"})))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderPaymentID: "pay_1"})
		if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != c.want || obs.Failure.ProviderCode != c.reason {
			t.Fatalf("%s/%s: obs=%+v err=%v", c.method, c.reason, obs.Failure, err)
		}
	}
}

func TestGetPaymentByReceipt(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders", func(c testkit.Call) (int, http.Header, []byte) {
		if c.Query.Get("receipt") != attemptRef {
			return 400, nil, []byte(`{}`)
		}
		b, _ := json.Marshal(list(orderJSON("order_X1", "attempted")))
		return 200, http.Header{"Content-Type": {"application/json"}}, b
	})
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(paymentJSON("pay_1", "captured", nil))))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.ProviderOrderID != "order_X1" {
		t.Fatalf("obs = %+v err=%v", obs, err)
	}

	empty := testkit.NewProviderServer(t)
	empty.Handle("GET", "/v1/orders", testkit.JSON(200, list()))
	obs, err = New().GetPayment(context.Background(), newConn(empty, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || !obs.NotFound || obs.State != sdk.AttemptUnknown {
		t.Fatalf("not found obs = %+v err=%v", obs, err)
	}
}

func TestGetPaymentUnknownOrderID(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders/order_nope", testkit.Raw(400, "application/json",
		[]byte(`{"error":{"code":"BAD_REQUEST_ERROR","description":"The id provided does not exist","reason":"input_validation_failed"}}`)))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_nope"})
	if err != nil || !obs.NotFound {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestCapture(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments/pay_1/capture", testkit.JSON(200, paymentJSON("pay_1", "captured", nil)))
	obs, err := New().Capture(context.Background(), newConn(ps, nil), sdk.CaptureRequest{
		Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1", Amount: sdk.Money{Amount: 250000, Currency: "INR"}},
		Amount:  sdk.Money{Amount: 250000, Currency: "INR"}, Final: true})
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != 250000 {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	if body["amount"] != float64(250000) || body["currency"] != "INR" {
		t.Fatalf("body = %v", body)
	}
	_, err = New().Capture(context.Background(), newConn(ps, nil), sdk.CaptureRequest{
		Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1", Amount: sdk.Money{Amount: 250000, Currency: "INR"}},
		Amount:  sdk.Money{Amount: 1000, Currency: "INR"}})
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrUnsupported {
		t.Fatalf("partial capture err = %v", err)
	}
}

func refundJSON(id, status string) map[string]any {
	return map[string]any{"id": id, "entity": "refund", "amount": 100000, "currency": "INR", "payment_id": "pay_1",
		"receipt": refundRef, "status": status, "speed_requested": "optimum", "speed_processed": "instant",
		"acquirer_data": map[string]any{"arn": "74836381234"}, "notes": []any{}, "created_at": 1764842600}
}

func TestCreateRefund(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments/pay_1/refund", testkit.JSON(200, refundJSON("rfnd_1", "pending")))
	obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{
		RefundID: "rfd_x", ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"},
		Amount: sdk.Money{Amount: 100000, Currency: "INR"}, Speed: "instant"})
	if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "rfnd_1" || obs.Amount.Amount != 100000 || obs.ARN != "74836381234" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	c := ps.Calls()[0]
	var body map[string]any
	_ = json.Unmarshal(c.Body, &body)
	if body["amount"] != float64(100000) || body["receipt"] != refundRef || body["speed"] != "optimum" {
		t.Fatalf("body = %v", body)
	}
	if c.Header.Get("X-Refund-Idempotency") != refundRef {
		t.Fatal("idempotency header missing")
	}
	// Over-refund is a definitive provider rejection.
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("POST", "/v1/payments/pay_1/refund", testkit.Raw(400, "application/json",
		[]byte(`{"error":{"code":"BAD_REQUEST_ERROR","description":"The refund amount provided is greater than amount captured."}}`)))
	_, err = New().CreateRefund(context.Background(), newConn(ps2, nil), sdk.CreateRefundRequest{
		ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"}, Amount: sdk.Money{Amount: 900000, Currency: "INR"}})
	if ae := sdk.AsAdapterError(err); ae == nil || !ae.Definitive() || ae.Class != sdk.ErrBadRequest {
		t.Fatalf("err = %v", err)
	}
	// Duplicate receipt is not definitive.
	ps3 := testkit.NewProviderServer(t)
	ps3.Handle("POST", "/v1/payments/pay_1/refund", testkit.Raw(400, "application/json",
		[]byte(`{"error":{"code":"BAD_REQUEST_ERROR","description":"Duplicate receipt found for this refund request."}}`)))
	_, err = New().CreateRefund(context.Background(), newConn(ps3, nil), sdk.CreateRefundRequest{
		ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"}, Amount: sdk.Money{Amount: 1000, Currency: "INR"}})
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Definitive() || ae.ProviderCode != codeDuplicate {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateRefundResolvesPaymentID(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "paid")))
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(paymentJSON("pay_1", "captured", nil))))
	ps.Handle("POST", "/v1/payments/pay_1/refund", testkit.JSON(200, refundJSON("rfnd_1", "processed")))
	obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{
		ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderOrderID: "order_X1"}, Amount: sdk.Money{Amount: 100000, Currency: "INR"}})
	if err != nil || obs.State != sdk.RefundSucceeded {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestGetRefund(t *testing.T) {
	for status, want := range refundStatusMap {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/refunds/rfnd_1", testkit.JSON(200, refundJSON("rfnd_1", status)))
		obs, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderRefundID: "rfnd_1"})
		if err != nil || obs.State != want || obs.Source != sdk.SourceStatusInquiry {
			t.Fatalf("%s: obs=%+v err=%v", status, obs, err)
		}
		if want == sdk.RefundFailed && obs.Failure == nil {
			t.Fatal("failed refund without failure")
		}
	}
	// Lost create response: find by receipt among the payment's refunds.
	ps := testkit.NewProviderServer(t)
	other := refundJSON("rfnd_0", "processed")
	other["receipt"] = "rfd_other"
	ps.Handle("GET", "/v1/payments/pay_1/refunds", testkit.JSON(200, list(other, refundJSON("rfnd_1", "processed"))))
	obs, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"}})
	if err != nil || obs.ProviderRefundID != "rfnd_1" || obs.State != sdk.RefundSucceeded {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/v1/payments/pay_1/refunds", testkit.JSON(200, list(other)))
	obs, err = New().GetRefund(context.Background(), newConn(ps2, nil), sdk.RefundRef{ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"}})
	if err != nil || !obs.NotFound {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func sign(body []byte, secret string) string {
	return hex.EncodeToString(sdk.HMACSHA256([]byte(secret), body))
}

func webhookInput(body []byte) sdk.WebhookInput {
	return sdk.WebhookInput{RawBody: body, ReceivedAt: t0, Headers: http.Header{
		"X-Razorpay-Signature": {sign(body, testWebhookSecret)},
		"X-Razorpay-Event-Id":  {"evt_01"},
		"Content-Type":         {"application/json"},
	}}
}

func eventBody(event string, payload map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"entity": "event", "account_id": "acc_1", "event": event,
		"contains": []string{"payment"}, "payload": payload, "created_at": 1764842700})
	return b
}

func wrongSecretConn() sdk.Connection {
	c := creds()
	c[credWebhookSecret] = "another_secret"
	return testkit.Conn(sdk.EnvTest, c, nil, nil, nil)
}

// The dedupe key comes from the signed body only: the X-Razorpay-Event-Id header is not
// signed, so a captured webhook replayed with new ids must keep one key; a body without
// created_at falls back to the receive time.
func TestWebhookDedupeKeyIgnoresUnsignedEventID(t *testing.T) {
	a := New()
	body := eventBody("payment.captured", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_1", "captured", nil)}})
	keys := map[string]bool{}
	for _, id := range []string{"evt_01", "evt_forged_1", "evt_forged_2", ""} {
		in := webhookInput(body)
		in.Headers.Set("X-Razorpay-Event-Id", id)
		v, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), in)
		if err != nil {
			t.Fatal(err)
		}
		keys[v.DedupeKey] = true
	}
	if len(keys) != 1 {
		t.Fatalf("one signed body gave %d dedupe keys", len(keys))
	}
	other := eventBody("payment.failed", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_1", "failed", nil)}})
	v, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), webhookInput(other))
	if err != nil || keys[v.DedupeKey] {
		t.Fatalf("another event shares the key: %v", err)
	}
	noTime := []byte(`{"entity":"event","event":"payment.captured","payload":{}}`)
	v, err = a.VerifyWebhook(context.Background(), newConn(nil, nil), webhookInput(noTime))
	if err != nil || !v.Timestamp.Equal(t0) {
		t.Fatalf("timestamp without created_at: %v %v", v.Timestamp, err)
	}
}

func TestWebhookTamper(t *testing.T) {
	body := eventBody("payment.captured", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_1", "captured", nil)}})
	testkit.CheckWebhookTamper(t, New(), newConn(nil, nil), webhookInput(body), wrongSecretConn())
}

func TestWebhookVerifyEdgeCases(t *testing.T) {
	a := New()
	body := eventBody("payment.captured", nil)
	in := webhookInput(body)
	v, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), in)
	if err != nil || v.DedupeKey != sdk.DedupeHash(Code, string(body)) || v.ProviderEventID != "evt_01" ||
		!v.Timestamp.Equal(time.Unix(1764842700, 0)) {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	in.Headers.Del("X-Razorpay-Event-Id")
	v2, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), in)
	if err != nil || v2.DedupeKey != v.DedupeKey || v2.ProviderEventID != "" {
		t.Fatalf("without event id: v=%+v err=%v", v2, err)
	}
	in.Headers.Del("X-Razorpay-Signature")
	if _, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("missing signature err = %v", err)
	}
	in.Headers.Set("X-Razorpay-Signature", base64.StdEncoding.EncodeToString(sdk.HMACSHA256([]byte(testWebhookSecret), body)))
	if _, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), in); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("base64 signature must not verify: %v", err)
	}
	noSecret := testkit.Conn(sdk.EnvTest, map[string]string{credKeyID: testKeyID}, nil, nil, nil)
	if _, err := a.VerifyWebhook(context.Background(), noSecret, webhookInput(body)); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing secret err = %v", err)
	}
}

func parse(t *testing.T, body []byte) []sdk.Observation {
	t.Helper()
	a := New()
	v, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), webhookInput(body))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), newConn(nil, nil), v)
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 1 {
		t.Fatalf("observations = %d", len(obs))
	}
	return obs
}

func TestParseWebhookEvents(t *testing.T) {
	payEvents := map[string]sdk.AttemptState{
		"payment.authorized": sdk.AttemptAuthorized,
		"payment.captured":   sdk.AttemptSucceeded,
		"payment.failed":     sdk.AttemptFailed,
	}
	status := map[string]string{"payment.authorized": "authorized", "payment.captured": "captured", "payment.failed": "failed"}
	for ev, want := range payEvents {
		p := paymentJSON("pay_1", status[ev], map[string]any{"error_reason": "payment_timed_out"})
		o := parse(t, eventBody(ev, map[string]any{"payment": map[string]any{"entity": p}}))[0]
		if o.Kind != sdk.ObsPayment || o.Ignored || o.Payment.State != want || o.Payment.Source != sdk.SourceWebhook ||
			o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.ProviderPaymentID != "pay_1" || o.PaymentRef.ProviderOrderID != "order_X1" {
			t.Fatalf("%s: %+v / %+v", ev, o.Payment, o.PaymentRef)
		}
		if !o.Payment.ObservedAt.Equal(time.Unix(1764842700, 0)) {
			t.Fatalf("observed at = %v", o.Payment.ObservedAt)
		}
		if ev == "payment.failed" && o.Payment.Failure.Code != sdk.FailUPITimeoutCustomer {
			t.Fatalf("failure = %+v", o.Payment.Failure)
		}
	}
	paid := orderJSON("order_X1", "paid")
	o := parse(t, eventBody("order.paid", map[string]any{
		"order": map[string]any{"entity": paid}, "payment": map[string]any{"entity": paymentJSON("pay_1", "captured", map[string]any{"notes": []any{}})}}))[0]
	if o.Payment.State != sdk.AttemptSucceeded || o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.ProviderPaymentID != "pay_1" {
		t.Fatalf("order.paid: %+v %+v", o.Payment, o.PaymentRef)
	}
	refundStates := map[string]sdk.RefundState{"refund.created": sdk.RefundProcessing, "refund.processed": sdk.RefundSucceeded, "refund.failed": sdk.RefundFailed}
	rstatus := map[string]string{"refund.created": "pending", "refund.processed": "processed", "refund.failed": "failed"}
	for ev, want := range refundStates {
		o := parse(t, eventBody(ev, map[string]any{"refund": map[string]any{"entity": refundJSON("rfnd_1", rstatus[ev])},
			"payment": map[string]any{"entity": paymentJSON("pay_1", "refunded", nil)}}))[0]
		if o.Kind != sdk.ObsRefund || o.Refund.State != want || o.RefundRef.ProviderReference != refundRef ||
			o.RefundRef.ProviderRefundID != "rfnd_1" || o.RefundRef.Payment.ProviderPaymentID != "pay_1" || o.RefundRef.Payment.ProviderReference != attemptRef {
			t.Fatalf("%s: %+v %+v", ev, o.Refund, o.RefundRef)
		}
	}
	for _, ev := range []string{"payment.dispute.created", "payment.dispute.new_kind", "subscription.charged", ""} {
		o := parse(t, eventBody(ev, map[string]any{}))[0]
		if !o.Ignored {
			t.Fatalf("%q not ignored", ev)
		}
	}
}

// A payment made in checkout.js without an order takes its notes from the customer's browser:
// its paymesh_ref is not used to find an attempt, a mandate registration or a refunded payment.
func TestParseWebhookOrderlessPaymentNotesIgnored(t *testing.T) {
	orderless := map[string]any{"order_id": nil, "notes": map[string]any{noteRef: attemptRef}}
	o := parse(t, eventBody("payment.captured", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_evil", "captured", orderless)}}))[0]
	if o.Kind != sdk.ObsPayment || o.PaymentRef.ProviderReference != "" || o.PaymentRef.ProviderPaymentID != "pay_evil" || o.PaymentRef.ProviderOrderID != "" {
		t.Fatalf("orderless payment: %+v", o.PaymentRef)
	}
	if o.PaymentRef.Amount.Currency != "INR" || o.PaymentRef.Amount.Amount != 250000 {
		t.Fatalf("orderless payment money: %+v", o.PaymentRef.Amount)
	}
	o = parse(t, eventBody("refund.processed", map[string]any{"refund": map[string]any{"entity": refundJSON("rfnd_1", "processed")},
		"payment": map[string]any{"entity": paymentJSON("pay_evil", "refunded", orderless)}}))[0]
	if o.RefundRef.Payment.ProviderReference != "" {
		t.Fatalf("orderless refund: %+v", o.RefundRef.Payment)
	}
	reg := map[string]any{"order_id": nil, "notes": map[string]any{noteRef: "mdt_ref_1"}, "token_id": "token_evil"}
	o = parse(t, eventBody("payment.captured", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_evil", "captured", reg)}}))[0]
	if o.Kind == sdk.ObsMandate {
		t.Fatalf("an orderless payment registered a mandate: %+v", o.MandateRef)
	}
	// The same payment on an order is ours.
	o = parse(t, eventBody("payment.captured", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_1", "captured", nil)}}))[0]
	if o.PaymentRef.ProviderReference != attemptRef {
		t.Fatalf("payment on an order: %+v", o.PaymentRef)
	}
}

func TestParseWebhookMalformed(t *testing.T) {
	a := New()
	for _, body := range [][]byte{[]byte(`not json`), eventBody("payment.captured", map[string]any{}), eventBody("refund.processed", map[string]any{"refund": "x"})} {
		_, err := a.ParseWebhook(context.Background(), newConn(nil, nil), sdk.VerifiedWebhook{RawBody: body})
		if err == nil {
			t.Fatalf("expected error for %s", body)
		}
	}
}

func TestMoney(t *testing.T) {
	testkit.CheckMoney(t, func(m sdk.Money) (string, error) { return sdk.FormatDecimal(m.Amount, m.Currency) })
	// Razorpay amounts are integer minor units; the adapter must send them unchanged.
	for _, m := range []sdk.Money{{Amount: 1, Currency: "INR"}, {Amount: 999999999, Currency: "INR"}} {
		ps := testkit.NewProviderServer(t)
		o := orderJSON("order_X1", "created")
		o["amount"] = m.Amount
		ps.Handle("POST", "/v1/orders", testkit.JSON(200, o))
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		req.Amount = m
		if _, err := New().CreatePayment(context.Background(), newConn(ps, nil), req); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(ps.Calls()[0].Body), fmt.Sprintf(`"amount":%d,`, m.Amount)) {
			t.Fatalf("body = %s", ps.Calls()[0].Body)
		}
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	a := New(WithLogger(lc.Logger()))
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
	ps.Handle("POST", "/v1/payments/create/upi", testkit.JSON(200, map[string]any{"razorpay_payment_id": "pay_1"}))
	// A card payment fixture carrying a PAN-like value in an unexpected field must be redacted.
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(paymentJSON("pay_1", "failed", map[string]any{
		"method": "card", "error_description": "card 4111 1111 1111 1111 declined", "card": map[string]any{"last4": "1111", "number": "4111111111111111"}}))))
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "attempted")))
	ps.Handle("POST", "/v1/payments/pay_1/refund", testkit.Raw(400, "application/json",
		[]byte(`{"error":{"code":"BAD_REQUEST_ERROR","description":"card 4111111111111111 bad"}}`)))
	conn := newConn(ps, map[string]string{"upi_s2s": "true", "upi_collect": "true"})
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "secretvpa@okbank"}})
	if _, err := a.CreatePayment(context.Background(), conn, req); err != nil {
		t.Fatal(err)
	}
	obs, err := a.GetPayment(context.Background(), conn, sdk.PaymentRef{ProviderOrderID: "order_X1"})
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := a.CreateRefund(context.Background(), conn, sdk.CreateRefundRequest{ProviderReference: refundRef,
		Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"}, Amount: sdk.Money{Amount: 100, Currency: "INR"}})
	if rerr == nil {
		t.Fatal("expected refund error")
	}
	out := lc.String()
	if !strings.Contains(out, "razorpay response") {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testKeySecret, testWebhookSecret, "secretvpa@okbank", "c@example.com")
	testkit.AssertNoSecrets(t, rerr.Error(), testKeySecret)
	testkit.AssertNoSecrets(t, obs.Failure.Message)
}

func TestListTransactions(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	o := orderJSON("order_X1", "paid")
	o["payments"] = list(paymentJSON("pay_1", "captured", nil))
	ps.Handle("GET", "/v1/orders", func(c testkit.Call) (int, http.Header, []byte) {
		if c.Query.Get("expand[]") != "payments" || c.Query.Get("from") == "" {
			return 400, nil, []byte(`{}`)
		}
		b, _ := json.Marshal(list(o))
		return 200, nil, b
	})
	ps.Handle("GET", "/v1/refunds", testkit.JSON(200, list(refundJSON("rfnd_1", "processed"))))
	a := New()
	q := sdk.TxnQuery{From: t0.Add(-24 * time.Hour), To: t0}
	page, err := a.ListTransactions(context.Background(), newConn(ps, nil), q)
	if err != nil || len(page.Items) != 1 || page.NextCursor != "r:0" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	it := page.Items[0]
	if it.Kind != sdk.TxnPayment || it.ProviderReference != attemptRef || it.Fee != 5000 || it.Tax != 900 || it.Net != 244100 || it.State != string(sdk.AttemptSucceeded) {
		t.Fatalf("item = %+v", it)
	}
	q.Cursor = page.NextCursor
	page, err = a.ListTransactions(context.Background(), newConn(ps, nil), q)
	if err != nil || len(page.Items) != 1 || page.NextCursor != "" || page.Items[0].Kind != sdk.TxnRefund || page.Items[0].ProviderReference != refundRef {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	if _, err := a.ListTransactions(context.Background(), newConn(ps, nil), sdk.TxnQuery{Cursor: "zz"}); err == nil {
		t.Fatal("bad cursor accepted")
	}
}

func TestSettlements(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	setl := map[string]any{"id": "setl_1", "entity": "settlement", "amount": 97100, "currency": "INR", "status": "processed",
		"fees": 2900, "tax": 0, "utr": "UTR123", "created_at": 1764842400}
	ps.Handle("GET", "/v1/settlements", testkit.JSON(200, list(setl)))
	ps.Handle("GET", "/v1/settlements/setl_1", testkit.JSON(200, setl))
	ps.Handle("GET", "/v1/settlements/recon/combined", func(c testkit.Call) (int, http.Header, []byte) {
		if c.Query.Get("year") != "2025" || c.Query.Get("month") != "12" || c.Query.Get("day") != "4" {
			return 400, nil, []byte(`{"error":{"code":"BAD_REQUEST_ERROR","description":"bad date"}}`)
		}
		b, _ := json.Marshal(list(
			map[string]any{"entity_id": "pay_1", "type": "payment", "debit": 0, "credit": 97100, "amount": 100000, "currency": "INR",
				"fee": 2900, "tax": 0, "settled": true, "settlement_id": "setl_1", "settlement_utr": "UTR123",
				"order_receipt": attemptRef, "created_at": 1764842400, "settled_at": 1764900000},
			map[string]any{"entity_id": "pay_2", "type": "payment", "settlement_id": "setl_other", "amount": 5, "currency": "INR"},
			map[string]any{"entity_id": "rfnd_1", "type": "refund", "debit": 1000, "credit": 0, "amount": 1000, "currency": "INR",
				"payment_id": "pay_1", "settlement_id": "setl_1"},
		))
		return 200, nil, b
	})
	a := New()
	page, err := a.ListSettlements(context.Background(), newConn(ps, nil), sdk.SettlementQuery{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Net != 97100 || page.Items[0].Amount.Amount != 100000 || page.Items[0].UTR != "UTR123" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	items, err := a.ListSettlementItems(context.Background(), newConn(ps, nil), "setl_1", "")
	if err != nil || len(items.Items) != 2 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if p := items.Items[0]; p.Kind != sdk.TxnPayment || p.ProviderReference != attemptRef || p.Net != 97100 || p.SettlementID != "setl_1" {
		t.Fatalf("payment item = %+v", p)
	}
	if r := items.Items[1]; r.Kind != sdk.TxnRefund || r.ProviderPaymentID != "pay_1" || r.Net != -1000 {
		t.Fatalf("refund item = %+v", r)
	}
}

// A merchant got no money from a payment Razorpay refunded before it was captured.
func TestNeverCapturedRefundIsNotSuccess(t *testing.T) {
	inquire := func(orderStatus string, payments ...any) sdk.PaymentObservation {
		t.Helper()
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", orderStatus)))
		ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(payments...)))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
		if err != nil {
			t.Fatal(err)
		}
		return obs
	}
	auto := paymentJSON("pay_auto", "refunded", map[string]any{"captured": false, "created_at": 1764842900})
	if obs := inquire("attempted", auto); obs.State != sdk.AttemptCancelled || obs.AmountCaptured != 0 {
		t.Fatalf("obs = %+v", obs)
	}
	// The second payment of a paid order is refunded at once: no duplicate capture.
	if obs := inquire("paid", paymentJSON("pay_1", "captured", nil), auto); obs.State != sdk.AttemptSucceeded ||
		obs.ProviderPaymentID != "pay_1" || len(obs.DuplicateProviderPayments) != 0 {
		t.Fatalf("obs = %+v", obs)
	}
	// A paid order never reads as failed or cancelled while its captured payment is not listed.
	if obs := inquire("paid", auto); obs.State != sdk.AttemptProcessing || obs.ProviderPaymentID != "" {
		t.Fatalf("obs = %+v", obs)
	}
	if rec := paymentTxn(order{}, payment{Status: "refunded", Captured: new(bool), Amount: 5}); rec.State != string(sdk.AttemptCancelled) || rec.Net != 0 {
		t.Fatalf("record = %+v", rec)
	}
}

func TestParseWebhookAutoRefund(t *testing.T) {
	event := func(name string, refundedAfter int64) sdk.Observation {
		r := refundJSON("rfnd_auto", "processed")
		r["receipt"], r["created_at"] = nil, 1764842500+refundedAfter
		return parse(t, eventBody(name, map[string]any{"refund": map[string]any{"entity": r},
			"payment": map[string]any{"entity": paymentJSON("pay_1", "refunded", map[string]any{"captured": false})}}))[0]
	}
	o := event("refund.processed", 3*86400)
	if o.Kind != sdk.ObsPayment || o.Payment.State != sdk.AttemptCancelled || o.Payment.AmountCaptured != 0 ||
		o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.ProviderPaymentID != "pay_1" {
		t.Fatalf("expired authorization: %+v", o)
	}
	if o := event("refund.processed", 5); !o.Ignored {
		t.Fatalf("second payment of a paid order: %+v", o)
	}
	if o := event("refund.failed", 3*86400); !o.Ignored {
		t.Fatalf("failed auto-refund: %+v", o)
	}
}

// With automatic capture "authorized" is a step Razorpay finishes by itself; with manual
// capture it is the merchant's to capture, for three days.
func TestAuthorizedDependsOnCaptureMethod(t *testing.T) {
	autoNotes := map[string]any{noteRef: attemptRef, noteCapture: "automatic"}
	o := parse(t, eventBody("payment.authorized", map[string]any{"payment": map[string]any{
		"entity": paymentJSON("pay_1", "authorized", map[string]any{"notes": autoNotes})}}))[0]
	if o.Payment.State != sdk.AttemptProcessing || !o.Payment.CaptureBefore.IsZero() {
		t.Fatalf("automatic: %+v", o.Payment)
	}
	o = parse(t, eventBody("payment.authorized", map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_1", "authorized", nil)}}))[0]
	if o.Payment.State != sdk.AttemptAuthorized || !o.Payment.CaptureBefore.Equal(time.Unix(1764842500, 0).Add(72*time.Hour)) {
		t.Fatalf("manual: %+v", o.Payment)
	}
	// The order's notes count too, and a later failed payment does not hide the authorized one.
	ord := orderJSON("order_X1", "attempted")
	ord["notes"] = autoNotes
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, ord))
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(
		paymentJSON("pay_1", "authorized", nil), paymentJSON("pay_2", "failed", map[string]any{"created_at": 1764842999}))))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
	if err != nil || obs.State != sdk.AttemptProcessing || obs.ProviderPaymentID != "pay_1" {
		t.Fatalf("obs = %+v err = %v", obs, err)
	}
}

func TestParseWebhookDisputes(t *testing.T) {
	for _, c := range []struct {
		status, phase string
		want          sdk.DisputeStatus
	}{
		{"open", "chargeback", sdk.DisputeNeedsResponse}, {"open", "pre_arbitration", sdk.DisputeNeedsResponse},
		{"open", "fraud", sdk.DisputeWarningNeedsResponse}, {"open", "retrieval", sdk.DisputeWarningNeedsResponse},
		{"under_review", "chargeback", sdk.DisputeUnderReview}, {"won", "chargeback", sdk.DisputeWon},
		{"lost", "chargeback", sdk.DisputeLost}, {"closed", "fraud", sdk.DisputeWarningClosed},
	} {
		o := parse(t, eventBody("payment.dispute.created", map[string]any{
			"payment": map[string]any{"entity": paymentJSON("pay_1", "captured", nil)},
			"dispute": map[string]any{"entity": map[string]any{"id": "disp_1", "payment_id": "pay_1", "amount": 39000, "currency": "INR",
				"reason_code": "processed_invalid_expired_card", "respond_by": 1590431400, "status": c.status, "phase": c.phase}}}))[0]
		if o.Kind != sdk.ObsDispute || o.Dispute.Status != c.want || o.Dispute.Amount.Amount != 39000 ||
			o.Dispute.Payment.ProviderReference != attemptRef || !o.Dispute.EvidenceDueBy.Equal(time.Unix(1590431400, 0)) {
			t.Fatalf("%s/%s: %+v", c.status, c.phase, o.Dispute)
		}
	}
}

// A refund answer that does not prove "not refunded" must not be definitive.
func TestCreateRefundAmbiguousAnswers(t *testing.T) {
	for _, c := range []struct {
		status int
		desc   string
	}{
		{409, "Another request with the same idempotency key is still in progress"},
		{409, "Different request with the same idempotency key has already been processed"},
		{400, "Refund has already been processed"},
		{400, "Request failed because another refund operation is in progress"},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/payments/pay_1/refund", testkit.JSON(c.status, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR", "description": c.desc}}))
		_, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{
			ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"}, Amount: sdk.Money{Amount: 1000, Currency: "INR"}})
		if ae := sdk.AsAdapterError(err); ae == nil || ae.Definitive() || ae.ReachedProvider != sdk.ReachMaybe {
			t.Fatalf("%d %s: %+v", c.status, c.desc, ae)
		}
	}
}

// The order create is idempotent (unique_receipt): strong, and a resend sends the same bytes.
func TestCreatePaymentIdempotent(t *testing.T) {
	caps, _ := New().Capabilities(context.Background(), newConn(nil, nil))
	s2s, _ := New().Capabilities(context.Background(), newConn(nil, map[string]string{"upi_s2s": "true"}))
	if caps.Idempotency.CreatePayment != sdk.IdempotencyStrong || s2s.Idempotency.CreatePayment != sdk.IdempotencyWeak {
		t.Fatalf("idempotency = %s, s2s %s", caps.Idempotency.CreatePayment, s2s.Idempotency.CreatePayment)
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	req.Metadata, req.ExpiresAt = map[string]string{"b": "2", "a": "1", "c": "3"}, t0.Add(time.Hour)
	clock := testkit.NewFakeClock(t0)
	conn := testkit.Conn(sdk.EnvTest, creds(), nil, ps.Client(), clock)
	for range 2 {
		if _, err := New().CreatePayment(context.Background(), conn, req); err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Minute)
	}
	if c := ps.Calls(); string(c[0].Body) != string(c[1].Body) {
		t.Fatalf("resend differs:\n%s\n%s", c[0].Body, c[1].Body)
	}
	// The same receipt with another amount is never handed to the customer.
	req.Amount.Amount = 1
	if _, err := New().CreatePayment(context.Background(), conn, req); err == nil || sdk.AsAdapterError(err).Definitive() {
		t.Fatalf("err = %v", err)
	}
}

// When the create response was lost, the status inquiry hands the still payable order over.
func TestGetPaymentRebuildsLostHandoff(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders", testkit.JSON(200, list(orderJSON("order_X1", "created"))))
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "created")))
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list()))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || obs.State != sdk.AttemptRequiresAction || obs.NextAction == nil {
		t.Fatalf("obs = %+v err = %v", obs, err)
	}
	p := obs.NextAction.SDKHandoff.ClientPayload
	if p["key"] != testKeyID || p["order_id"] != "order_X1" || fmt.Sprint(p["notes"]) != "map["+noteRef+":"+attemptRef+"]" {
		t.Fatalf("payload = %v", p)
	}
	// Once the order id is known the customer has the next action: polls leave it alone.
	obs, err = New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef, ProviderOrderID: "order_X1"})
	if err != nil || obs.NextAction != nil {
		t.Fatalf("obs = %+v err = %v", obs, err)
	}
	// Two orders with one receipt (possible before unique_receipt): the paid one counts.
	two := testkit.NewProviderServer(t)
	two.Handle("GET", "/v1/orders", testkit.JSON(200, list(orderJSON("order_X1", "created"), orderJSON("order_X2", "paid"))))
	two.Handle("GET", "/v1/orders/order_X2/payments", testkit.JSON(200, list(paymentJSON("pay_1", "captured", nil))))
	if obs, err = New().GetPayment(context.Background(), newConn(two, nil), sdk.PaymentRef{ProviderReference: attemptRef}); err != nil || obs.State != sdk.AttemptSucceeded {
		t.Fatalf("obs = %+v err = %v", obs, err)
	}
}

func TestCheckoutDisplayConfig(t *testing.T) {
	for _, c := range []struct {
		m    sdk.PaymentMethod
		want string
	}{
		{sdk.PaymentMethod{Type: sdk.MethodUPI}, `[{"method":"upi"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodCard}, `[{"method":"card"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "HDFC"}}, `[{"banks":["HDFC"],"method":"netbanking"},{"method":"netbanking"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "PUNB"}}, `[{"banks":["PUNB_R"],"method":"netbanking"},{"method":"netbanking"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "ZZZZ"}}, `[{"method":"netbanking"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "mobikwik"}}, `[{"method":"wallet","wallets":["mobikwik"]},{"method":"wallet"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "paytm"}}, `[{"method":"wallet"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "card", BankCode: "HDFC", TenureMonths: 6}}, `[{"issuers":["HDFC"],"method":"emi"},{"method":"emi"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "cardless", BankCode: "ICIC"}}, `[{"method":"cardless_emi","providers":["icic"]},{"method":"cardless_emi"}]`},
		{sdk.PaymentMethod{Type: sdk.MethodPaylater}, `[{"method":"paylater"}]`},
	} {
		d := displayConfig(c.m)["display"].(map[string]any)
		b, _ := json.Marshal(d["blocks"].(map[string]any)["paymesh"].(map[string]any)["instruments"])
		if string(b) != c.want || fmt.Sprint(d["preferences"]) != "map[show_default_blocks:false]" {
			t.Errorf("%+v: %s", c.m, b)
		}
	}
	opts := checkoutOptions(newConn(nil, map[string]string{"checkout_name": "Shop"}), testKeyID, order{ID: "o"}, nil, sdk.PaymentMethod{}, "#42 - tea", t0.Add(10*time.Minute))
	if opts["description"] != "42 - tea" || opts["timeout"] != int64(600) || opts["name"] != "Shop" || opts["config"] != nil {
		t.Fatalf("opts = %v", opts)
	}
}

// Razorpay rejects the order when a note holds an emoji or a script tag.
func TestOrderNotesAreSafe(t *testing.T) {
	n := orderNotes("ref", "", sdk.CaptureManual, map[string]string{"gift": "for you \U0001F381!", "x": "<script>1</script>", "\u2764\ufe0f": "heart",
		"hindi": "\u0928\u092e\u0938\u094d\u0924\u0947", noteRef: "forged", "only": "\U0001F381"})
	if len(n) != 3 || n["gift"] != "for you !" || n["hindi"] != "\u0928\u092e\u0938\u094d\u0924\u0947" || n[noteRef] != "ref" {
		t.Fatalf("notes = %q", n)
	}
	if d := upiDescription("Order #42: 2 x Caf\u00e9 & more, " + strings.Repeat("y", 60)); len(d) > 49 || !strings.HasPrefix(d, "Order 42 2 x Caf more") {
		t.Fatalf("description = %q", d)
	}
}

func TestS2SUPIFallbackAndDecline(t *testing.T) {
	settings := map[string]string{"upi_s2s": "true", "upi_collect": "true"}
	intent := createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}})
	for name, mut := range map[string]func(*sdk.CreatePaymentRequest){
		"no customer": func(r *sdk.CreatePaymentRequest) { r.Customer = nil },
		"no browser":  func(r *sdk.CreatePaymentRequest) { r.BrowserInfo = nil },
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
		req := intent
		mut(&req)
		obs, err := New().CreatePayment(context.Background(), newConn(ps, settings), req)
		if err != nil || obs.NextAction == nil || obs.NextAction.Type != sdk.NextActionSDKHandoff {
			t.Fatalf("%s: obs = %+v err = %v", name, obs, err)
		}
	}
	collect := createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "payer@okbank"}})
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
	ps.Handle("POST", "/v1/payments/create/upi", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR",
		"description": "payer@okbank is not a UPI ID", "source": "customer", "reason": "invalid_vpa"}}))
	obs, err := New().CreatePayment(context.Background(), newConn(ps, settings), collect)
	if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != sdk.FailUPIVPAInvalid || obs.ProviderOrderID != "order_X1" {
		t.Fatalf("obs = %+v err = %v", obs, err)
	}
	// A problem of the connection stays an error, and its text carries no UPI ID.
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
	ps.Handle("POST", "/v1/payments/create/upi", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR",
		"description": "collect to payer@okbank is off", "reason": "upi_collect_not_enabled"}}))
	if _, err = New().CreatePayment(context.Background(), newConn(ps, settings), collect); err == nil || !sdk.AsAdapterError(err).Definitive() ||
		strings.Contains(err.Error(), "okbank") {
		t.Fatalf("err = %v", err)
	}
}

// With a fee that the customer pays on top, the captured amount stays the order amount.
func TestCapturedNeverAboveOrder(t *testing.T) {
	amount, _ := json.Marshal(orderJSON("order_X1", "paid")["amount"])
	var want int64
	if err := json.Unmarshal(amount, &want); err != nil || want == 0 {
		t.Fatalf("fixture amount %s: %v", amount, err)
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/orders/order_X1", testkit.JSON(200, orderJSON("order_X1", "paid")))
	ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(paymentJSON("pay_1", "captured", map[string]any{"amount": want + 5900}))))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderOrderID: "order_X1"})
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != want {
		t.Fatalf("obs = %+v err=%v", obs, err)
	}
}
