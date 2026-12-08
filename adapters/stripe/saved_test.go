package stripe

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func openSession() testkit.Route {
	return testkit.JSON(200, map[string]any{"id": "cs_test_a1", "object": "checkout.session", "status": "open",
		"payment_status": "unpaid", "url": "https://checkout.stripe.com/c/pay/cs_test_a1"})
}

func stripeErr(status int, code, param string) testkit.Route {
	return testkit.JSON(status, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": code, "param": param}})
}

func savingReq(flow string) sdk.CreatePaymentRequest {
	req := cardReq(flow)
	req.SetupFutureUsage = "off_session"
	req.Customer = &sdk.Customer{ID: "cus_paymesh1", Name: "Asha Rao", Email: "asha@example.com", Phone: "+919800000000"}
	return req
}

func paths(ps *testkit.ProviderServer) []string {
	var out []string
	for _, c := range ps.Calls() {
		out = append(out, c.Method+" "+c.Path)
	}
	return out
}

func TestSaveCardSDK(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/customers", testkit.JSON(200, map[string]any{"id": "cus_S1", "object": "customer"}))
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
	for range 2 { // a resend sends the same bytes under the same keys
		if _, err := New().CreatePayment(context.Background(), newConn(ps), savingReq("sdk")); err != nil {
			t.Fatal(err)
		}
	}
	cs := ps.Calls()
	if len(cs) != 4 {
		t.Fatalf("calls %v", paths(ps))
	}
	if f := form(t, cs[0]); len(f) != 1 || f.Get("metadata[paymesh_customer]") != "cus_paymesh1" {
		t.Fatalf("the Customer must carry the PayMesh id and nothing personal: %v", f)
	}
	if f := form(t, cs[1]); f.Get("customer") != "cus_S1" || f.Get("setup_future_usage") != "off_session" {
		t.Fatalf("payment intent form %v", f)
	}
	for i := range 2 {
		if string(cs[i].Body) != string(cs[i+2].Body) || cs[i].Header.Get("Idempotency-Key") != cs[i+2].Header.Get("Idempotency-Key") {
			t.Fatalf("call %d is not repeatable", i)
		}
	}
	if k := cs[0].Header.Get("Idempotency-Key"); k == "" || k == cs[1].Header.Get("Idempotency-Key") {
		t.Fatal("the Customer needs its own idempotency key")
	}

	req := savingReq("sdk")
	req.ProviderCustomerID = "cus_known"
	if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	if f := form(t, lastCall(t, ps)); len(ps.Calls()) != 5 || f.Get("customer") != "cus_known" {
		t.Fatalf("a known Customer is reused: %v %v", paths(ps), f)
	}
}

// TestSaveCardCustomerFailure: no payment was asked for, so the core may try another provider.
func TestSaveCardCustomerFailure(t *testing.T) {
	for name, route := range map[string]testkit.Route{
		"500": testkit.JSON(500, map[string]any{}), "409": testkit.JSON(409, map[string]any{}),
		"garbage": testkit.JSON(200, map[string]any{}), "403": stripeErr(403, "", ""),
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v1/customers", route)
		_, err := New().CreatePayment(context.Background(), newConn(ps), savingReq("sdk"))
		if ae := adapterErr(t, err); !ae.Definitive() || len(ps.Calls()) != 1 {
			t.Fatalf("%s: %+v calls %v", name, ae, paths(ps))
		}
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/customers", testkit.JSON(200, map[string]any{"id": "cus_S1"}))
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(500, map[string]any{}))
	_, err := New().CreatePayment(context.Background(), newConn(ps), savingReq("sdk"))
	if ae := adapterErr(t, err); ae.Definitive() {
		t.Fatal("a failed payment call itself stays uncertain")
	}
}

func TestSaveCardHosted(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/checkout/sessions", openSession())
	req := savingReq("hosted")
	if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	f := form(t, lastCall(t, ps))
	if len(ps.Calls()) != 1 || f.Get("customer_creation") != "always" || f.Has("customer") ||
		f.Get("payment_intent_data[setup_future_usage]") != "off_session" {
		t.Fatalf("new customer: %v", f)
	}
	req.ProviderCustomerID = "cus_known"
	if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	if f = form(t, lastCall(t, ps)); f.Get("customer") != "cus_known" || f.Has("customer_creation") {
		t.Fatalf("customer and customer_creation are exclusive: %v", f)
	}
}

// TestSaveCardDeletedCustomer: a Customer deleted in the Dashboard must not block every later
// payment of that customer.
func TestSaveCardDeletedCustomer(t *testing.T) {
	for _, flow := range []string{"sdk", "hosted"} {
		ps := testkit.NewProviderServer(t)
		path, ok := "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil))
		if flow == "hosted" {
			path, ok = "/v1/checkout/sessions", openSession()
		}
		ps.Handle("POST", "/v1/customers", testkit.JSON(200, map[string]any{"id": "cus_new"}))
		ps.Handle("POST", path, func(c testkit.Call) (int, http.Header, []byte) {
			if strings.Contains(string(c.Body), "customer=cus_old") {
				return stripeErr(400, "resource_missing", "customer")(c)
			}
			return ok(c)
		})
		req := savingReq(flow)
		req.ProviderCustomerID = "cus_old"
		if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
			t.Fatalf("%s: %v", flow, err)
		}
		keys := map[string]bool{}
		for _, c := range ps.Calls() {
			keys[c.Header.Get("Idempotency-Key")] = true
		}
		if len(keys) != len(ps.Calls()) {
			t.Fatalf("%s: a changed body needs a new idempotency key", flow)
		}
	}
}

