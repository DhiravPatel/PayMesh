package phonepe

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures follow the samples in PhonePe's Standard Checkout v2 API reference (read 2026-12-08);
// none were recorded against PhonePe.

const (
	testSecret      = "fake-client-secret-DO-NOT-LEAK-0f1e2d3c"
	testWebhookPass = "fake-webhook-password-DO-NOT-LEAK"
	testToken       = "fake-access-token-DO-NOT-LEAK"
	attemptRef      = "att_01KBMCVT80ABCDEFGHJKMNPQRS"
	refundRef       = "rfd_01KBMCVT80ABCDEFGHJKMNPQRS"
	prefix          = "/apis/pg-sandbox"
	pathToken       = prefix + "/v1/oauth/token"
	pathOrder       = prefix + "/checkout/v2/order/"
	returnURL       = "https://paymesh.test/return/att"
)

// t0 is close to the time in attemptRef (see TestExpireAfter).
var t0 = time.Date(2025, 12, 4, 10, 0, 0, 0, time.UTC)

var ctx = context.Background()

func testCreds() map[string]string {
	return map[string]string{credClientID: "CLIENT_UAT", credClientVersion: "1", credClientSecret: testSecret,
		credWebhookUsername: "hookuser", credWebhookPassword: testWebhookPass}
}

func newConn(ps *testkit.ProviderServer, clock *testkit.FakeClock) sdk.Connection {
	var c *http.Client
	if ps != nil {
		c = ps.Client()
	}
	if clock == nil {
		clock = testkit.NewFakeClock(t0)
	}
	return testkit.Conn(sdk.EnvTest, testCreds(), nil, c, clock)
}

func tokenRoute(clock *testkit.FakeClock) testkit.Route {
	return func(c testkit.Call) (int, http.Header, []byte) {
		now := t0
		if clock != nil {
			now = clock.Now()
		}
		return testkit.JSON(200, map[string]any{"access_token": testToken, "expires_at": now.Add(time.Hour).Unix(), "token_type": "O-Bearer"})(c)
	}
}

// server answers token requests; the test adds the rest.
func server(t *testing.T) *testkit.ProviderServer {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", pathToken, tokenRoute(nil))
	return ps
}

func createReq(m sdk.PaymentMethod) sdk.CreatePaymentRequest {
	return sdk.CreatePaymentRequest{
		OperationID: "op_1", AttemptID: attemptRef, ProviderReference: attemptRef,
		Amount: sdk.Money{Amount: 250000, Currency: "INR"}, Method: m, CaptureMethod: sdk.CaptureAutomatic,
		Customer:  &sdk.Customer{ID: "cus_1", Email: "c@example.com", Phone: "+91 98765-43210", Name: "Asha Rao"},
		ReturnURL: returnURL, NotifyURL: "https://paymesh.test/hooks/phonepe/conn_test",
	}
}

func refundReq() sdk.CreateRefundRequest {
	return sdk.CreateRefundRequest{OperationID: "op_2", ProviderReference: refundRef,
		Payment: sdk.PaymentRef{ProviderReference: attemptRef}, Amount: sdk.Money{Amount: 5000, Currency: "INR"}}
}

var payOK = testkit.Raw(200, "application/json",
	[]byte(`{"orderId":"OMO1","state":"PENDING","expireAt":1764843600000,"redirectUrl":"https://mercury-uat.phonepe.com/transact/uat_v2?token=x"}`))

func raw(status int, body string) testkit.Route {
	return testkit.Raw(status, "application/json", []byte(body))
}

const noOrder = `{"success":false,"code":"INVALID_MERCHANT_ORDER_ID","message":"No entry found for given merchant order id"}`

func adapterErr(t *testing.T, err error) *sdk.AdapterError {
	t.Helper()
	var ae *sdk.AdapterError
	if !errors.As(err, &ae) {
		t.Fatalf("want AdapterError, got %v", err)
	}
	return ae
}

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	m := New().Manifest()
	if m.Maturity != sdk.MaturityExperimental || m.WebhookCredential() != credWebhookPassword || m.DocsReviewedAt != "2026-12-08" {
		t.Fatalf("manifest = %+v", m)
	}
	caps, _ := New().Capabilities(ctx, newConn(nil, nil))
	if caps.Payment.ThreeDS || caps.Payment.SaveMethod {
		t.Fatal("PhonePe has no 3DS request field and returns no card token")
	}
	if len(attemptRef) > caps.Payment.ProviderReferenceMaxLen {
		t.Fatal("PayMesh references must fit")
	}
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); ok {
		t.Fatal("collect must not be declared")
	}
}

