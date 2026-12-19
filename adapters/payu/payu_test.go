package payu

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures in this file are synthetic, shaped after the documented PayU responses (docs
// reviewed 2026-12-19); none were recorded against a PayU account.

const (
	testKey    = "FAKEKEY"
	testSalt   = "fake_salt_DO_NOT_LEAK_7c6b5a"
	attemptRef = "att_01JD6Z8Q7M4X2NABCDEFGHJKMN"
	refundRef  = "rfd_01JD6Z8Q7M4X2NABCDEFGHJKMN"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func creds() map[string]string { return map[string]string{credKey: testKey, credSalt: testSalt} }

func newConn(ps *testkit.ProviderServer, settings map[string]string) sdk.Connection {
	var c *http.Client
	if ps != nil {
		c = ps.Client()
	}
	return testkit.Conn(sdk.EnvTest, creds(), settings, c, testkit.NewFakeClock(t0))
}

func mustCompact(t testing.TB, ref string, limit int) string {
	t.Helper()
	v, err := compactRef(ref, limit)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func createReq(m sdk.PaymentMethod) sdk.CreatePaymentRequest {
	return sdk.CreatePaymentRequest{
		OperationID: "op_1", AttemptID: attemptRef, ProviderReference: attemptRef,
		Amount: sdk.Money{Amount: 250000, Currency: "INR"}, Method: m, CaptureMethod: sdk.CaptureAutomatic,
		Customer:    &sdk.Customer{Email: "c@example.com", Phone: "9999999999", Name: "Asha Rao"},
		Description: "Order 42", ReturnURL: "https://paymesh.test/return/att", NotifyURL: "https://paymesh.test/hooks",
	}
}

// postservice dispatches fake postservice commands; it also checks the request hash.
func postservice(t *testing.T, handlers map[string]func(form url.Values) (int, any)) testkit.Route {
	return func(c testkit.Call) (int, http.Header, []byte) {
		form, _ := url.ParseQuery(string(c.Body))
		cmd := form.Get("command")
		want := sdk.SHA512Hex(testKey + "|" + cmd + "|" + form.Get("var1") + "|" + testSalt)
		if form.Get("key") != testKey || form.Get("hash") != want {
			t.Errorf("bad postservice hash/key for %s", cmd)
		}
		if strings.Contains(string(c.Body), testSalt) {
			t.Errorf("salt sent on the wire")
		}
		h, ok := handlers[cmd]
		if !ok {
			return 500, nil, []byte("no handler")
		}
		status, body := h(form)
		var b []byte
		if s, ok := body.(string); ok {
			b = []byte(s)
		} else {
			b, _ = json.Marshal(body)
		}
		return status, http.Header{"Content-Type": {"application/json"}}, b
	}
}

func serve(t *testing.T, handlers map[string]func(form url.Values) (int, any)) *testkit.ProviderServer {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/merchant/postservice.php", postservice(t, handlers))
	return ps
}

func detail(status, unmapped string, extra map[string]any) map[string]any {
	d := map[string]any{"mihpayid": "403993715521937565", "status": status, "unmappedstatus": unmapped,
		"amt": "2500.00", "transaction_amount": "2500.00", "error_code": "E000", "error_Message": "No Error",
		"field9": "Transaction Completed Successfully", "bank_ref_num": "433812345678", "mode": "UPI",
		"bankcode": "UPI", "addedon": "2026-12-04 15:30:00", "email": "c@example.com", "phone": "9999999999"}
	for k, v := range extra {
		d[k] = v
	}
	return d
}

func verifyResp(txnid string, d map[string]any) map[string]any {
	return map[string]any{"status": 1, "msg": "1 out of 1 Transactions Fetched Successfully",
		"transaction_details": map[string]any{txnid: d}}
}

func notFoundResp(txnid string) map[string]any {
	return map[string]any{"status": 0, "msg": "0 out of 1 Transactions Fetched Successfully",
		"transaction_details": map[string]any{txnid: map[string]any{"mihpayid": "Not Found", "status": "Not Found"}}}
}

func TestRegistration(t *testing.T) {
	testkit.CheckRegistration(t, New())
	m := New().Manifest()
	if m.Maturity != sdk.MaturityExperimental || New().Info().Maturity != sdk.MaturityExperimental {
		t.Fatal("maturity must be experimental")
	}
	if m.WebhookCredential() != credSalt || m.DocsReviewedAt != "2026-12-19" || m.Contract != "2.16" {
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
	if caps.Payment.SaveMethod {
		t.Fatal("PayU gives hosted checkout no token to charge later (README)")
	}
	if len(attemptRef) > caps.Payment.ProviderReferenceMaxLen {
		t.Fatal("attempt reference must fit")
	}
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); ok {
		t.Fatal("collect must be off by default")
	}
	caps, _ = New().Capabilities(context.Background(), newConn(nil, map[string]string{"upi_collect": "true"}))
	if _, ok := caps.SupportsMethod(sdk.MethodUPI, "collect"); !ok {
		t.Fatal("collect should be declared when enabled")
	}
}

func TestCompaction(t *testing.T) {
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	if len(txnid) != 23 || txnid[0] != 'A' || expandRef(txnid) != attemptRef {
		t.Fatalf("txnid %q → %q", txnid, expandRef(txnid))
	}
	tok := mustCompact(t, refundRef, refundTokenMaxLen)
	if len(tok) != 23 || tok[0] != 'R' || expandRef(tok) != refundRef || tok[1:] != txnid[1:] {
		t.Fatalf("token %q", tok)
	}
	// Boundaries: smallest and largest ULIDs.
	for _, u := range []string{"00000000000000000000000000", "7ZZZZZZZZZZZZZZZZZZZZZZZZZ"} {
		ref := "att_" + u
		c := mustCompact(t, ref, refundTokenMaxLen)
		if len(c) != 23 || expandRef(c) != ref {
			t.Fatalf("%s → %s → %s", ref, c, expandRef(c))
		}
	}
	// Short plain references pass through unchanged.
	for ref, limit := range map[string]int{"ord-123_A": 25, strings.Repeat("x", 25): 25, strings.Repeat("y", 23): 23} {
		if c := mustCompact(t, ref, limit); c != ref || expandRef(c) != ref {
			t.Fatalf("%q → %q", ref, c)
		}
	}
	bad := []struct {
		ref   string
		limit int
	}{
		{"", 25},
		{strings.Repeat("x", 26), 25},
		{"att_81JD6Z8Q7M4X2NABCDEFGHJKMN", 25}, // ULID overflows 128 bits
		{"att_01JD6Z8Q7M4X2NABCDEFGHJKMU", 25}, // U is not Crockford
		{"pay_01JD6Z8Q7M4X2NABCDEFGHJKMN", 25}, // unknown prefix
		{"has space", 25},
		{"a|b", 25},
		{txnid, 25}, // would be ambiguous with the compact encoding
	}
	for _, b := range bad {
		_, err := compactRef(b.ref, b.limit)
		if ae := sdk.AsAdapterError(err); ae == nil || ae.ReachedProvider != sdk.ReachNo {
			t.Fatalf("%q accepted (err %v)", b.ref, err)
		}
	}
	// Non-compact values are returned unchanged by expandRef.
	for _, v := range []string{"", "plain", "Azzzzzzzzzzzzzzzzzzzzzz", "B" + txnid[1:], txnid + "x"} {
		if expandRef(v) != v {
			t.Fatalf("expandRef(%q) = %q", v, expandRef(v))
		}
	}
}

func TestCompactionRandomRoundTrip(t *testing.T) {
	buf := make([]byte, 26)
	for i := 0; i < 5000; i++ {
		_, _ = rand.Read(buf)
		u := make([]byte, 26)
		u[0] = crockford[buf[0]%8]
		for j := 1; j < 26; j++ {
			u[j] = crockford[buf[j]%32]
		}
		for _, p := range []string{"att_", "rfd_"} {
			ref := p + string(u)
			c := mustCompact(t, ref, refundTokenMaxLen)
			if len(c) != 23 || !plainRefRe.MatchString(c) || expandRef(c) != ref {
				t.Fatalf("%s → %s → %s", ref, c, expandRef(c))
			}
		}
	}
}

func formHash(f map[string]string) string {
	return sdk.SHA512Hex(strings.Join([]string{f["key"], f["txnid"], f["amount"], f["productinfo"], f["firstname"], f["email"],
		f["udf1"], f["udf2"], f["udf3"], f["udf4"], f["udf5"], "", "", "", "", "", testSalt}, "|"))
}

func TestCreatePaymentForm(t *testing.T) {
	methods := []sdk.PaymentMethod{
		{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}},
		{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "qr"}},
		{Type: sdk.MethodCard},
		{Type: sdk.MethodNetbanking, Netbanking: &sdk.NetbankingMethod{BankCode: "HDFC"}},
		{Type: sdk.MethodWallet, Wallet: &sdk.WalletMethod{Provider: "mobikwik"}},
		{Type: sdk.MethodEMI},
	}
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	for _, m := range methods {
		t.Run(string(m.Type)+"/"+m.Flow(), func(t *testing.T) {
			ps := serve(t, map[string]func(url.Values) (int, any){
				"verify_payment": func(f url.Values) (int, any) {
					if f.Get("var1") != txnid {
						t.Errorf("verify var1 = %q", f.Get("var1"))
					}
					return 200, notFoundResp(txnid)
				},
			})
			obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(m))
			if err != nil {
				t.Fatal(err)
			}
			if obs.State != sdk.AttemptRequiresAction || obs.Source != sdk.SourceSyncResponse {
				t.Fatalf("obs = %+v", obs)
			}
			na := obs.NextAction
			if na == nil || na.Type != sdk.NextActionRedirect || na.Redirect.Method != "POST" || na.Redirect.URL != paymentURLTest {
				t.Fatalf("next action = %+v", na)
			}
			f := na.Redirect.FormFields
			want := map[string]string{"key": testKey, "txnid": txnid, "amount": "2500.00", "productinfo": "Order 42",
				"firstname": "Asha", "lastname": "Rao", "email": "c@example.com", "phone": "9999999999", "udf1": attemptRef,
				"surl": "https://paymesh.test/return/att", "furl": "https://paymesh.test/return/att",
				"enforce_paymethod": enforcePayMethods[m.Type]}
			for k, v := range want {
				if f[k] != v {
					t.Fatalf("field %s = %q, want %q", k, f[k], v)
				}
			}
			if f["hash"] != formHash(f) {
				t.Fatal("request hash mismatch")
			}
			b, _ := json.Marshal(na)
			if strings.Contains(string(b), testSalt) {
				t.Fatal("next action leaks the salt")
			}
			if ps.CallCount("POST", "/merchant/postservice.php") != 1 {
				t.Fatal("expected one preflight call")
			}
		})
	}
}

