package phonepe

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures in this file are synthetic, shaped after the PG v1 request/response structure as
// remembered from the (no longer reachable) v1 reference; none were recorded against PhonePe.

const (
	testMerchantID = "PGTESTPAYUAT"
	testSaltKey    = "fake-salt-key-DO-NOT-LEAK-0f1e2d3c"
	testSaltIndex  = "1"
	attemptRef     = "att_01JD6Z8Q7M4X2NABCDEFGHJKMN"
	refundRef      = "rfd_01JD6Z8Q7M4X2NABCDEFGHJKMN"
	prefix         = "/apis/pg-sandbox"
	testPhone      = "+919876543210"
	testVPA        = "payer.secret@okbank"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func testCreds() map[string]string {
	return map[string]string{credMerchantID: testMerchantID, credSaltKey: testSaltKey, credSaltIndex: testSaltIndex}
}

func newConn(ps *testkit.ProviderServer, settings map[string]string) sdk.Connection {
	var c *http.Client
	if ps != nil {
		c = ps.Client()
	}
	return testkit.Conn(sdk.EnvTest, testCreds(), settings, c, testkit.NewFakeClock(t0))
}

func createReq(m sdk.PaymentMethod) sdk.CreatePaymentRequest {
	return sdk.CreatePaymentRequest{
		OperationID: "op_1", AttemptID: attemptRef, ProviderReference: attemptRef,
		Amount: sdk.Money{Amount: 250000, Currency: "INR"}, Method: m, CaptureMethod: sdk.CaptureAutomatic,
		Customer:  &sdk.Customer{ID: "cus_1", Email: "c@example.com", Phone: testPhone},
		ReturnURL: "https://paymesh.test/return/att", NotifyURL: "https://paymesh.test/hooks/phonepe/conn_test",
		ExpiresAt: t0.Add(10 * time.Minute),
	}
}

func payResponse(instr map[string]any) map[string]any {
	return map[string]any{"success": true, "code": "PAYMENT_INITIATED", "message": "Payment initiated",
		"data": map[string]any{"merchantId": testMerchantID, "merchantTransactionId": attemptRef, "instrumentResponse": instr}}
}

func statusJSON(mtid, code, state, responseCode, instrType string) map[string]any {
	success := code == "PAYMENT_SUCCESS"
	return map[string]any{"success": success, "code": code, "message": "msg " + code,
		"data": map[string]any{"merchantId": testMerchantID, "merchantTransactionId": mtid, "transactionId": "T2412041000001",
			"amount": 250000, "state": state, "responseCode": responseCode,
			"paymentInstrument": map[string]any{"type": instrType, "utr": "433812345678", "cardType": "CREDIT_CARD"}}}
}

// decodeRequest verifies the X-VERIFY header of a POST and returns the decoded payload.
func decodeRequest(t *testing.T, c testkit.Call, apiPath string) map[string]any {
	t.Helper()
	var env map[string]string
	if err := json.Unmarshal(c.Body, &env); err != nil {
		t.Fatalf("body not an envelope: %s", c.Body)
	}
	b64 := env["request"]
	want := sdk.SHA256Hex(b64+apiPath+testSaltKey) + "###" + testSaltIndex
	if got := c.Header.Get("X-Verify"); got != want {
		t.Fatalf("X-VERIFY = %q, want %q", got, want)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	m := New().Manifest()
	if m.Maturity != sdk.MaturityExperimental || New().Info().Maturity != sdk.MaturityExperimental {
		t.Fatal("maturity must be experimental")
	}
	if m.WebhookCredential() != credSaltKey || m.DocsReviewedAt != "2026-12-04" {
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
	if len(attemptRef) > caps.Payment.ProviderReferenceMaxLen || len(refundRef) > caps.Payment.ProviderReferenceMaxLen {
		t.Fatal("PayMesh references must fit")
	}
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); ok {
		t.Fatal("collect must be off by default")
	}
	caps, _ = New().Capabilities(context.Background(), newConn(nil, map[string]string{"upi_collect": "true"}))
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); !ok {
		t.Fatal("collect should be declared when enabled")
	}
}

func TestCreatePaymentPayPage(t *testing.T) {
	for _, m := range []sdk.PaymentMethod{{Type: sdk.MethodCard}, {Type: sdk.MethodNetbanking}, {Type: sdk.MethodWallet}} {
		t.Run(string(m.Type), func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", prefix+apiPay, testkit.JSON(200, payResponse(map[string]any{"type": "PAY_PAGE",
				"redirectInfo": map[string]any{"url": "https://mercury-uat.phonepe.com/transact/simulator?token=abc", "method": "GET"}})))
			obs, err := New().CreatePayment(context.Background(), newConn(ps, map[string]string{"redirect_mode": "POST"}), createReq(m))
			if err != nil {
				t.Fatal(err)
			}
			na := obs.NextAction
			if obs.State != sdk.AttemptRequiresAction || na.Type != sdk.NextActionRedirect || na.Redirect.Method != "GET" ||
				!strings.HasPrefix(na.Redirect.URL, "https://mercury-uat.phonepe.com/") || obs.Source != sdk.SourceSyncResponse {
				t.Fatalf("obs = %+v", obs)
			}
			p := decodeRequest(t, ps.Calls()[0], apiPay)
			instr, _ := p["paymentInstrument"].(map[string]any)
			if p["merchantId"] != testMerchantID || p["merchantTransactionId"] != attemptRef || p["amount"] != float64(250000) ||
				p["redirectUrl"] != "https://paymesh.test/return/att" || p["redirectMode"] != "POST" ||
				p["callbackUrl"] != "https://paymesh.test/hooks/phonepe/conn_test" || p["mobileNumber"] != "9876543210" ||
				instr["type"] != "PAY_PAGE" || len(p["merchantUserId"].(string)) != 36 {
				t.Fatalf("payload = %v", p)
			}
			b, _ := json.Marshal(obs)
			if strings.Contains(string(b), testSaltKey) {
				t.Fatal("salt key leaked into observation")
			}
		})
	}
}