func TestCreatePaymentRequestBytes(t *testing.T) {
	for name, c := range map[string]struct {
		m    sdk.PaymentMethod
		mode string
	}{
		"upi":          {sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}, `{"type":"UPI"}`},
		"card":         {sdk.PaymentMethod{Type: sdk.MethodCard}, `{"type":"CARD"}`},
		"wallet":       {sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "phonepe"}}, `{"type":"WALLET"}`},
		"emi":          {sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "card"}}, `{"type":"EMI"}`},
		"bank":         {sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "HDFC"}}, `{"type":"NET_BANKING","banks":["HDFC"]}`},
		"uco":          {sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "UCBA"}}, `{"type":"NET_BANKING","banks":["UCOBANK"]}`},
		"unknown bank": {sdk.PaymentMethod{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "ZZZZ"}}, `{"type":"NET_BANKING"}`},
	} {
		t.Run(name, func(t *testing.T) {
			ps := server(t)
			ps.Handle("POST", prefix+pathPay, payOK)
			a, clock := New(), testkit.NewFakeClock(t0)
			req := createReq(c.m)
			req.ExpiresAt = t0.Add(20 * time.Minute)
			for range 2 { // a resend, minutes later, must send the same bytes
				obs, err := a.CreatePayment(ctx, newConn(ps, clock), req)
				if err != nil || obs.State != sdk.AttemptRequiresAction || obs.ProviderOrderID != "OMO1" ||
					obs.NextAction.Type != sdk.NextActionRedirect || obs.NextAction.Redirect.Method != "GET" {
					t.Fatalf("obs=%+v err=%v", obs, err)
				}
				clock.Advance(5 * time.Minute)
			}
			want := `{"merchantOrderId":"` + attemptRef + `","amount":250000,"expireAfter":1200,"paymentFlow":{"type":"PG_CHECKOUT",` +
				`"merchantUrls":{"redirectUrl":"` + returnURL + `"},"paymentModeConfig":{"version":"V2","enabledPaymentModes":[` + c.mode +
				`]}},"prefillUserLoginDetails":{"phoneNumber":"9876543210"}}`
			calls := ps.Calls()
			if len(calls) != 3 { // one token, two orders
				t.Fatalf("%d calls", len(calls))
			}
			for _, call := range calls[1:] {
				if string(call.Body) != want {
					t.Fatalf("body\n got %s\nwant %s", call.Body, want)
				}
				if call.Header.Get("Authorization") != "O-Bearer "+testToken {
					t.Fatal("authorization header")
				}
			}
			tok := calls[0]
			if tok.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
				string(tok.Body) != "client_id=CLIENT_UAT&client_secret="+testSecret+"&client_version=1&grant_type=client_credentials" {
				t.Fatalf("token request %s", tok.Body)
			}
		})
	}
}

func TestExpireAfter(t *testing.T) {
	created, ok := sdk.ReferenceTime(attemptRef)
	if !ok || created.Sub(t0).Abs() > time.Second {
		t.Fatalf("referenceTime = %v %v", created.UTC(), ok)
	}
	for d, want := range map[time.Duration]int64{time.Minute: 300, 10 * time.Minute: 600, 48 * time.Hour: 3600, -time.Hour: 300} {
		if got := expireAfter(attemptRef, created.Add(d)); got != want {
			t.Errorf("%v: %d want %d", d, got, want)
		}
	}
	if expireAfter(attemptRef, time.Time{}) != 0 || expireAfter("custom-ref", t0) != 0 || expireAfter("att_ZZZZZZZZZZZZZZZZZZZZZZZZZZ", t0) != 0 {
		t.Error("want PhonePe's default")
	}
}

func TestPhonePrefill(t *testing.T) {
	for in, want := range map[string]string{"+919876543210": "9876543210", "09876543210": "9876543210", "9876543210": "9876543210",
		"+14155550123": "", "12345": "", "": "", "+91 1234567890": ""} {
		if got := mobileNumber(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}

func TestCreatePaymentValidation(t *testing.T) {
	for name, mut := range map[string]func(*sdk.CreatePaymentRequest){
		"usd":        func(r *sdk.CreatePaymentRequest) { r.Amount.Currency = "USD" },
		"below 1 Rs": func(r *sdk.CreatePaymentRequest) { r.Amount.Amount = 99 },
		"reference":  func(r *sdk.CreatePaymentRequest) { r.ProviderReference = strings.Repeat("a", 64) },
		"return url": func(r *sdk.CreatePaymentRequest) { r.ReturnURL = "" },
		"collect": func(r *sdk.CreatePaymentRequest) {
			r.Method = sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "a@b"}}
		},
		"cardless emi": func(r *sdk.CreatePaymentRequest) {
			r.Method = sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "cardless"}}
		},
		"other wallet": func(r *sdk.CreatePaymentRequest) {
			r.Method = sdk.PaymentMethod{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "paytm"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ps := server(t)
			req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
			mut(&req)
			_, err := New().CreatePayment(ctx, newConn(ps, nil), req)
			if ae := adapterErr(t, err); !ae.Definitive() || ae.Class != sdk.ErrBadRequest || len(ps.Calls()) != 0 {
				t.Fatalf("err=%+v calls=%d", ae, len(ps.Calls()))
			}
		})
	}
}