func TestCreatePaymentSanitizesHashedFields(t *testing.T) {
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	req.Description = "Pay|ment\n\x00 for shoes"
	req.Customer = &sdk.Customer{Email: "c@example.com", Phone: "+91 99999 99999"}
	obs, err := New().CreatePayment(context.Background(), newConn(nil, map[string]string{"preflight_verify": "false"}), req)
	if err != nil {
		t.Fatal(err)
	}
	f := obs.NextAction.Redirect.FormFields
	for k, v := range f {
		if strings.ContainsAny(v, "|\n\x00") && k != "enforce_paymethod" {
			t.Fatalf("field %s = %q not sanitized", k, v)
		}
	}
	if f["firstname"] != "Customer" || f["productinfo"] != "Payment for shoes" || f["hash"] != formHash(f) {
		t.Fatalf("fields = %v", f)
	}
	if f["phone"] != "9999999999" {
		t.Fatalf("phone = %q", f["phone"])
	}
}

func TestCreatePaymentPreflight(t *testing.T) {
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	ps := serve(t, map[string]func(url.Values) (int, any){
		"verify_payment": func(url.Values) (int, any) { return 200, verifyResp(txnid, detail("success", "captured", nil)) },
	})
	obs, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodUPI}))
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.NextAction != nil || obs.Source != sdk.SourceSyncResponse ||
		obs.ProviderPaymentID != "403993715521937565" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	// Disabled: no HTTP call at all.
	ps2 := testkit.NewProviderServer(t)
	obs, err = New().CreatePayment(context.Background(), newConn(ps2, map[string]string{"preflight_verify": "false"}), createReq(sdk.PaymentMethod{Type: sdk.MethodUPI}))
	if err != nil || obs.NextAction == nil || len(ps2.Calls()) != 0 {
		t.Fatalf("obs=%+v err=%v calls=%d", obs, err, len(ps2.Calls()))
	}
}