func TestCreatePaymentUPI(t *testing.T) {
	cases := []struct {
		flow     string
		instr    map[string]any
		wantType string
		check    func(t *testing.T, obs sdk.PaymentObservation)
	}{
		{"intent", map[string]any{"type": "UPI_INTENT", "intentUrl": "upi://pay?pa=MERCHANTUAT@ybl&am=2500.00&tr=x"}, "UPI_INTENT",
			func(t *testing.T, obs sdk.PaymentObservation) {
				if obs.NextAction.Type != sdk.NextActionUPIIntent || !strings.HasPrefix(obs.NextAction.UPIIntent.IntentURL, "upi://pay") {
					t.Fatalf("na = %+v", obs.NextAction)
				}
			}},
		{"qr", map[string]any{"type": "UPI_QR", "qrData": "upi://pay?pa=MERCHANTUAT@ybl&am=2500.00"}, "UPI_QR",
			func(t *testing.T, obs sdk.PaymentObservation) {
				if obs.NextAction.Type != sdk.NextActionUPIQR || obs.NextAction.UPIQR.QRPayload == "" || !obs.NextAction.UPIQR.ExpiresAt.Equal(t0.Add(10*time.Minute)) {
					t.Fatalf("na = %+v", obs.NextAction)
				}
			}},
		{"collect", map[string]any{"type": "UPI_COLLECT"}, "UPI_COLLECT",
			func(t *testing.T, obs sdk.PaymentObservation) {
				if obs.NextAction.Type != sdk.NextActionUPICollectPending || obs.NextAction.UPICollectPending.VPAMasked != "pa****@okbank" {
					t.Fatalf("na = %+v", obs.NextAction)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.flow, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", prefix+apiPay, testkit.JSON(200, payResponse(c.instr)))
			m := sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: c.flow}}
			if c.flow == "collect" {
				m.UPI.VPA = testVPA
			}
			obs, err := New().CreatePayment(context.Background(), newConn(ps, map[string]string{"upi_target_app": "com.phonepe.app"}), createReq(m))
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, obs)
			p := decodeRequest(t, ps.Calls()[0], apiPay)
			instr, _ := p["paymentInstrument"].(map[string]any)
			if instr["type"] != c.wantType {
				t.Fatalf("instrument = %v", instr)
			}
			if c.flow == "intent" && instr["targetApp"] != "com.phonepe.app" {
				t.Fatalf("targetApp = %v", instr["targetApp"])
			}
			if c.flow == "collect" && instr["vpa"] != testVPA {
				t.Fatalf("vpa = %v", instr["vpa"])
			}
		})
	}
	t.Run("collect requires vpa", func(t *testing.T) {
		_, err := New().CreatePayment(context.Background(), newConn(nil, nil),
			createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect"}}))
		if ae := sdk.AsAdapterError(err); ae == nil || ae.ReachedProvider != sdk.ReachNo {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing intent url is a protocol error", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", prefix+apiPay, testkit.JSON(200, payResponse(map[string]any{"type": "UPI_INTENT"})))
		_, err := New().CreatePayment(context.Background(), newConn(ps, nil),
			createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}))
		if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrProtocol || ae.ReachedProvider != sdk.ReachMaybe {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestCreatePaymentValidation(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	cases := map[string]func(*sdk.CreatePaymentRequest){
		"non-INR":         func(r *sdk.CreatePaymentRequest) { r.Amount.Currency = "USD" },
		"zero amount":     func(r *sdk.CreatePaymentRequest) { r.Amount.Amount = 0 },
		"long reference":  func(r *sdk.CreatePaymentRequest) { r.ProviderReference = strings.Repeat("a", 39) },
		"bad charset ref": func(r *sdk.CreatePaymentRequest) { r.ProviderReference = "att 1" },
	}
	for name, mut := range cases {
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		mut(&req)
		_, err := New().CreatePayment(context.Background(), newConn(ps, nil), req)
		if ae := sdk.AsAdapterError(err); ae == nil || ae.ReachedProvider != sdk.ReachNo || !ae.Definitive() {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	if len(ps.Calls()) != 0 {
		t.Fatal("invalid requests must not reach the provider")
	}
	conn := testkit.Conn(sdk.EnvTest, map[string]string{credMerchantID: testMerchantID}, nil, ps.Client(), nil)
	_, err := New().CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("missing salt: err = %v", err)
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
		wait     time.Duration
	}{
		{"http 400", 400, `{"success":false,"code":"BAD_REQUEST","message":"Please check the inputs you have provided."}`, nil,
			sdk.ErrBadRequest, sdk.ReachYes, true, "BAD_REQUEST", 0},
		{"http 401", 401, `{"success":false,"code":"AUTHORIZATION_FAILED","message":"Key not found for the merchant"}`, nil,
			sdk.ErrAuthentication, sdk.ReachYes, true, "AUTHORIZATION_FAILED", 0},
		{"http 429", 429, `{"success":false,"code":"TOO_MANY_REQUESTS","message":"Too many requests"}`, http.Header{"Retry-After": {"3"}},
			sdk.ErrRateLimited, sdk.ReachYes, true, "TOO_MANY_REQUESTS", 3 * time.Second},
		{"http 500", 500, `{"success":false,"code":"INTERNAL_SERVER_ERROR","message":"There is an error trying to process your transaction at the moment."}`, nil,
			sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "INTERNAL_SERVER_ERROR", 0},
		{"http 502 html", 502, `<html>bad gateway</html>`, nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "", 0},
		{"2xx BAD_REQUEST", 200, `{"success":false,"code":"BAD_REQUEST","message":"Invalid amount"}`, nil,
			sdk.ErrBadRequest, sdk.ReachYes, true, "BAD_REQUEST", 0},
		{"2xx AUTHORIZATION_FAILED", 200, `{"success":false,"code":"AUTHORIZATION_FAILED","message":"X-VERIFY header is incorrect"}`, nil,
			sdk.ErrAuthentication, sdk.ReachYes, true, "AUTHORIZATION_FAILED", 0},
		{"2xx INTERNAL_SERVER_ERROR", 200, `{"success":false,"code":"INTERNAL_SERVER_ERROR","message":"oops"}`, nil,
			sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, "INTERNAL_SERVER_ERROR", 0},
		{"duplicate 4xx", 400, `{"success":false,"code":"DUPLICATE_TXN_REQUEST","message":"Duplicate transaction"}`, nil,
			sdk.ErrBadRequest, sdk.ReachMaybe, false, "DUPLICATE_TXN_REQUEST", 0},
		{"duplicate 2xx", 200, `{"success":false,"code":"BAD_REQUEST","message":"Duplicate merchantTransactionId"}`, nil,
			sdk.ErrBadRequest, sdk.ReachMaybe, false, "BAD_REQUEST", 0},
		{"unparseable 2xx", 200, `{"success":tru`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, "", 0},
		{"unexpected 2xx code", 200, `{"success":false,"code":"SOMETHING_NEW","message":"?"}`, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", prefix+apiPay, func(testkit.Call) (int, http.Header, []byte) {
				h := http.Header{"Content-Type": {"application/json"}}
				for k, v := range c.hdr {
					h[k] = v
				}
				return c.status, h, []byte(c.body)
			})
			_, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
			ae := sdk.AsAdapterError(err)
			if ae == nil || ae.Class != c.class || ae.ReachedProvider != c.reach || ae.Definitive() != c.definite ||
				ae.ProviderCode != c.code || ae.RetryAfter != c.wait {
				t.Fatalf("got %+v", ae)
			}
			if strings.Contains(err.Error(), testSaltKey) {
				t.Fatal("salt key in error string")
			}
		})
	}
	t.Run("declined at create", func(t *testing.T) {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", prefix+apiPay, testkit.JSON(200, statusJSON(attemptRef, "PAYMENT_DECLINED", "FAILED", "", "UPI")))
		obs, err := New().CreatePayment(context.Background(), newConn(ps, nil),
			createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}))
		if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != sdk.FailUPICustomerDeclined {
			t.Fatalf("obs=%+v err=%v", obs, err)
		}
	})
}