// The core may charge through another provider only after a definitive error.
func TestCreatePaymentErrors(t *testing.T) {
	for name, c := range map[string]struct {
		create, status testkit.Route // status: what the order lookup after a rejection answers
		class          sdk.ErrorClass
		definitive     bool
	}{
		"rejected, no such order":       {raw(400, `{"code":"BAD_REQUEST","message":"Bad Request"}`), raw(400, noOrder), sdk.ErrBadRequest, true},
		"rejected as duplicate":         {raw(400, `{"code":"BAD_REQUEST","message":"Bad Request"}`), raw(200, `{"orderId":"OMO1","state":"PENDING","amount":250000}`), sdk.ErrBadRequest, false},
		"rejected, lookup fails":        {raw(400, `{"code":"BAD_REQUEST"}`), raw(500, `{}`), sdk.ErrBadRequest, false},
		"rejected, lookup unclear":      {raw(400, `{"code":"BAD_REQUEST"}`), raw(404, `nope`), sdk.ErrBadRequest, false},
		"error body with 200":           {raw(200, `{"code":"BAD_REQUEST"}`), raw(200, noOrder), sdk.ErrBadRequest, true},
		"not authorised":                {raw(403, `{"code":"AUTHORIZATION_FAILED"}`), nil, sdk.ErrAuthentication, true},
		"rate limited":                  {raw(429, `{}`), nil, sdk.ErrRateLimited, true},
		"internal error":                {raw(500, `{"code":"INTERNAL_SERVER_ERROR"}`), nil, sdk.ErrProviderUnavailable, false},
		"internal error with 400":       {raw(400, `{"code":"INTERNAL_SERVER_ERROR"}`), nil, sdk.ErrProviderUnavailable, false},
		"request timeout":               {raw(408, `{}`), nil, sdk.ErrProviderUnavailable, false},
		"success without page":          {raw(200, `{"orderId":"OMO1","state":"PENDING"}`), nil, sdk.ErrProtocol, false},
		"success with a bad page":       {raw(200, `{"orderId":"OMO1","state":"PENDING","redirectUrl":"javascript:alert(1)"}`), nil, sdk.ErrProtocol, false},
		"success that cannot be parsed": {raw(200, `<html>`), nil, sdk.ErrProtocol, false},
	} {
		t.Run(name, func(t *testing.T) {
			ps := server(t)
			ps.Handle("POST", prefix+pathPay, c.create)
			if c.status != nil {
				ps.Handle("GET", pathOrder, c.status)
			}
			_, err := New().CreatePayment(ctx, newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
			if ae := adapterErr(t, err); ae.Class != c.class || ae.Definitive() != c.definitive {
				t.Fatalf("class=%v definitive=%v: %v", ae.Class, ae.Definitive(), err)
			}
			if n := ps.CallCount("POST", prefix+pathPay); n != 1 {
				t.Fatalf("create sent %d times", n)
			}
		})
	}
}

func TestTokenFailureIsNotProcessed(t *testing.T) {
	for name, c := range map[string]struct {
		route testkit.Route
		class sdk.ErrorClass
	}{
		"wrong client id": {raw(404, `{}`), sdk.ErrAuthentication},
		"bad request":     {raw(400, `{"code":"BAD_REQUEST"}`), sdk.ErrAuthentication},
		"wrong secret":    {raw(401, `{"errorCode":"UNAUTHORIZED"}`), sdk.ErrAuthentication},
		"outage":          {raw(503, ``), sdk.ErrProviderUnavailable},
		"garbage":         {raw(200, `{}`), sdk.ErrProtocol},
	} {
		t.Run(name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", pathToken, c.route)
			a, conn := New(), newConn(ps, nil)
			_, err := a.CreatePayment(ctx, conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
			ae := adapterErr(t, err)
			if ae.Class != c.class || !ae.Definitive() || ps.CallCount("POST", prefix+pathPay) != 0 {
				t.Fatalf("%+v", ae)
			}
			testkit.AssertNoSecrets(t, err.Error(), testSecret)
			if err := a.ValidateCredentials(ctx, conn); err == nil {
				t.Fatal("ValidateCredentials must fail")
			}
		})
	}
}

func TestTokenCache(t *testing.T) {
	clock := testkit.NewFakeClock(t0)
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", pathToken, tokenRoute(clock))
	ps.Handle("POST", prefix+pathPay, payOK)
	a, conn := New(), newConn(ps, clock)
	create := func() {
		t.Helper()
		if _, err := a.CreatePayment(ctx, conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard})); err != nil {
			t.Error(err)
		}
	}
	tokens := func(want int) {
		t.Helper()
		if n := ps.CallCount("POST", pathToken); n != want {
			t.Fatalf("%d token requests, want %d", n, want)
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(create)
	}
	wg.Wait()
	tokens(1)
	clock.Advance(29 * time.Minute)
	create()
	tokens(1)
	clock.Advance(2 * time.Minute) // past half of its life
	create()
	tokens(2)

	// Other credentials never share a token.
	other := testCreds()
	other[credClientSecret] = "another"
	if _, err := a.CreatePayment(ctx, testkit.Conn(sdk.EnvTest, other, nil, ps.Client(), clock), createReq(sdk.PaymentMethod{Type: sdk.MethodCard})); err != nil {
		t.Fatal(err)
	}
	tokens(3)
}