func TestCreatePaymentValidation(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	cases := map[string]func(*sdk.CreatePaymentRequest){
		"bad reference":    func(r *sdk.CreatePaymentRequest) { r.ProviderReference = strings.Repeat("x", 31) },
		"zero amount":      func(r *sdk.CreatePaymentRequest) { r.Amount.Amount = 0 },
		"non-INR currency": func(r *sdk.CreatePaymentRequest) { r.Amount.Currency = "USD" },
		"no customer":      func(r *sdk.CreatePaymentRequest) { r.Customer = nil },
		"no phone":         func(r *sdk.CreatePaymentRequest) { r.Customer.Phone = "" },
		// Cutting or cleaning an address would send the receipt to somebody else.
		"email too long":       func(r *sdk.CreatePaymentRequest) { r.Customer.Email = strings.Repeat("x", 40) + "@example.com" },
		"email with separator": func(r *sdk.CreatePaymentRequest) { r.Customer.Email = "c|x@example.com" },
		"cardless without zip": func(r *sdk.CreatePaymentRequest) {
			r.Method = sdk.PaymentMethod{Type: sdk.MethodEMI, EMI: &sdk.EMIMethod{Kind: "cardless"}}
		},
		"no return url": func(r *sdk.CreatePaymentRequest) { r.ReturnURL = "" },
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
	// default_email setting fills a missing customer email.
	req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
	req.Customer = nil
	obs, err := New().CreatePayment(context.Background(), newConn(nil, map[string]string{"preflight_verify": "false", "default_email": "ops@merchant.test", "default_phone": "8888888888"}), req)
	if err != nil || obs.NextAction.Redirect.FormFields["phone"] != "8888888888" || obs.NextAction.Redirect.FormFields["email"] != "ops@merchant.test" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestLiveURLs(t *testing.T) {
	conn := testkit.Conn(sdk.EnvLive, creds(), map[string]string{"preflight_verify": "false"}, nil, nil)
	obs, err := New().CreatePayment(context.Background(), conn, createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if err != nil || obs.NextAction.Redirect.URL != paymentURLLive {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	m := New().Manifest()
	u, _ := url.Parse(postserviceURL(sdk.EnvLive))
	if !sdk.HostAllowed(u.Hostname(), m.EgressHosts[sdk.EnvLive]) {
		t.Fatal("live postservice host not in egress list")
	}
	u, _ = url.Parse(postserviceURL(sdk.EnvTest))
	if !sdk.HostAllowed(u.Hostname(), m.EgressHosts[sdk.EnvTest]) {
		t.Fatal("test postservice host not in egress list")
	}
}

func TestReach(t *testing.T) {
	testkit.CheckReach(t, New(), newConn(nil, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
}

func TestStatusMapTotality(t *testing.T) {
	for _, s := range documentedUnmappedStatuses {
		if _, ok := unmappedStatusMap.Lookup(s); !ok {
			t.Fatalf("unmappedstatus %q unmapped", s)
		}
	}
	for _, s := range documentedMappedStatuses {
		if _, ok := mappedStatusMap.Lookup(s); !ok {
			t.Fatalf("status %q unmapped", s)
		}
	}
	for _, s := range documentedRefundStatuses {
		if _, ok := refundStatusMap.Lookup(strings.ToLower(s)); !ok {
			t.Fatalf("refund status %q unmapped", s)
		}
	}
	for _, s := range documentedUnmappedStatuses {
		if _, ok := mappedStatusMap.Lookup(unmappedToMapped[s]); !ok {
			t.Fatalf("unmappedstatus %q has no mapped status", s)
		}
	}
	if len(unmappedStatusMap) != len(documentedUnmappedStatuses) || len(mappedStatusMap) != len(documentedMappedStatuses) ||
		len(unmappedToMapped) != len(documentedUnmappedStatuses) {
		t.Fatal("status tables changed: update the documented lists and README")
	}
	for k, o := range unmappedStatusMap {
		if o.Fail != "" && !o.Fail.Known() {
			t.Fatalf("%s maps to unknown failure %q", k, o.Fail)
		}
	}
}

func TestErrorMap(t *testing.T) {
	for c, code := range errorMap {
		if !code.Known() || code == sdk.FailUnknown {
			t.Fatalf("code %q maps to %q", c, code)
		}
	}
}

func TestGetPaymentStatusMapping(t *testing.T) {
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	run := func(t *testing.T, d map[string]any) sdk.PaymentObservation {
		t.Helper()
		ps := serve(t, map[string]func(url.Values) (int, any){
			"verify_payment": func(url.Values) (int, any) { return 200, verifyResp(txnid, d) },
		})
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil {
			t.Fatal(err)
		}
		return obs
	}
	mapped := map[string]string{"captured": "success", "auth": "success", "userCancelled": "failure", "bounced": "failure",
		"dropped": "failure", "failed": "failure", "autoRefund": "failure", "initiated": "pending", "in progress": "pending", "pending": "pending"}
	for _, u := range documentedUnmappedStatuses {
		t.Run(u, func(t *testing.T) {
			obs := run(t, detail(mapped[u], u, map[string]any{"error_code": "E706", "error_Message": "Insufficient funds"}))
			want := unmappedStatusMap[u]
			if obs.State != want.State || obs.Source != sdk.SourceStatusInquiry || obs.ProviderPaymentID != "403993715521937565" {
				t.Fatalf("obs = %+v", obs)
			}
			if want.State == sdk.AttemptFailed {
				wantCode := want.Fail
				if wantCode == "" {
					wantCode = sdk.FailInsufficientFunds
				}
				if obs.Failure == nil || obs.Failure.Code != wantCode {
					t.Fatalf("failure = %+v", obs.Failure)
				}
			}
			if want.State == sdk.AttemptSucceeded && (obs.AmountCaptured != 250000 || obs.RRN != "433812345678" || obs.UTR != "433812345678") {
				t.Fatalf("succeeded obs = %+v", obs)
			}
		})
	}
	for _, s := range documentedMappedStatuses {
		obs := run(t, detail(s, "", nil))
		if obs.State != mappedStatusMap[s].State {
			t.Fatalf("status %s → %s", s, obs.State)
		}
	}
	if obs := run(t, detail("Success", "CAPTURED", map[string]any{"mode": "CC"})); obs.State != sdk.AttemptSucceeded || obs.MethodDetails.CardType != "credit" {
		t.Fatalf("case-insensitive: %+v", obs)
	}
	if obs := run(t, detail("weird", "brand_new", nil)); obs.State != sdk.AttemptUnknown {
		t.Fatalf("undocumented → %s", obs.State)
	}
	// Numeric amounts must be parsed exactly, without floats.
	if obs := run(t, detail("success", "captured", map[string]any{"transaction_amount": json.Number("2500.10")})); obs.AmountCaptured != 250010 {
		t.Fatalf("amount = %d", obs.AmountCaptured)
	}
	// With a PayU offer `amt` is the discounted amount; the order was still paid in full.
	if obs := run(t, detail("success", "captured", map[string]any{"amt": "2400.00"})); obs.AmountCaptured != 250000 {
		t.Fatalf("discounted amount = %d", obs.AmountCaptured)
	}
	if obs := run(t, detail("success", "captured", map[string]any{"amt": "2400.00", "transaction_amount": nil})); obs.AmountCaptured != 240000 {
		t.Fatalf("amount without transaction_amount = %d", obs.AmountCaptured)
	}
	md := run(t, detail("success", "captured", map[string]any{"mode": "DC", "card_type": "MAST", "card_no": "512345XXXXXX2346"})).MethodDetails
	if md.CardType != "debit" || md.CardBrand != "mastercard" || md.CardLast4 != "2346" {
		t.Fatalf("method details = %+v", md)
	}
}

func TestGetPaymentFailureMapping(t *testing.T) {
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	cases := map[string]sdk.FailureCode{
		"E308": sdk.FailProcessingError, "E500": sdk.FailAuthenticationFailed, "E706": sdk.FailInsufficientFunds,
		"E756": sdk.FailCardDeclined, "E311": sdk.FailExpiredCard, "E347": sdk.FailProviderConfiguration,
		"E4168": sdk.FailUPICustomerDeclined, "E999": sdk.FailUnknown, "E000": sdk.FailUnknown,
	}
	for code, want := range cases {
		ps := serve(t, map[string]func(url.Values) (int, any){
			"verify_payment": func(url.Values) (int, any) {
				return 200, verifyResp(txnid, detail("failure", "failed", map[string]any{"error_code": code, "error_Message": "card 4111 1111 1111 1111 failed"}))
			},
		})
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
		if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != want {
			t.Fatalf("%s: %+v err=%v", code, obs.Failure, err)
		}
		if sdk.ContainsPAN(obs.Failure.Message) {
			t.Fatal("PAN in failure message")
		}
	}
}

func TestGetPaymentNotFoundAndErrors(t *testing.T) {
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	ps := serve(t, map[string]func(url.Values) (int, any){
		"verify_payment": func(url.Values) (int, any) { return 200, notFoundResp(txnid) },
	})
	obs, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil || !obs.NotFound || obs.State != sdk.AttemptUnknown {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	cases := []struct {
		name     string
		status   int
		body     any
		hdr      http.Header
		class    sdk.ErrorClass
		reach    sdk.Reach
		definite bool
		code     string
	}{
		{"http 500", 500, "oops", nil, sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, ""},
		{"http 401", 401, "denied", nil, sdk.ErrAuthentication, sdk.ReachYes, true, ""},
		{"http 429", 429, "slow down", http.Header{"Retry-After": {"3"}}, sdk.ErrRateLimited, sdk.ReachYes, true, ""},
		{"unparseable 2xx", 200, "<html>maintenance</html>", nil, sdk.ErrProtocol, sdk.ReachMaybe, false, ""},
		{"status 0 hash", 200, map[string]any{"status": 0, "msg": "Invalid Hash."}, nil, sdk.ErrAuthentication, sdk.ReachYes, true, "invalid_credentials"},
		{"status 0 other", 200, map[string]any{"status": 0, "msg": "Parameter missing"}, nil, sdk.ErrBadRequest, sdk.ReachYes, true, "status_0"},
		{"status 1 without details", 200, map[string]any{"status": 1, "msg": "ok"}, nil, sdk.ErrProtocol, sdk.ReachMaybe, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/merchant/postservice.php", func(testkit.Call) (int, http.Header, []byte) {
				var b []byte
				if s, ok := c.body.(string); ok {
					b = []byte(s)
				} else {
					b, _ = json.Marshal(c.body)
				}
				return c.status, c.hdr, b
			})
			_, err := New().GetPayment(context.Background(), newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef})
			ae := sdk.AsAdapterError(err)
			if ae == nil || ae.Class != c.class || ae.ReachedProvider != c.reach || ae.Definitive() != c.definite || ae.ProviderCode != c.code {
				t.Fatalf("got %+v", ae)
			}
			if c.status == 429 && ae.RetryAfter != 3*time.Second {
				t.Fatalf("retry after = %v", ae.RetryAfter)
			}
			if strings.Contains(err.Error(), testSalt) {
				t.Fatal("salt in error")
			}
		})
	}
}

func TestValidateCredentials(t *testing.T) {
	ps := serve(t, map[string]func(url.Values) (int, any){
		"verify_payment": func(f url.Values) (int, any) { return 200, notFoundResp(f.Get("var1")) },
	})
	if err := New().ValidateCredentials(context.Background(), newConn(ps, nil)); err != nil {
		t.Fatal(err)
	}
	bad := serve(t, map[string]func(url.Values) (int, any){
		"verify_payment": func(url.Values) (int, any) { return 200, map[string]any{"status": 0, "msg": "Invalid key"} },
	})
	err := New().ValidateCredentials(context.Background(), newConn(bad, nil))
	if ae := sdk.AsAdapterError(err); ae == nil || ae.Class != sdk.ErrAuthentication {
		t.Fatalf("err = %v", err)
	}
	conn := testkit.Conn(sdk.EnvTest, map[string]string{credKey: testKey}, nil, ps.Client(), nil)
	if ae := sdk.AsAdapterError(New().ValidateCredentials(context.Background(), conn)); ae == nil || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("missing salt: %v", ae)
	}
}

func TestCreateRefund(t *testing.T) {
	token := mustCompact(t, refundRef, refundTokenMaxLen)
	ps := serve(t, map[string]func(url.Values) (int, any){
		"cancel_refund_transaction": func(f url.Values) (int, any) {
			if f.Get("var1") != "403993715521937565" || f.Get("var2") != token || f.Get("var3") != "1000.00" {
				t.Errorf("refund vars = %v", f)
			}
			return 200, map[string]any{"status": 1, "msg": "Refund Request Queued", "request_id": 131278422,
				"bank_ref_num": "x", "mihpayid": "403993715521937565"}
		},
	})
	obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{
		ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "403993715521937565"},
		Amount: sdk.Money{Amount: 100000, Currency: "INR"}})
	if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "131278422" || obs.Amount.Amount != 100000 {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	// error_code 102 is success even with status 0; txn_update_id for auth cancellations.
	ps2 := serve(t, map[string]func(url.Values) (int, any){
		"cancel_refund_transaction": func(url.Values) (int, any) {
			return 200, map[string]any{"status": 0, "msg": "Cancel Request Queued", "txn_update_id": "77", "error_code": 102}
		},
	})
	obs, err = New().CreateRefund(context.Background(), newConn(ps2, nil), sdk.CreateRefundRequest{
		ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "1"}, Amount: sdk.Money{Amount: 100, Currency: "INR"}})
	if err != nil || obs.ProviderRefundID != "77" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
}