func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
}

func TestStatusMapTotality(t *testing.T) {
	for _, c := range documentedPaymentCodes {
		_, inMap := paymentCodeMap.Lookup(c)
		_, isErr := businessErrors[c]
		if !inMap && !isErr && c != codeNotFound {
			t.Fatalf("documented code %q neither mapped, an API error nor not-found", c)
		}
		_, inRefund := refundCodeMap.Lookup(c)
		if !inRefund && !isErr && c != codeNotFound {
			t.Fatalf("documented code %q unmapped for refunds", c)
		}
	}
	for _, s := range documentedStates {
		if _, ok := paymentStateMap.Lookup(s); !ok {
			t.Fatalf("state %q unmapped", s)
		}
		if _, ok := refundStateMap.Lookup(s); !ok {
			t.Fatalf("refund state %q unmapped", s)
		}
	}
	if len(paymentCodeMap) != 6 || len(paymentStateMap) != 3 || len(refundCodeMap) != 6 {
		t.Fatal("status tables changed: update the documented lists and README")
	}
}

func TestErrorMapTotality(t *testing.T) {
	for _, c := range documentedResponseCodes {
		if f, ok := errorMap[c]; !ok || !f.Known() || f == sdk.FailUnknown {
			t.Fatalf("response code %q unmapped", c)
		}
	}
	if len(errorMap) != len(documentedResponseCodes) {
		t.Fatal("errorMap and documentedResponseCodes differ")
	}
	for k, c := range codeFailureMap {
		if !c.Known() {
			t.Fatalf("%q → unknown normalized code", k)
		}
	}
}