func TestTokenRenewalOutage(t *testing.T) {
	clock := testkit.NewFakeClock(t0)
	ps := testkit.NewProviderServer(t)
	n := 0
	ps.Handle("POST", pathToken, func(c testkit.Call) (int, http.Header, []byte) {
		if n++; n > 1 {
			return 503, nil, nil
		}
		return tokenRoute(clock)(c)
	})
	ps.Handle("POST", prefix+pathPay, payOK)
	a, conn, req := New(), newConn(ps, clock), createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	for _, step := range []struct {
		wait time.Duration
		ok   bool
	}{{0, true}, {40 * time.Minute, true}, {20 * time.Minute, false}} { // the old token works until it expires
		clock.Advance(step.wait)
		if _, err := a.CreatePayment(ctx, conn, req); (err == nil) != step.ok {
			t.Fatalf("after %v: %v", step.wait, err)
		}
	}
}

func TestRejectedTokenIsReplacedOnce(t *testing.T) {
	for _, recovers := range []bool{true, false} {
		ps := server(t)
		n := 0
		ps.Handle("POST", prefix+pathPay, func(c testkit.Call) (int, http.Header, []byte) {
			if n++; n == 1 || (n == 3 && recovers) {
				return payOK(c)
			}
			return 401, nil, nil
		})
		a, conn, req := New(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		if _, err := a.CreatePayment(ctx, conn, req); err != nil {
			t.Fatal(err)
		}
		_, err := a.CreatePayment(ctx, conn, req)
		if recovers && err != nil {
			t.Fatal(err)
		}
		if !recovers {
			if ae := adapterErr(t, err); ae.Class != sdk.ErrAuthentication || !ae.Definitive() {
				t.Fatalf("%+v", ae)
			}
		}
		if n != 3 || ps.CallCount("POST", pathToken) != 2 {
			t.Fatalf("recovers=%v: %d creates, %d tokens", recovers, n, ps.CallCount("POST", pathToken))
		}
	}
}

// The order request itself must report an honest reach, so the token is cached first.
func TestReach(t *testing.T) {
	ps := server(t)
	ps.Handle("POST", prefix+pathPay, payOK)
	a, req := New(), createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	if _, err := a.CreatePayment(ctx, newConn(ps, nil), req); err != nil {
		t.Fatal(err)
	}
	testkit.CheckReach(t, a, newConn(nil, nil), req)
}

func TestValidateCredentialsAndProbe(t *testing.T) {
	for name, c := range map[string]struct {
		route     testkit.Route
		valid, up bool
	}{
		"unknown order":  {raw(400, noOrder), true, true},
		"sandbox canned": {raw(200, `{"orderId":"OMO1","state":"COMPLETED","amount":100}`), true, true},
		"refused":        {raw(403, `{"code":"KEY_NOT_CONFIGURED"}`), false, false},
		"refused 400":    {raw(400, `{"code":"KEY_NOT_CONFIGURED"}`), false, false},
		"order api down": {raw(503, ``), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			ps := server(t)
			ps.Handle("GET", pathOrder, c.route)
			a, conn := New(), newConn(ps, nil)
			if err := a.ValidateCredentials(ctx, conn); (err == nil) != c.valid {
				t.Errorf("validate: %v", err)
			}
			if err := a.Probe(ctx, conn); (err == nil) != c.up {
				t.Errorf("probe: %v", err)
			}
		})
	}
}

const upiDone = `{"transactionId":"OM1","paymentMode":"UPI_QR","timestamp":1,"amount":250000,"state":"COMPLETED",
	"splitInstruments":[{"amount":250000,"rail":{"type":"UPI","utr":"512345678901","upiTransactionId":"YBL1","vpa":"payer.secret@okbank"},
	"instrument":{"type":"ACCOUNT","maskedAccountNumber":"XXXX1234","accountType":"SAVINGS"}}]}`