func TestCreateRefundResolvesPayment(t *testing.T) {
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	mapped, status := "success", "captured"
	ps := serve(t, map[string]func(url.Values) (int, any){
		"verify_payment": func(url.Values) (int, any) { return 200, verifyResp(txnid, detail(mapped, status, nil)) },
		"cancel_refund_transaction": func(f url.Values) (int, any) {
			// The id comes from verify_payment (server to server), never from a callback.
			if f.Get("var1") != "403993715521937565" {
				t.Errorf("refund var1 = %q", f.Get("var1"))
			}
			return 200, map[string]any{"status": 1, "msg": "Refund Request Queued", "request_id": "9"}
		},
	})
	req := sdk.CreateRefundRequest{ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderReference: attemptRef},
		Amount: sdk.Money{Amount: 100, Currency: "INR"}}
	if obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), req); err != nil || obs.ProviderRefundID != "9" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	mapped, status = "pending", "pending"
	_, err := New().CreateRefund(context.Background(), newConn(ps, nil), req)
	if ae := sdk.AsAdapterError(err); ae == nil || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("refund of pending payment: %v", err)
	}
}

func TestCreateRefundRejections(t *testing.T) {
	cases := []struct {
		msg, errorCode string
		code           string
		definite       bool
	}{
		{"token is empty", "", "token_empty", true},
		{"amount is empty", "", "amount_empty", true},
		{"transaction not exists", "", "transaction_not_exists", true},
		{"Refund FAILURE - Invalid amount", "105", "105", true},
		{"Partial refunds not allowed", "128", "128", true},
		// A refund may exist: only the refund status can tell.
		{"token already used or request pending", "", "status_0", false},
		{"Refund request failed", "", "status_0", false},
		{"Something new", "", "status_0", false},
		{"Token already exists.", "106", "106", false},
		{"Request is already logged", "109", "109", false},
		{"Refund could not be initiated due to some internal error", "231", "231", false},
		{"Some Exception Occurred.", "500", "500", false},
		{"brand new code", "999", "999", false},
	}
	for _, c := range cases {
		ps := serve(t, map[string]func(url.Values) (int, any){
			"cancel_refund_transaction": func(url.Values) (int, any) {
				return 200, map[string]any{"status": 0, "msg": c.msg, "mihpayid": "1", "error_code": c.errorCode}
			},
		})
		_, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{
			ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "1"}, Amount: sdk.Money{Amount: 100, Currency: "INR"}})
		ae := sdk.AsAdapterError(err)
		if ae == nil || ae.ProviderCode != c.code || ae.Definitive() != c.definite || ae.Class != sdk.ErrBadRequest {
			t.Fatalf("%s: %+v", c.msg, ae)
		}
	}
}