func statusRoute(ps *testkit.ProviderServer, t *testing.T, mtid string, status int, body any) {
	path := "/pg/v1/status/" + testMerchantID + "/" + mtid
	ps.Handle("GET", prefix+path, func(c testkit.Call) (int, http.Header, []byte) {
		want := sdk.SHA256Hex(path+testSaltKey) + "###" + testSaltIndex
		if c.Header.Get("X-Verify") != want || c.Header.Get("X-Merchant-Id") != testMerchantID {
			t.Errorf("bad status headers: %v", c.Header)
			return 401, nil, []byte(`{"success":false,"code":"AUTHORIZATION_FAILED"}`)
		}
		b, _ := json.Marshal(body)
		return status, http.Header{"Content-Type": {"application/json"}}, b
	})
}

func TestGetPaymentStatusMapping(t *testing.T) {
	for code, want := range paymentCodeMap {
		t.Run(code, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			statusRoute(ps, t, attemptRef, 200, statusJSON(attemptRef, code, "PENDING", "", "UPI"))
			obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
			if err != nil || obs.State != want || obs.Source != sdk.SourceStatusInquiry || obs.ProviderPaymentID != "T2412041000001" {
				t.Fatalf("obs=%+v err=%v", obs, err)
			}
			if want == sdk.AttemptSucceeded && (obs.AmountCaptured != 250000 || obs.UTR != "433812345678" || obs.RRN != "433812345678") {
				t.Fatalf("succeeded obs = %+v", obs)
			}
			if want == sdk.AttemptFailed && obs.Failure == nil {
				t.Fatal("failed without failure")
			}
		})
	}
	for state, want := range paymentStateMap {
		ps := testkit.NewProviderServer(t)
		statusRoute(ps, t, attemptRef, 200, statusJSON(attemptRef, "SOME_NEW_CODE", state, "", "CARD"))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != want {
			t.Fatalf("state %s: obs=%+v err=%v", state, obs, err)
		}
	}
	ps := testkit.NewProviderServer(t)
	statusRoute(ps, t, attemptRef, 200, statusJSON(attemptRef, "SOME_NEW_CODE", "WEIRD", "", "CARD"))
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || obs.State != sdk.AttemptUnknown {
		t.Fatalf("undocumented: obs=%+v err=%v", obs, err)
	}
}