func TestChargeSavedCard(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(402, map[string]any{"error": map[string]any{
		"type": "card_error", "code": "authentication_required", "decline_code": "authentication_required",
		"payment_intent": pi("requires_payment_method", map[string]any{"last_payment_error": map[string]any{
			"type": "card_error", "code": "authentication_required", "decline_code": "authentication_required"}})}}))
	req := cardReq("token")
	req.SavedMethodToken, req.ProviderCustomerID, req.OffSession = "pm_1", "cus_S1", true
	req.ReturnURL = ""
	obs, err := New().CreatePayment(context.Background(), newConn(ps), req)
	if err != nil || obs.State != sdk.AttemptFailed || obs.Failure.Code != sdk.FailAuthenticationRequired {
		t.Fatalf("obs %+v err %v", obs, err)
	}
	f := form(t, lastCall(t, ps))
	if f.Get("customer") != "cus_S1" || f.Get("payment_method") != "pm_1" || f.Get("off_session") != "true" ||
		f.Get("confirm") != "true" || f.Has("setup_future_usage") {
		t.Fatalf("off-session form %v", f)
	}
	req.OffSession, req.ReturnURL = false, "https://paymesh.test/return/att"
	if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	if f := form(t, lastCall(t, ps)); f.Has("off_session") || f.Get("return_url") != req.ReturnURL || f.Get("customer") != "cus_S1" {
		t.Fatalf("on-session form %v", f)
	}
}

func TestSavedTokenInObservations(t *testing.T) {
	charge := func(details map[string]any) map[string]any {
		return map[string]any{"id": "ch_1", "payment_method_details": details}
	}
	card := charge(map[string]any{"type": "card", "card": map[string]any{"brand": "visa", "last4": "4242", "exp_month": 4,
		"exp_year": 2030, "country": "US", "funding": "credit"}})
	saved := func(status string, change map[string]any) map[string]any {
		m := pi(status, map[string]any{"setup_future_usage": "off_session", "payment_method": "pm_1", "customer": "cus_S1", "latest_charge": card})
		for k, v := range change {
			m[k] = v
		}
		return m
	}
	for name, tc := range map[string]struct {
		pi   map[string]any
		want bool
	}{
		"succeeded":       {saved("succeeded", nil), true},
		"authorized":      {saved("requires_capture", nil), true},
		"not paid yet":    {saved("requires_action", nil), false},
		"not saved":       {saved("succeeded", map[string]any{"setup_future_usage": nil}), false},
		"no customer":     {saved("succeeded", map[string]any{"customer": nil}), false},
		"bare charge id":  {saved("succeeded", map[string]any{"latest_charge": "ch_1"}), false},
		"not a card":      {saved("succeeded", map[string]any{"latest_charge": charge(map[string]any{"type": "link"})}), false},
		"expanded fields": {saved("succeeded", map[string]any{"customer": map[string]any{"id": "cus_S1"}, "payment_method": map[string]any{"id": "pm_1"}}), true},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/v1/payment_intents/", testkit.JSON(200, tc.pi))
		ps.Handle("GET", "/v1/checkout/sessions/", testkit.JSON(200, map[string]any{"id": "cs_1", "status": "complete",
			"payment_status": "paid", "payment_intent": tc.pi}))
		for _, ref := range []sdk.PaymentRef{{ProviderPaymentID: "pi_3Abc"}, {ProviderOrderID: "cs_1"}} {
			obs, err := New().GetPayment(context.Background(), newConn(ps), ref)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want {
				if obs.SavedMethodToken != nil {
					t.Fatalf("%s: unexpected token %+v", name, obs.SavedMethodToken)
				}
				continue
			}
			want := sdk.SavedToken{Token: "pm_1", Kind: "provider_token", ProviderCustomerID: "cus_S1",
				Display: sdk.TokenDisplay{Brand: "visa", Last4: "4242", ExpMonth: 4, ExpYear: 2030, IssuerCountry: "US", Type: "credit"}}
			if obs.SavedMethodToken == nil || *obs.SavedMethodToken != want {
				t.Fatalf("%s: token %+v", name, obs.SavedMethodToken)
			}
		}
	}
}