func actionStatus(key string, entries ...map[string]any) map[string]any {
	inner := map[string]any{}
	for _, e := range entries {
		inner[e["request_id"].(string)] = e
	}
	return map[string]any{"status": 1, "msg": "1 out of 1 Transactions Fetched Successfully",
		"transaction_details": map[string]any{key: inner}}
}

func refundEntry(reqID, token, status string) map[string]any {
	return map[string]any{"mihpayid": "403993715521937565", "bank_ref_num": "527013524405", "request_id": reqID,
		"amt": "10.00", "mode": "CC", "action": "refund", "token": token, "status": status,
		"bank_arn": "ARN1", "UTR_no": nil, "refund_mode": "Back to Source"}
}

func TestGetRefund(t *testing.T) {
	token := mustCompact(t, refundRef, refundTokenMaxLen)
	for _, s := range documentedRefundStatuses {
		ps := serve(t, map[string]func(url.Values) (int, any){
			"check_action_status": func(f url.Values) (int, any) {
				return 200, actionStatus(f.Get("var1"), refundEntry("131278422", token, s))
			},
		})
		obs, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderRefundID: "131278422",
			Payment: sdk.PaymentRef{ProviderPaymentID: "403993715521937565"}})
		want := refundStatusMap[strings.ToLower(s)]
		if err != nil || obs.State != want || obs.Amount.Amount != 1000 || obs.ARN != "ARN1" || obs.Source != sdk.SourceStatusInquiry {
			t.Fatalf("%s: obs=%+v err=%v", s, obs, err)
		}
		if want == sdk.RefundFailed && obs.Failure == nil {
			t.Fatal("failed refund without failure")
		}
	}
	// Lost create response: find by token among the payment's refunds.
	ps := serve(t, map[string]func(url.Values) (int, any){
		"check_action_status": func(f url.Values) (int, any) {
			if f.Get("var2") != "payuid" {
				t.Errorf("var2 = %q", f.Get("var2"))
			}
			capture := refundEntry("0", "", "SUCCESS")
			capture["action"] = "capture"
			return 200, actionStatus(f.Get("var1"), capture, refundEntry("1", "othertoken", "success"), refundEntry("2", token, "queued"))
		},
	})
	ref := sdk.RefundRef{ProviderReference: refundRef, Payment: sdk.PaymentRef{ProviderPaymentID: "403993715521937565"}}
	obs, err := New().GetRefund(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.ProviderRefundID != "2" || obs.State != sdk.RefundProcessing {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	// Not found only on an answer about this payment; anything else must not fail the refund.
	for name, c := range map[string]struct {
		body     map[string]any
		notFound bool
	}{
		"other refunds only": {actionStatus("403993715521937565", refundEntry("1", "othertoken", "success")), true},
		"no action": {map[string]any{"status": 0, "msg": "0 out of 1 Transactions Fetched Successfully",
			"transaction_details": map[string]any{"403993715521937565": "No action status found"}}, true},
		"parameter missing":  {map[string]any{"status": 0, "msg": "Parameter missing"}, false},
		"invalid hash":       {map[string]any{"status": 0, "msg": "Invalid Hash."}, false},
		"success, no detail": {map[string]any{"status": 1, "msg": "ok"}, false},
	} {
		ps := serve(t, map[string]func(url.Values) (int, any){
			"check_action_status": func(url.Values) (int, any) { return 200, c.body },
		})
		obs, err := New().GetRefund(context.Background(), newConn(ps, nil), ref)
		if obs.NotFound != c.notFound || (err == nil) != c.notFound {
			t.Fatalf("%s: obs=%+v err=%v", name, obs, err)
		}
	}
}

// ---- webhooks ----

func callbackFieldsFor(status, unmapped string) map[string]string {
	txnid, _ := compactRef(attemptRef, txnidMaxLen)
	f := map[string]string{"key": testKey, "txnid": txnid, "amount": "2500.00", "productinfo": "Order 42",
		"firstname": "Asha", "email": "c@example.com", "status": status, "udf1": attemptRef,
		"unmappedstatus": unmapped, "mihpayid": "403993715521937565", "mode": "UPI", "bank_ref_num": "433812345678",
		"error": "E000", "error_Message": "No Error", "phone": "9999999999"}
	f["hash"] = reverseHashes(f, testSalt)[0]
	return f
}

// formBody encodes hashed fields first so the tamper check's first 65 bytes hit them.
func formBody(f map[string]string) []byte {
	order := []string{"status", "txnid", "amount", "key", "productinfo", "firstname", "email", "udf1", "hash",
		"additional_charges", "additionalCharges", "splitInfo", "unmappedstatus", "mihpayid", "mode", "bank_ref_num", "error", "error_Message", "phone"}
	var parts []string
	for _, k := range order {
		if v, ok := f[k]; ok {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	return []byte(strings.Join(parts, "&"))
}

func webhookInput(body []byte) sdk.WebhookInput {
	return sdk.WebhookInput{RawBody: body, ReceivedAt: t0,
		Headers: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}}
}

func TestWebhookTamper(t *testing.T) {
	c := creds()
	c[credSalt] = "another_salt"
	wrong := testkit.Conn(sdk.EnvTest, c, nil, nil, nil)
	testkit.CheckWebhookTamper(t, New(), newConn(nil, nil), webhookInput(formBody(callbackFieldsFor("success", "captured"))), wrong)
}

func TestWebhookVerifyVariants(t *testing.T) {
	a := New()
	conn := newConn(nil, nil)
	// JSON body.
	f := callbackFieldsFor("success", "captured")
	jb, _ := json.Marshal(f)
	if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(jb)); err != nil {
		t.Fatalf("json body: %v", err)
	}
	// Convenience fee and split settlement variants, spelled out from PayU's documentation.
	tail := "||||||||||" + attemptRef + "|c@example.com|Asha|Order 42|2500.00|" + f["txnid"] + "|" + testKey
	split := `{"splitStatus":"splitNotReceived","splitSegments":[]}`
	for name, c := range map[string]struct{ charges, split, signed string }{
		"plain":                      {"", "", testSalt + "|success" + tail},
		"additionalCharges":          {"additionalCharges", "", "15.00|" + testSalt + "|success" + tail},
		"additional_charges":         {"additional_charges", "", "15.00|" + testSalt + "|success" + tail},
		"charges, not in the hash":   {"additionalCharges", "", testSalt + "|success" + tail},
		"splitInfo":                  {"", split, testSalt + "|success|" + split + tail},
		"splitInfo, not in the hash": {"", split, testSalt + "|success" + tail},
		"charges and splitInfo":      {"additionalCharges", split, "15.00|" + testSalt + "|success|" + split + tail},
	} {
		f := callbackFieldsFor("success", "captured")
		if c.charges != "" {
			f[c.charges] = "15.00"
		}
		if c.split != "" {
			f["splitInfo"] = c.split
		}
		f["hash"] = sdk.SHA512Hex(c.signed)
		v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f)))
		if err != nil || v.DedupeKey != sdk.DedupeHash(Code, f["hash"]) {
			t.Fatalf("%s: %v", name, err)
		}
		f["hash"] = `{"v1":"` + sdk.SHA512Hex("other") + `","v2":"` + f["hash"] + `"}`
		if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f))); err != nil {
			t.Fatalf("%s, two salts: %v", name, err)
		}
	}
	// A separator in a signed field would let fields shift into each other.
	f = callbackFieldsFor("success", "captured")
	f["udf1"], f["email"] = attemptRef+"|c@example.com", "Asha"
	f["firstname"], f["productinfo"], f["amount"], f["txnid"] = "Order 42", "2500.00", f["txnid"], testKey
	if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f))); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("separator in a signed field: %v", err)
	}
	// Upper-case hash is accepted.
	f = callbackFieldsFor("failure", "failed")
	f["hash"] = strings.ToUpper(f["hash"])
	if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f))); err != nil {
		t.Fatalf("upper-case hash: %v", err)
	}
	// Another merchant key (even with a valid hash for it) is rejected.
	f = callbackFieldsFor("success", "captured")
	f["key"] = "OTHERKEY"
	f["hash"] = reverseHashes(f, testSalt)[0]
	if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f))); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("wrong key: %v", err)
	}
	// Missing hash / status / txnid, garbage body.
	for _, drop := range []string{"hash", "status", "txnid"} {
		f = callbackFieldsFor("success", "captured")
		delete(f, drop)
		if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f))); !errors.Is(err, sdk.ErrInvalidSignature) {
			t.Fatalf("missing %s: %v", drop, err)
		}
	}
	if _, err := a.VerifyWebhook(context.Background(), conn, webhookInput([]byte("%zz&&="))); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("garbage: %v", err)
	}
	noSalt := testkit.Conn(sdk.EnvTest, map[string]string{credKey: testKey}, nil, nil, nil)
	if _, err := a.VerifyWebhook(context.Background(), noSalt, webhookInput(formBody(callbackFieldsFor("success", "captured")))); !errors.Is(err, sdk.ErrMissingSecret) {
		t.Fatalf("missing salt: %v", err)
	}
	// Dedupe key differs per status for the same transaction.
	v1, _ := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(callbackFieldsFor("success", "captured"))))
	v2, _ := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(callbackFieldsFor("failure", "failed"))))
	if v1.DedupeKey == "" || v1.DedupeKey == v2.DedupeKey {
		t.Fatal("dedupe keys must be non-empty and differ per status")
	}
}