func getPayment(t *testing.T, status int, body string) (sdk.PaymentObservation, error) {
	t.Helper()
	ps := server(t)
	ps.Handle("GET", pathOrder, raw(status, body))
	obs, err := New().GetPayment(ctx, newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if call := ps.Calls()[1]; call.Path != pathOrder+attemptRef+"/status" || call.Query.Encode() != "details=true&errorContext=true" {
		t.Fatalf("request %s?%s", call.Path, call.Query.Encode())
	}
	return obs, err
}

func TestGetPaymentStates(t *testing.T) {
	for name, c := range map[string]struct {
		body     string
		want     sdk.AttemptState
		captured int64
		id       string
	}{
		"on the page":            {`{"state":"PENDING","amount":250000}`, sdk.AttemptRequiresAction, 0, ""},
		"first try failed":       {`{"state":"PENDING","amount":250000,"paymentDetails":[{"transactionId":"OM0","state":"FAILED"}]}`, sdk.AttemptRequiresAction, 0, ""},
		"payment running":        {`{"state":"PENDING","amount":250000,"paymentDetails":[{"transactionId":"OM0","state":"FAILED"},{"transactionId":"OM1","state":"PENDING"}]}`, sdk.AttemptProcessing, 0, "OM1"},
		"paid, order still open": {`{"state":"PENDING","amount":250000,"paymentDetails":[` + upiDone + `]}`, sdk.AttemptProcessing, 0, "OM1"},
		"completed":              {`{"orderId":"OMO1","state":"COMPLETED","amount":250000,"paymentDetails":[{"transactionId":"OM0","state":"FAILED"},` + upiDone + `]}`, sdk.AttemptSucceeded, 250000, "OM1"},
		"amount as text":         {`{"state":"COMPLETED","amount":"250000"}`, sdk.AttemptSucceeded, 250000, ""},
		"fee paid on top":        {`{"state":"COMPLETED","amount":250000,"paymentDetails":[{"transactionId":"OM1","state":"COMPLETED","amount":255000}]}`, sdk.AttemptSucceeded, 250000, "OM1"},
		"failed":                 {`{"state":"FAILED","amount":250000,"errorCode":"TXN_FAILED"}`, sdk.AttemptFailed, 0, ""},
		"unknown state":          {`{"state":"SOMETHING_NEW","amount":250000}`, sdk.AttemptUnknown, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			obs, err := getPayment(t, 200, c.body)
			if err != nil || obs.State != c.want || obs.AmountCaptured != c.captured || obs.ProviderPaymentID != c.id || obs.NotFound {
				t.Fatalf("obs=%+v err=%v", obs, err)
			}
		})
	}
	for name, body := range map[string]string{
		"no state":            `{"amount":1}`,
		"another order":       `{"merchantOrderId":"att_other","state":"COMPLETED","amount":250000}`,
		"paid without amount": `{"state":"COMPLETED"}`,
		"broken amount":       `{"state":"COMPLETED","amount":2500.5}`,
		"negative amount":     `{"state":"COMPLETED","amount":-1}`,
	} {
		if obs, err := getPayment(t, 200, body); err == nil {
			t.Errorf("%s: accepted as %+v", name, obs)
		}
	}
}