func TestRemoveMethod(t *testing.T) {
	const detach, get, del = "POST /v1/payment_methods/pm_1/detach", "GET /v1/payment_methods/pm_1", "DELETE /v1/customers/cus_S1"
	ok := testkit.JSON(200, map[string]any{"id": "pm_1", "customer": nil})
	missing := stripeErr(404, "resource_missing", "")
	both := sdk.SavedMethodRef{Token: "pm_1", ProviderCustomerID: "cus_S1", EraseCustomer: true}
	for name, tc := range map[string]struct {
		ref              sdk.SavedMethodRef
		detach, get, del testkit.Route
		calls            []string
		fails            bool
	}{
		"method only":      {sdk.SavedMethodRef{Token: "pm_1", ProviderCustomerID: "cus_S1"}, ok, nil, nil, []string{detach}, false},
		"method, customer": {both, ok, nil, ok, []string{detach, del}, false},
		"customer only":    {sdk.SavedMethodRef{ProviderCustomerID: "cus_S1", EraseCustomer: true}, nil, nil, ok, []string{del}, false},
		"nothing known":    {sdk.SavedMethodRef{EraseCustomer: true}, nil, nil, nil, nil, false},
		"all gone":         {both, missing, nil, missing, []string{detach, del}, false},
		"already detached": {both, stripeErr(400, "", ""), ok, ok, []string{detach, get, del}, false},
		"still attached": {both, stripeErr(400, "", ""), testkit.JSON(200, map[string]any{"id": "pm_1", "customer": "cus_S1"}), nil,
			[]string{detach, get}, true},
		"no permission": {both, stripeErr(403, "", ""), nil, nil, []string{detach}, true},
		"delete fails":  {both, ok, nil, stripeErr(500, "", ""), []string{detach, del}, true},
	} {
		ps := testkit.NewProviderServer(t)
		for path, r := range map[string]testkit.Route{detach: tc.detach, get: tc.get, del: tc.del} {
			if r != nil {
				m, p, _ := strings.Cut(path, " ")
				ps.Handle(m, p, r)
			}
		}
		err := New().RemoveMethod(context.Background(), newConn(ps), tc.ref)
		if (err != nil) != tc.fails || !slices.Equal(paths(ps), tc.calls) {
			t.Fatalf("%s: err %v calls %v", name, err, paths(ps))
		}
	}
}