// A callback is signed only over the reverse hash fields, and the payer's browser holds a
// valid one (surl/furl). Changing unsigned fields (mihpayid, bank_ref_num, mode, ...) must
// neither produce a new dedupe key nor reach the provider ids PayMesh refunds against.
func TestWebhookUnsignedFieldsIgnored(t *testing.T) {
	a := New()
	conn := newConn(nil, nil)
	genuine := callbackFieldsFor("success", "captured")
	v1, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(genuine)))
	if err != nil {
		t.Fatal(err)
	}
	forged := callbackFieldsFor("success", "captured")
	forged["mihpayid"], forged["bank_ref_num"], forged["mode"] = "999999999999999999", "000000000000", "CC"
	v2, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(forged)))
	if err != nil {
		t.Fatal(err)
	}
	if v1.DedupeKey != v2.DedupeKey {
		t.Fatal("unsigned fields changed the dedupe key")
	}
	if v1.DedupeKey != sdk.DedupeHash(Code, reverseHashes(genuine, testSalt)[0]) {
		t.Fatalf("dedupe key %q is not derived from the reverse hash", v1.DedupeKey)
	}
	// Signed fields still separate events.
	other := callbackFieldsFor("success", "captured")
	other["amount"] = "2600.00"
	other["hash"] = reverseHashes(other, testSalt)[0]
	if v3, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(other))); err != nil || v3.DedupeKey == v1.DedupeKey {
		t.Fatalf("a different signed amount shares the key: %v", err)
	}
	obs, err := a.ParseWebhook(context.Background(), conn, v2)
	if err != nil || len(obs) != 1 || obs[0].Payment == nil {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	if p := obs[0].Payment; p.State != sdk.AttemptSucceeded || p.ProviderPaymentID != "" || p.RRN != "" || p.UTR != "" ||
		obs[0].PaymentRef.ProviderPaymentID != "" || obs[0].PaymentRef.ProviderReference != attemptRef {
		t.Fatalf("callback ids reached the observation: %+v %+v", p, obs[0].PaymentRef)
	}
}