func TestGetPaymentDetails(t *testing.T) {
	obs, err := getPayment(t, 200, `{"state":"COMPLETED","amount":250000,"paymentDetails":[`+upiDone+`,{"transactionId":"OM2","state":"COMPLETED"}]}`)
	if err != nil || obs.UTR != "512345678901" || obs.RRN != "512345678901" || len(obs.DuplicateProviderPayments) != 1 || obs.DuplicateProviderPayments[0] != "OM2" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	if v := obs.MethodDetails.PayerVPAMasked; v == "" || strings.Contains(v, "payer.secret") {
		t.Fatalf("vpa %q", v)
	}
	obs, err = getPayment(t, 200, `{"state":"COMPLETED","amount":250000,"paymentDetails":[{"transactionId":"OM1","paymentMode":"CARD","state":"COMPLETED",
		"rail":{"type":"PG","transactionId":"1","authorizationCode":"A1"},
		"instrument":{"type":"CREDIT_CARD","bankId":"HDFC","brn":"B1","arn":"ARN1","cardNetwork":"MASTER_CARD","maskedCardNumber":"411111XXXXXX4444"}}]}`)
	md := obs.MethodDetails
	if err != nil || obs.ARN != "ARN1" || obs.RRN != "B1" || md.CardNetwork != "mastercard" || md.CardLast4 != "4444" || md.CardType != "credit" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

// Only PhonePe's explicit answer means "no such order"; the core gives up on a lost create then.
func TestGetPaymentNotFound(t *testing.T) {
	for _, status := range []int{200, 400, 404} {
		if obs, err := getPayment(t, status, noOrder); err != nil || !obs.NotFound {
			t.Fatalf("http %d: obs=%+v err=%v", status, obs, err)
		}
	}
	for status, body := range map[int]string{404: `not found`, 400: `{"code":"BAD_REQUEST"}`, 500: noOrder, 401: noOrder} {
		obs, err := getPayment(t, status, body)
		if err == nil || obs.NotFound || adapterErr(t, err).Class == sdk.ErrNotFound {
			t.Errorf("http %d %s: obs=%+v err=%v", status, body, obs, err)
		}
	}
}

func TestFailureMapping(t *testing.T) {
	for _, c := range []struct {
		code, detailed string
		want           sdk.FailureCode
		raw            string
	}{
		{"INVALID_MPIN", "ZM", sdk.FailAuthenticationFailed, "ZM"},
		{"TXN_FAILED", "Z9", sdk.FailInsufficientFunds, "Z9"},
		{"REQUEST_DECLINE_BY_REQUESTEE", "ZA", sdk.FailUPICustomerDeclined, "ZA"},
		{"TXN_AUTO_FAILED", "ORDER_EXPIRED", sdk.FailExpired, "ORDER_EXPIRED"},
		{"TXN_BLOCKED", "INTERNAL_SECURITY_BLOCK_1", sdk.FailProviderConfiguration, "INTERNAL_SECURITY_BLOCK_1"},
		{"INVALID_VPA", "NEW1", sdk.FailUPIVPAInvalid, "NEW1"},
		{"NEW", "", sdk.FailUnknown, "NEW"},
		{"", "", sdk.FailUnknown, ""},
	} {
		obs, err := getPayment(t, 200, `{"state":"FAILED","amount":1,"errorCode":"`+c.code+`","detailedErrorCode":"`+c.detailed+`"}`)
		if err != nil || obs.Failure == nil || obs.Failure.Code != c.want || obs.Failure.ProviderCode != c.raw {
			t.Errorf("%s/%s: %+v %v", c.code, c.detailed, obs.Failure, err)
		}
	}
	// The codes may be given on the payment only.
	obs, err := getPayment(t, 200, `{"state":"FAILED","amount":1,"paymentDetails":[{"state":"FAILED","detailedErrorCode":"ZH"}]}`)
	if err != nil || obs.Failure.Code != sdk.FailUPIVPAInvalid {
		t.Fatalf("%+v %v", obs.Failure, err)
	}
}

func TestCreateRefund(t *testing.T) {
	ps := server(t)
	ps.Handle("POST", prefix+pathRefund, raw(200, `{"refundId":"OMR1","amount":5000,"state":"PENDING"}`))
	for range 2 {
		obs, err := New().CreateRefund(ctx, newConn(ps, nil), refundReq())
		if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "OMR1" || obs.Amount.Amount != 5000 {
			t.Fatalf("obs=%+v err=%v", obs, err)
		}
	}
	want := `{"merchantRefundId":"` + refundRef + `","originalMerchantOrderId":"` + attemptRef + `","amount":5000}`
	if c := ps.Calls(); string(c[1].Body) != want || !bytes.Equal(c[1].Body, c[3].Body) {
		t.Fatalf("body %s", c[1].Body)
	}
}

// A refund reported as rejected is sent again under a new reference, so only a sure rejection counts.
func TestCreateRefundErrors(t *testing.T) {
	for name, c := range map[string]struct {
		create, status testkit.Route
		ok, definitive bool
	}{
		"rejected":               {raw(400, `{"code":"BAD_REQUEST"}`), raw(400, `{"code":"BAD_REQUEST"}`), false, true},
		"already exists":         {raw(400, `{"code":"BAD_REQUEST"}`), raw(200, `{"merchantRefundId":"`+refundRef+`","refundId":"OMR1","amount":5000,"state":"CONFIRMED"}`), true, false},
		"rejected, lookup fails": {raw(400, `{"code":"BAD_REQUEST"}`), raw(503, ``), false, false},
		"outage":                 {raw(500, ``), nil, false, false},
		"unknown state":          {raw(200, `{"refundId":"OMR1","state":"NEW"}`), nil, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			ps := server(t)
			ps.Handle("POST", prefix+pathRefund, c.create)
			if c.status != nil {
				ps.Handle("GET", prefix+pathRefund, c.status)
			}
			obs, err := New().CreateRefund(ctx, newConn(ps, nil), refundReq())
			if c.ok {
				if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "OMR1" {
					t.Fatalf("obs=%+v err=%v", obs, err)
				}
				return
			}
			if ae := adapterErr(t, err); ae.Definitive() != c.definitive {
				t.Fatalf("%+v", ae)
			}
		})
	}
	for name, mut := range map[string]func(*sdk.CreateRefundRequest){
		"below 1 Rs": func(r *sdk.CreateRefundRequest) { r.Amount.Amount = 99 },
		"no payment": func(r *sdk.CreateRefundRequest) { r.Payment.ProviderReference = "" },
	} {
		req := refundReq()
		mut(&req)
		if _, err := New().CreateRefund(ctx, newConn(nil, nil), req); !adapterErr(t, err).Definitive() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGetRefund(t *testing.T) {
	for name, c := range map[string]struct {
		status          int
		body            string
		want            sdk.RefundState
		notFound, isErr bool
	}{
		"pending":       {200, `{"refundId":"OMR1","state":"PENDING","amount":5000}`, sdk.RefundProcessing, false, false},
		"confirmed":     {200, `{"refundId":"OMR1","state":"CONFIRMED","amount":5000}`, sdk.RefundProcessing, false, false},
		"completed":     {200, `{"refundId":"OMR1","state":"COMPLETED","amount":5000,"paymentDetails":[{"rail":{"utr":"U1"},"instrument":{"arn":"A1"}}]}`, sdk.RefundSucceeded, false, false},
		"failed":        {200, `{"refundId":"OMR1","state":"FAILED","amount":5000,"errorCode":"REFUND_FAILED","detailedErrorCode":"D1"}`, sdk.RefundFailed, false, false},
		"new state":     {200, `{"refundId":"OMR1","state":"NEW","amount":5000}`, sdk.RefundUnknown, false, false},
		"no entry":      {400, `{"code":"INVALID_MERCHANT_REFUND_ID","message":"No entry found for given merchant refund id"}`, sdk.RefundUnknown, true, false},
		"bad request":   {400, `{"code":"BAD_REQUEST","message":"Bad Request"}`, "", false, true},
		"bare 404":      {404, ``, "", false, true},
		"outage":        {503, ``, "", false, true},
		"other refund":  {200, `{"merchantRefundId":"rfd_x","state":"COMPLETED","amount":5000}`, "", false, true},
		"missing state": {200, `{}`, "", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			ps := server(t)
			ps.Handle("GET", prefix+pathRefund+"/"+refundRef+"/status", raw(c.status, c.body))
			obs, err := New().GetRefund(ctx, newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef})
			if (err != nil) != c.isErr || obs.NotFound != c.notFound || obs.State != c.want {
				t.Fatalf("obs=%+v err=%v", obs, err)
			}
			switch c.want {
			case sdk.RefundSucceeded:
				if obs.UTR != "U1" || obs.ARN != "A1" {
					t.Fatalf("%+v", obs)
				}
			case sdk.RefundFailed:
				if obs.Failure == nil || obs.Failure.ProviderCode != "D1" {
					t.Fatalf("%+v", obs.Failure)
				}
			}
		})
	}
}