func TestOptionalCardFields(t *testing.T) {
	full := &sdk.Address{Line1: "1 Main St", City: "Pune", State: "MH", PostalCode: "411001", Country: "in"}
	for name, tc := range map[string]struct {
		customer  *sdk.Customer
		ship      *sdk.Address
		statement string
		want      map[string]string
	}{
		"full": {&sdk.Customer{Name: "Asha Rao"}, full, "ORDER 42", map[string]string{"[statement_descriptor_suffix]": "ORDER 42",
			"[shipping][name]": "Asha Rao", "[shipping][address][line1]": "1 Main St", "[shipping][address][country]": "IN",
			"[shipping][address][line2]": ""}},
		"no name":            {&sdk.Customer{}, full, "", map[string]string{"[shipping][address][line1]": "", "[shipping][name]": ""}},
		"no customer":        {nil, full, "", map[string]string{"[shipping][address][line1]": ""}},
		"no line1":           {&sdk.Customer{Name: "A"}, &sdk.Address{City: "Pune"}, "", map[string]string{"[shipping][name]": "", "[shipping][address][city]": ""}},
		"bad country":        {&sdk.Customer{Name: "A"}, &sdk.Address{Line1: "x", Country: "XX"}, "", map[string]string{"[shipping][address][line1]": "x", "[shipping][address][country]": ""}},
		"digits only":        {nil, nil, "12345", map[string]string{"[statement_descriptor_suffix]": ""}},
		"refused characters": {nil, nil, "ASHA'S SHOP", map[string]string{"[statement_descriptor_suffix]": ""}},
		"not latin":          {nil, nil, "दुकान A", map[string]string{"[statement_descriptor_suffix]": ""}},
		"too long":           {nil, nil, strings.Repeat("A", 23), map[string]string{"[statement_descriptor_suffix]": ""}},
	} {
		for _, flow := range []string{"hosted", "sdk", "token"} {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/checkout/sessions", openSession())
			ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
			req := cardReq(flow)
			req.Customer, req.ShippingAddress, req.BillingAddress, req.StatementDescriptor = tc.customer, tc.ship, full, tc.statement
			if flow == "token" {
				req.SavedMethodToken = "pm_1"
			}
			if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
				t.Fatal(err)
			}
			f := form(t, lastCall(t, ps))
			for k, v := range tc.want {
				key := "payment_intent_data" + k
				if flow != "hosted" { // [shipping][name] → shipping[name]
					first, rest, _ := strings.Cut(strings.TrimPrefix(k, "["), "]")
					key = first + rest
				}
				if f.Get(key) != v {
					t.Fatalf("%s/%s: %s = %q, want %q", name, flow, key, f.Get(key), v)
				}
			}
			if f.Has("statement_descriptor") {
				t.Fatal("Stripe refuses statement_descriptor for cards")
			}
		}
	}
}

func TestAPMStatementAndManualCapture(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
	req := cardReq("")
	req.Method = sdk.PaymentMethod{Type: sdk.MethodInternationalAPM, APM: &sdk.InternationalAPM{Type: "ideal"}}
	req.Amount.Currency, req.StatementDescriptor = "EUR", "ORDER 42"
	if _, err := New().CreatePayment(context.Background(), newConn(ps), req); err != nil {
		t.Fatal(err)
	}
	if f := form(t, lastCall(t, ps)); f.Get("statement_descriptor") != "ORDER 42" || f.Has("statement_descriptor_suffix") {
		t.Fatalf("form %v", f)
	}
	req.CaptureMethod = sdk.CaptureManual
	_, err := New().CreatePayment(context.Background(), newConn(ps), req)
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || ae.ReachedProvider != sdk.ReachNo || len(ps.Calls()) != 1 {
		t.Fatalf("manual capture must be refused before sending: %+v", ae)
	}
}

// TestMethodTypesParameter: payment_method_types is gone in newer API versions.
func TestMethodTypesParameter(t *testing.T) {
	for version, want := range map[string][2]string{ // PaymentIntent, Checkout Session
		"":                  {"payment_method_types[0]", "payment_method_types[0]"},
		"2026-11-18.endive": {"allowed_payment_method_types[0]", "allowed_payment_method_types[0]"},
	} {
		for i, flow := range []string{"sdk", "hosted"} {
			ps := testkit.NewProviderServer(t)
			ps.Handle("POST", "/v1/checkout/sessions", openSession())
			ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("requires_payment_method", nil)))
			conn := newConn(ps)
			if version != "" {
				conn.Settings = map[string]string{"api_version": version}
			}
			if _, err := New().CreatePayment(context.Background(), conn, cardReq(flow)); err != nil {
				t.Fatal(err)
			}
			f := form(t, lastCall(t, ps))
			if f.Get(want[i]) != "card" || f.Has("payment_method_types[0]") == f.Has("allowed_payment_method_types[0]") {
				t.Fatalf("%s %s: %v", version, flow, f)
			}
		}
	}
}

// TestFailedDependencyIsUncertain: HTTP 424 does not prove that the payment was not made.
func TestFailedDependencyIsUncertain(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(424, map[string]any{}))
	req := cardReq("token")
	req.SavedMethodToken = "pm_1"
	_, err := New().CreatePayment(context.Background(), newConn(ps), req)
	if ae := adapterErr(t, err); ae.Definitive() || !ae.RetryableSameOp {
		t.Fatalf("%+v", ae)
	}
}

func TestNoThreeDecimalCurrencies(t *testing.T) {
	for _, c := range []string{"BHD", "JOD", "KWD", "OMR", "TND"} {
		if slices.Contains(currencies, c) {
			t.Fatalf("%s is not a documented presentment currency", c)
		}
	}
}