func TestParseWebhook(t *testing.T) {
	a := New()
	conn := newConn(nil, nil)
	cases := map[[2]string]sdk.AttemptState{
		{"success", "captured"}:      sdk.AttemptSucceeded,
		{"failure", "failed"}:        sdk.AttemptFailed,
		{"failure", "userCancelled"}: sdk.AttemptFailed,
		{"pending", "pending"}:       sdk.AttemptProcessing,
	}
	for k, want := range cases {
		v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(callbackFieldsFor(k[0], k[1]))))
		if err != nil {
			t.Fatal(err)
		}
		obs, err := a.ParseWebhook(context.Background(), conn, v)
		if err != nil || len(obs) != 1 {
			t.Fatalf("obs=%v err=%v", obs, err)
		}
		o := obs[0]
		if o.Ignored || o.Kind != sdk.ObsPayment || o.Payment.State != want || o.Payment.Source != sdk.SourceWebhook ||
			o.PaymentRef.ProviderReference != attemptRef || o.PaymentRef.ProviderPaymentID != "" ||
			o.Payment.ProviderPaymentID != "" || o.Payment.RRN != "" || o.Payment.UTR != "" ||
			o.PaymentRef.Amount.Amount != 250000 {
			t.Fatalf("%v: %+v %+v", k, o.Payment, o.PaymentRef)
		}
		if k[1] == "userCancelled" && o.Payment.Failure.Code != sdk.FailCancelled {
			t.Fatalf("failure = %+v", o.Payment.Failure)
		}
	}
	// Without udf1 the reference is recovered from the compacted txnid.
	f := callbackFieldsFor("success", "captured")
	f["udf1"] = ""
	f["hash"] = reverseHashes(f, testSalt)[0]
	v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f)))
	if err != nil {
		t.Fatal(err)
	}
	obs, _ := a.ParseWebhook(context.Background(), conn, v)
	if obs[0].PaymentRef.ProviderReference != attemptRef {
		t.Fatalf("ref = %q", obs[0].PaymentRef.ProviderReference)
	}
	// unmappedstatus is not covered by the reverse hash: a "captured" unmappedstatus on an
	// authenticated "failure" status must not produce a success.
	f = callbackFieldsFor("failure", "failed")
	f["unmappedstatus"] = "captured"
	v, err = a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f)))
	if err != nil {
		t.Fatal(err)
	}
	obs, _ = a.ParseWebhook(context.Background(), conn, v)
	if obs[0].Payment.State != sdk.AttemptFailed {
		t.Fatalf("forged unmappedstatus → %s", obs[0].Payment.State)
	}
	// Undocumented status → ignored, not an error.
	f = callbackFieldsFor("mystery", "mystery")
	v, _ = a.VerifyWebhook(context.Background(), conn, webhookInput(formBody(f)))
	obs, err = a.ParseWebhook(context.Background(), conn, v)
	if err != nil || len(obs) != 1 || !obs[0].Ignored {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	obs, err = a.ParseWebhook(context.Background(), conn, sdk.VerifiedWebhook{RawBody: []byte("{not json")})
	if err != nil || !obs[0].Ignored {
		t.Fatalf("garbage: %+v %v", obs, err)
	}
}