func TestGetPaymentNotFound(t *testing.T) {
	for _, status := range []int{200, 400, 404} {
		ps := testkit.NewProviderServer(t)
		statusRoute(ps, t, attemptRef, status, map[string]any{"success": false, "code": "TRANSACTION_NOT_FOUND", "message": "No Transaction found with the given details."})
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || !obs.NotFound || obs.State != sdk.AttemptUnknown {
			t.Fatalf("http %d: obs=%+v err=%v", status, obs, err)
		}
	}
	ps := testkit.NewProviderServer(t)
	statusRoute(ps, t, attemptRef, 200, statusJSON("other_ref", "PAYMENT_SUCCESS", "COMPLETED", "SUCCESS", "UPI"))
	if _, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef}); err == nil {
		t.Fatal("response for another transaction accepted")
	}
}

func TestFailureMapping(t *testing.T) {
	cases := []struct {
		code, responseCode, instr string
		want                      sdk.FailureCode
	}{
		{"PAYMENT_ERROR", "ZA", "UPI", sdk.FailUPICustomerDeclined},
		{"PAYMENT_ERROR", "ZM", "UPI", sdk.FailUPICustomerDeclined},
		{"PAYMENT_ERROR", "Z9", "UPI", sdk.FailInsufficientFunds},
		{"PAYMENT_ERROR", "Z8", "UPI", sdk.FailUPIDailyLimitExceeded},
		{"PAYMENT_ERROR", "U69", "UPI", sdk.FailUPITimeoutCustomer},
		{"PAYMENT_ERROR", "ZH", "UPI", sdk.FailUPIVPAInvalid},
		{"PAYMENT_ERROR", "U16", "UPI", sdk.FailRiskRejectedByProvider},
		{"PAYMENT_ERROR", "U30", "UPI", sdk.FailProcessingError},
		{"PAYMENT_ERROR", "QQ7", "UPI", sdk.FailUnknown},
		{"TIMED_OUT", "", "UPI", sdk.FailUPITimeoutCustomer},
		{"TIMED_OUT", "QQ7", "CARD", sdk.FailExpired},
		{"PAYMENT_DECLINED", "", "CARD", sdk.FailCardDeclined},
		{"PAYMENT_DECLINED", "", "UPI", sdk.FailUPICustomerDeclined},
		{"PAYMENT_ERROR", "", "NETBANKING", sdk.FailProcessingError},
	}
	for _, c := range cases {
		ps := testkit.NewProviderServer(t)
		statusRoute(ps, t, attemptRef, 200, statusJSON(attemptRef, c.code, "FAILED", c.responseCode, c.instr))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != c.want {
			t.Fatalf("%s/%s/%s: failure=%+v err=%v", c.code, c.responseCode, c.instr, obs.Failure, err)
		}
	}
}