func webhook(body string) sdk.WebhookInput {
	return sdk.WebhookInput{RawBody: []byte(body), ReceivedAt: t0,
		Headers: http.Header{"Authorization": {sdk.SHA256Hex("hookuser:" + testWebhookPass)}, "Content-Type": {"application/json"}}}
}

func TestVerifyWebhook(t *testing.T) {
	a, conn := New(), newConn(nil, nil)
	v, err := a.VerifyWebhook(ctx, conn, webhook(`{"event":"x"}`))
	if err != nil || v.DedupeKey == "" {
		t.Fatalf("%+v %v", v, err)
	}
	if v.Headers.Get("Authorization") != "" || v.Headers.Get("Content-Type") == "" {
		t.Fatal("the reusable Authorization value must not be stored")
	}
	for _, h := range []string{"", "x", sdk.SHA256Hex("hookuser:wrong"), sdk.SHA256Hex(testWebhookPass), "hookuser:" + testWebhookPass} {
		in := webhook(`{}`)
		in.Headers.Set("Authorization", h)
		if _, err := a.VerifyWebhook(ctx, conn, in); !errors.Is(err, sdk.ErrInvalidSignature) {
			t.Errorf("%q: %v", h, err)
		}
	}
	for _, missing := range []string{credWebhookUsername, credWebhookPassword} {
		c := testCreds()
		delete(c, missing)
		if _, err := a.VerifyWebhook(ctx, testkit.Conn(sdk.EnvTest, c, nil, nil, nil), webhook(`{}`)); !errors.Is(err, sdk.ErrMissingSecret) {
			t.Errorf("without %s: %v", missing, err)
		}
	}
}