func TestMoney(t *testing.T) {
	testkit.CheckMoney(t, func(m sdk.Money) (string, error) { return sdk.FormatDecimal(m.Amount, m.Currency) })
	for amt, want := range map[int64]string{1: "0.01", 100: "1.00", 999999999: "9999999.99"} {
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		req.Amount.Amount = amt
		obs, err := New().CreatePayment(context.Background(), newConn(nil, map[string]string{"preflight_verify": "false"}), req)
		if err != nil || obs.NextAction.Redirect.FormFields["amount"] != want {
			t.Fatalf("%d → %v (%v)", amt, obs.NextAction, err)
		}
	}
	if v, err := sdk.ParseDecimal("2500.10", "INR"); err != nil || v != 250010 {
		t.Fatal(v, err)
	}
}

func TestRedaction(t *testing.T) {
	var lc testkit.LogCapture
	a := New(WithLogger(lc.Logger()))
	txnid := mustCompact(t, attemptRef, txnidMaxLen)
	ps := serve(t, map[string]func(url.Values) (int, any){
		"verify_payment": func(url.Values) (int, any) {
			return 200, verifyResp(txnid, detail("failure", "failed", map[string]any{
				"error_code": "E308", "field9": "card 4111111111111111 declined", "card_no": "4111 1111 1111 1111"}))
		},
		"cancel_refund_transaction": func(url.Values) (int, any) {
			return 200, map[string]any{"status": 0, "msg": "Refund request failed for 4111111111111111"}
		},
	})
	conn := newConn(ps, nil)
	obs, err := a.GetPayment(context.Background(), conn, sdk.PaymentRef{ProviderReference: attemptRef})
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := a.CreateRefund(context.Background(), conn, sdk.CreateRefundRequest{ProviderReference: refundRef,
		Payment: sdk.PaymentRef{ProviderPaymentID: "1"}, Amount: sdk.Money{Amount: 100, Currency: "INR"}})
	if rerr == nil {
		t.Fatal("expected refund error")
	}
	out := lc.String()
	if !strings.Contains(out, "payu response") || !strings.Contains(out, "payu request") {
		t.Fatal("expected debug logs")
	}
	testkit.AssertNoSecrets(t, out, testSalt, "c@example.com", "9999999999")
	testkit.AssertNoSecrets(t, rerr.Error(), testSalt)
	testkit.AssertNoSecrets(t, obs.Failure.Message)
}

// Billing fields are independent, unhashed and bounded; the shipping address has no PayU field.
func TestCreatePaymentBilling(t *testing.T) {
	off := map[string]string{"preflight_verify": "false"}
	form := func(b *sdk.Address) map[string]string {
		req := createReq(sdk.PaymentMethod{Type: sdk.MethodCard})
		req.BillingAddress, req.ShippingAddress = b, &sdk.Address{Line1: "Warehouse 9"}
		obs, err := New().CreatePayment(context.Background(), newConn(nil, off), req)
		if err != nil {
			t.Fatal(err)
		}
		return obs.NextAction.Redirect.FormFields
	}
	f := form(&sdk.Address{Line1: strings.Repeat("a", 120), Line2: "Tilak Nagar", City: "Mumbai", State: "Maharashtra", PostalCode: "400004", Country: "IN"})
	for k, v := range map[string]string{"address1": strings.Repeat("a", 100), "address2": "Tilak Nagar", "city": "Mumbai",
		"state": "Maharashtra", "zipcode": "400004", "country": "India"} {
		if f[k] != v {
			t.Fatalf("%s = %q", k, f[k])
		}
	}
	if f["hash"] != formHash(f) || f["hash"] != form(nil)["hash"] {
		t.Fatal("billing fields must not change the hash")
	}
	f = form(&sdk.Address{City: "Berlin", Country: "DE"})
	for _, k := range []string{"address1", "address2", "state", "zipcode", "country"} {
		if v, ok := f[k]; ok {
			t.Fatalf("%s = %q, want it left out", k, v)
		}
	}
}

func TestEMIEnforce(t *testing.T) {
	for _, c := range []struct {
		m      *sdk.EMIMethod
		rupees int64
		want   string
	}{
		{nil, 5000, "emi"},
		{&sdk.EMIMethod{Kind: "card"}, 5000, "emi"},
		{&sdk.EMIMethod{Kind: "card", BankCode: "ICIC", TenureMonths: 6}, 5000, "EMIIC6|ICICID06"},
		{&sdk.EMIMethod{Kind: "card", BankCode: "ICIC", TenureMonths: 6}, 4999, "EMIIC6"}, // debit card EMI starts at Rs. 5,000
		{&sdk.EMIMethod{Kind: "card", BankCode: "SBIN"}, 2500, "SBI03|SBI06|SBI09|SBI12"},
		{&sdk.EMIMethod{Kind: "card", BankCode: "SBIN", TenureMonths: 6}, 100, "emi"}, // below the minimum
		{&sdk.EMIMethod{Kind: "card", BankCode: "NOPE", TenureMonths: 6}, 5000, "emi"},
		{&sdk.EMIMethod{Kind: "card", TenureMonths: 48}, 50000, "EMI48|HDFCD48"},
		{&sdk.EMIMethod{Kind: "cardless", BankCode: "HDFC", TenureMonths: 6}, 5000, "HDFCCL06"},
	} {
		if got := emiEnforce(c.m, c.rupees*100); got != c.want {
			t.Fatalf("%+v at %d = %q, want %q", c.m, c.rupees, got, c.want)
		}
	}
}

// The preflight is a read: when it fails, no form was issued and another provider may be tried.
func TestPreflightFailureIsNotProcessed(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/merchant/postservice.php", testkit.Raw(503, "text/plain", []byte("down")))
	_, err := New().CreatePayment(context.Background(), newConn(ps, nil), createReq(sdk.PaymentMethod{Type: sdk.MethodCard}))
	if ae := sdk.AsAdapterError(err); ae == nil || !ae.Definitive() || ae.Class != sdk.ErrProviderUnavailable {
		t.Fatalf("err = %+v", ae)
	}
}