func TestValidateCredentials(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	statusRoute(ps, t, credCheckReference, 200, map[string]any{"success": false, "code": "TRANSACTION_NOT_FOUND"})
	if err := New().ValidateCredentials(context.Background(), newConn(ps, nil)); err != nil {
		t.Fatal(err)
	}
	bad := testkit.NewProviderServer(t)
	bad.Handle("GET", prefix+"/pg/v1/status/", testkit.Raw(401, "application/json", []byte(`{"success":false,"code":"AUTHORIZATION_FAILED","message":"Key not found"}`)))
	err := New().ValidateCredentials(context.Background(), newConn(bad, nil))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testSaltKey) {
		t.Fatal("salt in error")
	}
}

func refundRequest() sdk.CreateRefundRequest {
	return sdk.CreateRefundRequest{RefundID: "rfd_x", ProviderReference: refundRef,
		Payment: sdk.PaymentRef{ProviderReference: attemptRef, ProviderPaymentID: "T2412041000001"},
		Amount:  sdk.Money{Amount: 100000, Currency: "INR"}}
}

func TestCreateRefund(t *testing.T) {
	for code, want := range refundCodeMap {
		t.Run(code, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			body := statusJSON(refundRef, code, "PENDING", "", "UPI")
			body["success"] = code != "PAYMENT_ERROR" && code != "PAYMENT_DECLINED" && code != "TIMED_OUT"
			ps.Handle("POST", prefix+apiRefund, testkit.JSON(200, body))
			obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), refundRequest())
			if err != nil || obs.State != want || obs.ProviderRefundID != "T2412041000001" || obs.Source != sdk.SourceSyncResponse {
				t.Fatalf("obs=%+v err=%v", obs, err)
			}
			p := decodeRequest(t, ps.Calls()[0], apiRefund)
			if p["merchantTransactionId"] != refundRef || p["originalTransactionId"] != attemptRef || p["amount"] != float64(100000) ||
				p["merchantUserId"] != merchantUserID(attemptRef) || !strings.Contains(p["callbackUrl"].(string), "paymesh_kind=refund") {
				t.Fatalf("payload = %v", p)
			}
		})
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", prefix+apiRefund, testkit.Raw(400, "application/json", []byte(`{"success":false,"code":"DUPLICATE_TXN_REQUEST","message":"Duplicate"}`)))
	_, err := New().CreateRefund(context.Background(), newConn(ps, nil), refundRequest())
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Definitive() || ae.ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("duplicate err = %v", err)
	}
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("POST", prefix+apiRefund, testkit.Raw(400, "application/json", []byte(`{"success":false,"code":"BAD_REQUEST","message":"Refund amount exceeds"}`)))
	_, err = New().CreateRefund(context.Background(), newConn(ps2, nil), refundRequest())
	if ae := sdk.AsAdapterError(err); ae == nil || !ae.Definitive() {
		t.Fatalf("over-refund err = %v", err)
	}
	r := refundRequest()
	r.Payment.ProviderReference = ""
	if _, err := New().CreateRefund(context.Background(), newConn(ps2, nil), r); sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
		t.Fatalf("missing original ref: %v", err)
	}
}