func parse(t *testing.T, ps *testkit.ProviderServer, body string) ([]sdk.Observation, error) {
	t.Helper()
	a, conn := New(), newConn(ps, nil)
	v, err := a.VerifyWebhook(ctx, conn, webhook(body))
	if err != nil {
		t.Fatal(err)
	}
	return a.ParseWebhook(ctx, conn, v)
}

// The webhook body is not signed: whatever it says, the observation is the status API's answer.
func TestWebhookReportsWhatPhonePeConfirms(t *testing.T) {
	forged := `{"event":"checkout.order.completed","payload":{"merchantOrderId":"` + attemptRef + `","state":"COMPLETED","amount":250000,"paymentDetails":[` + upiDone + `]}}`
	for status, want := range map[string]sdk.AttemptState{
		`{"state":"PENDING","amount":250000}`:                      sdk.AttemptRequiresAction,
		`{"state":"FAILED","amount":250000}`:                       sdk.AttemptFailed,
		`{"orderId":"OMO1","state":"COMPLETED","amount":"100000"}`: sdk.AttemptSucceeded,
	} {
		ps := server(t)
		ps.Handle("GET", pathOrder+attemptRef, raw(200, status))
		obs, err := parse(t, ps, forged)
		if err != nil || len(obs) != 1 || obs[0].Payment.State != want || obs[0].PaymentRef.ProviderReference != attemptRef {
			t.Fatalf("%+v %v", obs, err)
		}
		if want == sdk.AttemptSucceeded && obs[0].Payment.AmountCaptured != 100000 {
			t.Fatalf("amount taken from the webhook: %+v", obs[0].Payment)
		}
	}
	// Nothing is reported when PhonePe cannot confirm; the core parses the delivery again.
	for _, r := range []testkit.Route{raw(503, ``), raw(400, noOrder)} {
		ps := server(t)
		ps.Handle("GET", pathOrder, r)
		if obs, err := parse(t, ps, forged); err == nil {
			t.Fatalf("unconfirmed webhook reported %+v", obs)
		}
	}
}

func TestRefundWebhook(t *testing.T) {
	ps := server(t)
	ps.Handle("GET", prefix+pathRefund+"/"+refundRef, raw(200, `{"merchantRefundId":"`+refundRef+`","originalMerchantOrderId":"`+attemptRef+`","refundId":"OMR1","state":"CONFIRMED","amount":5000}`))
	obs, err := parse(t, ps, `{"event":"pg.refund.completed","payload":{"merchantRefundId":"`+refundRef+`","state":"COMPLETED","amount":9999}}`)
	if err != nil || len(obs) != 1 || obs[0].Kind != sdk.ObsRefund || obs[0].Refund.State != sdk.RefundProcessing || obs[0].Refund.Amount.Amount != 5000 ||
		obs[0].RefundRef.ProviderReference != refundRef || obs[0].RefundRef.Payment.ProviderReference != attemptRef {
		t.Fatalf("%+v %v", obs, err)
	}
}

func TestIgnoredWebhooks(t *testing.T) {
	for _, body := range []string{``, `null`, `[]`, `{"event":"subscription.paused","payload":{}}`, `{"event":"checkout.order.completed"}`,
		`{"event":"checkout.order.completed","payload":{"merchantOrderId":"../../x"}}`, `{"event":"pg.refund.failed","payload":{"refundId":"OMR1"}}`} {
		ps := testkit.NewProviderServer(t)
		obs, err := parse(t, ps, body)
		if err != nil || len(obs) != 1 || !obs[0].Ignored || len(ps.Calls()) != 0 {
			t.Errorf("%s: %+v %v", body, obs, err)
		}
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	a := New(WithLogger(lc.Logger()))
	ps := server(t)
	ps.Handle("POST", prefix+pathPay, payOK)
	ps.Handle("GET", pathOrder, raw(200, `{"state":"FAILED","amount":1,"paymentDetails":[`+upiDone+`],"errorContext":{"description":"card 4111 1111 1111 1111 declined"}}`))
	ps.Handle("POST", prefix+pathRefund, raw(400, `{"code":"BAD_REQUEST","message":"card 4111111111111111 bad"}`))
	ps.Handle("GET", prefix+pathRefund, raw(400, `{"code":"BAD_REQUEST"}`))
	conn := newConn(ps, nil)
	if _, err := a.CreatePayment(ctx, conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard})); err != nil {
		t.Fatal(err)
	}
	obs, err := a.GetPayment(ctx, conn, sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := a.CreateRefund(ctx, conn, refundReq())
	out := lc.String()
	if !strings.Contains(out, "phonepe request") || !strings.Contains(out, "phonepe response") {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testSecret, testToken, "payer.secret", "9876543210", returnURL, "uat_v2?token")
	testkit.AssertNoSecrets(t, rerr.Error(), testSecret, testToken)
	testkit.AssertNoSecrets(t, obs.Failure.Message)
}