func TestGetRefund(t *testing.T) {
	for code, want := range refundCodeMap {
		ps := testkit.NewProviderServer(t)
		statusRoute(ps, t, refundRef, 200, statusJSON(refundRef, code, "PENDING", "", "UPI"))
		obs, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef})
		if err != nil || obs.State != want || obs.Source != sdk.SourceStatusInquiry {
			t.Fatalf("%s: obs=%+v err=%v", code, obs, err)
		}
		if want == sdk.RefundFailed && obs.Failure == nil {
			t.Fatal("failed refund without failure")
		}
	}
	for state, want := range refundStateMap {
		ps := testkit.NewProviderServer(t)
		statusRoute(ps, t, refundRef, 200, statusJSON(refundRef, "NEW_CODE", state, "", "UPI"))
		obs, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef})
		if err != nil || obs.State != want {
			t.Fatalf("state %s: obs=%+v err=%v", state, obs, err)
		}
	}
	ps := testkit.NewProviderServer(t)
	statusRoute(ps, t, refundRef, 400, map[string]any{"success": false, "code": "TRANSACTION_NOT_FOUND"})
	obs, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef})
	if err != nil || !obs.NotFound {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

// callback builds a signed PG v1 callback around a response object.
func callback(resp any, salt string) sdk.WebhookInput {
	raw, _ := json.Marshal(resp)
	b64 := base64.StdEncoding.EncodeToString(raw)
	body, _ := json.Marshal(map[string]string{"response": b64})
	return sdk.WebhookInput{RawBody: body, ReceivedAt: t0, Headers: http.Header{
		"X-Verify":     {sdk.SHA256Hex(b64+salt) + "###" + testSaltIndex},
		"Content-Type": {"application/json"},
	}}
}

func wrongSaltConn() sdk.Connection {
	c := testCreds()
	c[credSaltKey] = "another-salt"
	return testkit.Conn(sdk.EnvTest, c, nil, nil, nil)
}

func TestWebhookTamper(t *testing.T) {
	in := callback(statusJSON(attemptRef, "PAYMENT_SUCCESS", "COMPLETED", "SUCCESS", "UPI"), testSaltKey)
	testkit.CheckWebhookTamper(t, New(), newConn(nil, nil), in, wrongSaltConn())
}

func TestWebhookVerifyEdgeCases(t *testing.T) {
	a := New()
	ctx := context.Background()
	in := callback(statusJSON(attemptRef, "PAYMENT_SUCCESS", "COMPLETED", "SUCCESS", "UPI"), testSaltKey)
	v, err := a.VerifyWebhook(ctx, newConn(nil, nil), in)
	if err != nil || v.EventType != eventPayment || v.DedupeKey == "" {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	wrongIdx := in
	wrongIdx.Headers = http.Header{"X-Verify": {strings.Replace(in.Headers.Get("X-Verify"), "###1", "###2", 1)}}
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), wrongIdx); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("wrong salt index: %v", err)
	}
	noHdr := in
	noHdr.Headers = http.Header{}
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), noHdr); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("missing header: %v", err)
	}
	garbage := in
	garbage.RawBody = []byte("not json")
	if _, err := a.VerifyWebhook(ctx, newConn(nil, nil), garbage); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("garbage: %v", err)
	}
	noSalt := testkit.Conn(sdk.EnvTest, map[string]string{credMerchantID: testMerchantID}, nil, nil, nil)
	if _, err := a.VerifyWebhook(ctx, noSalt, in); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing salt: %v", err)
	}
	refundIn := in
	refundIn.Query = "paymesh_kind=refund"
	v2, err := a.VerifyWebhook(ctx, newConn(nil, nil), refundIn)
	if err != nil || v2.EventType != eventRefund || v2.DedupeKey != v.DedupeKey {
		t.Fatalf("refund kind: v=%+v err=%v", v2, err)
	}
	// The key covers only the signed response: unsigned envelope fields or headers added to a
	// replay do not make it a new webhook.
	var env map[string]string
	_ = json.Unmarshal(in.RawBody, &env)
	env["replayed"] = "1"
	padded := in
	padded.RawBody, _ = json.Marshal(env)
	padded.Headers = in.Headers.Clone()
	padded.Headers.Set("X-Request-Id", "forged")
	if v3, err := a.VerifyWebhook(ctx, newConn(nil, nil), padded); err != nil || v3.DedupeKey != v.DedupeKey {
		t.Fatalf("unsigned additions changed the key: %+v %v", v3, err)
	}
}

func parse(t *testing.T, in sdk.WebhookInput) sdk.Observation {
	t.Helper()
	a := New()
	v, err := a.VerifyWebhook(context.Background(), newConn(nil, nil), in)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), newConn(nil, nil), v)
	if err != nil || len(obs) != 1 {
		t.Fatalf("obs=%v err=%v", obs, err)
	}
	return obs[0]
}

func TestParseWebhook(t *testing.T) {
	for code, want := range paymentCodeMap {
		o := parse(t, callback(statusJSON(attemptRef, code, "PENDING", "ZA", "UPI"), testSaltKey))
		if o.Ignored || o.Kind != sdk.ObsPayment || o.Payment.State != want || o.Payment.Source != sdk.SourceWebhook ||
			o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.ProviderPaymentID != "T2412041000001" ||
			o.PaymentRef.Amount != (sdk.Money{Amount: 250000, Currency: "INR"}) || !o.Payment.ObservedAt.Equal(t0) {
			t.Fatalf("%s: %+v %+v", code, o.Payment, o.PaymentRef)
		}
	}
	for code, want := range refundCodeMap {
		in := callback(statusJSON(refundRef, code, "PENDING", "", "UPI"), testSaltKey)
		in.Query = "paymesh_kind=refund"
		o := parse(t, in)
		if o.Kind != sdk.ObsRefund || o.Refund.State != want || o.RefundRef.ProviderReference != refundRef || o.RefundRef.ProviderRefundID != "T2412041000001" {
			t.Fatalf("%s: %+v %+v", code, o.Refund, o.RefundRef)
		}
	}
	for _, code := range []string{"SOMETHING_NEW", "TRANSACTION_NOT_FOUND", ""} {
		if o := parse(t, callback(statusJSON(attemptRef, code, "PENDING", "", "UPI"), testSaltKey)); !o.Ignored {
			t.Fatalf("%q not ignored", code)
		}
	}
	// Malformed but verified content is an error, never a panic.
	a := New()
	for _, body := range []string{`{"response":"!!!"}`, `{"response":"bm90IGpzb24="}`, `[]`} {
		if _, err := a.ParseWebhook(context.Background(), newConn(nil, nil), sdk.VerifiedWebhook{RawBody: []byte(body)}); err == nil {
			t.Fatalf("expected error for %s", body)
		}
	}
}

func TestMoney(t *testing.T) {
	testkit.CheckMoney(t, func(m sdk.Money) (string, error) { return sdk.FormatDecimal(m.Amount, m.Currency) })
	for _, amt := range []int64{1, 100, 999999999} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", prefix+apiPay, testkit.JSON(200, payResponse(map[string]any{"type": "PAY_PAGE", "redirectInfo": map[string]any{"url": "https://x.phonepe.com/p"}})))
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		req.Amount.Amount = amt
		if _, err := New().CreatePayment(context.Background(), newConn(ps, nil), req); err != nil {
			t.Fatal(err)
		}
		if p := decodeRequest(t, ps.Calls()[0], apiPay); p["amount"] != float64(amt) {
			t.Fatalf("amount = %v want %d paise", p["amount"], amt)
		}
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	a := New(WithLogger(lc.Logger()))
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", prefix+apiPay, testkit.JSON(200, payResponse(map[string]any{"type": "UPI_COLLECT"})))
	failed := statusJSON(attemptRef, "PAYMENT_ERROR", "FAILED", "U30", "CARD")
	failed["message"] = "card 4111 1111 1111 1111 declined"
	failed["data"].(map[string]any)["paymentInstrument"].(map[string]any)["vpa"] = testVPA
	statusRoute(ps, t, attemptRef, 200, failed)
	ps.Handle("POST", prefix+apiRefund, testkit.Raw(400, "application/json", []byte(`{"success":false,"code":"BAD_REQUEST","message":"card 4111111111111111 bad"}`)))
	conn := newConn(ps, map[string]string{"upi_collect": "true"})
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: testVPA}})
	if _, err := a.CreatePayment(context.Background(), conn, req); err != nil {
		t.Fatal(err)
	}
	obs, err := a.GetPayment(context.Background(), conn, sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := a.CreateRefund(context.Background(), conn, refundRequest())
	if rerr == nil {
		t.Fatal("expected refund error")
	}
	out := lc.String()
	if !strings.Contains(out, "phonepe request") || !strings.Contains(out, "phonepe response") {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testSaltKey, testVPA, "9876543210")
	if strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(testVPA))[:12]) {
		t.Fatal("base64 payload logged")
	}
	testkit.AssertNoSecrets(t, rerr.Error(), testSaltKey)
	testkit.AssertNoSecrets(t, obs.Failure.Message)
}
