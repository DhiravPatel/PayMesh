package stripe

import (
	"context"
	"slices"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

const mandateReference = "mdt_01JABCDEFGHJKMNPQRSTVWXYZ0"

func setupSession(status string, intent any) map[string]any {
	s := map[string]any{"id": "cs_test_1", "object": "checkout.session", "mode": "setup", "status": status,
		"metadata": map[string]any{metaRef: mandateReference}, "setup_intent": intent}
	if status == "open" {
		s["url"] = "https://checkout.stripe.com/c/pay/cs_test_1"
	}
	return s
}

func setupIntentJSON(status string) map[string]any {
	return map[string]any{"id": "seti_1", "object": "setup_intent", "status": status, "customer": "cus_1", "payment_method": "pm_1",
		"metadata": map[string]any{metaRef: mandateReference}}
}

func mandateReq() sdk.CreateMandateRequest {
	return sdk.CreateMandateRequest{OperationID: testOp, MandateID: mandateReference, ProviderReference: mandateReference,
		Customer: &sdk.Customer{ID: "cus_pm", Email: "a@example.com"}, Method: sdk.PaymentMethod{Type: sdk.MethodCard},
		MaxAmount: sdk.Money{Amount: 5000, Currency: "USD"}, AmountRule: "max", Frequency: "monthly", ReturnURL: "https://paymesh.test/done"}
}

func TestCreateMandate(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/customers", testkit.JSON(200, map[string]any{"id": "cus_1"}))
	ps.Handle("POST", "/v1/checkout/sessions", testkit.JSON(200, setupSession("open", nil)))
	sepa := mandateReq()
	sepa.Method = sdk.PaymentMethod{Type: sdk.MethodInternationalAPM, APM: &sdk.InternationalAPM{Type: "sepa_debit"}}
	sepa.MaxAmount.Currency = "EUR"
	for pmType, req := range map[string]sdk.CreateMandateRequest{"card": mandateReq(), "sepa_debit": sepa} {
		obs, err := New().CreateMandate(context.Background(), newConn(ps), req)
		if err != nil {
			t.Fatal(err)
		}
		if obs.State != sdk.MandateRequiresCustomerAction || obs.ProviderMandateID != "cs_test_1" || obs.ProviderCustomerID != "cus_1" ||
			obs.NextAction == nil || obs.NextAction.Redirect.URL != "https://checkout.stripe.com/c/pay/cs_test_1" {
			t.Fatalf("obs = %+v", obs)
		}
		f := form(t, lastCall(t, ps))
		if f.Get("mode") != "setup" || f.Get("payment_method_types[0]") != pmType || f.Get("customer") != "cus_1" || f.Get("success_url") != req.ReturnURL ||
			f.Get("metadata[paymesh_ref]") != mandateReference || f.Get("setup_intent_data[metadata][paymesh_ref]") != mandateReference {
			t.Fatalf("%s: form = %v", pmType, f)
		}
	}
	calls := ps.Calls()
	if a, b := calls[0].Header.Get("Idempotency-Key"), calls[1].Header.Get("Idempotency-Key"); a == "" || b == "" || a == b {
		t.Fatalf("idempotency keys %q and %q", a, b)
	}
	for name, mut := range map[string]func(*sdk.CreateMandateRequest){
		"card in INR": func(r *sdk.CreateMandateRequest) { r.MaxAmount.Currency = "INR" },
		"upi":         func(r *sdk.CreateMandateRequest) { r.Method = sdk.PaymentMethod{Type: sdk.MethodUPI} },
		"ideal": func(r *sdk.CreateMandateRequest) {
			r.Method, r.MaxAmount.Currency = sdk.PaymentMethod{Type: sdk.MethodInternationalAPM, APM: &sdk.InternationalAPM{Type: "ideal"}}, "EUR"
		},
		"no return url": func(r *sdk.CreateMandateRequest) { r.ReturnURL = "" },
	} {
		bad := mandateReq()
		mut(&bad)
		_, err := New().CreateMandate(context.Background(), newConn(nil), bad)
		if err == nil || adapterErr(t, err).ReachedProvider != sdk.ReachNo {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGetMandate(t *testing.T) {
	for name, c := range map[string]struct {
		id, path string
		status   int
		body     any
		want     sdk.MandateState
		notFound bool
	}{
		"lost set-up":      {notFound: true},
		"open":             {id: "cs_test_1", path: "/v1/checkout/sessions/cs_test_1", status: 200, body: setupSession("open", nil), want: sdk.MandateRequiresCustomerAction},
		"expired":          {id: "cs_test_1", path: "/v1/checkout/sessions/cs_test_1", status: 200, body: setupSession("expired", nil), want: sdk.MandateExpired},
		"approved":         {id: "cs_test_1", path: "/v1/checkout/sessions/cs_test_1", status: 200, body: setupSession("complete", setupIntentJSON("succeeded")), want: sdk.MandateActive},
		"still processing": {id: "cs_test_1", path: "/v1/checkout/sessions/cs_test_1", status: 200, body: setupSession("complete", setupIntentJSON("processing")), want: sdk.MandatePendingConfirmation},
		"attached":         {id: "pm_1", path: "/v1/payment_methods/pm_1", status: 200, body: map[string]any{"id": "pm_1", "customer": "cus_1"}, want: sdk.MandateActive},
		"detached":         {id: "pm_1", path: "/v1/payment_methods/pm_1", status: 200, body: map[string]any{"id": "pm_1", "customer": nil}, want: sdk.MandateRevoked},
		"another account":  {id: "pm_1", path: "/v1/payment_methods/pm_1", status: 404, body: map[string]any{"error": map[string]any{"code": "resource_missing"}}, notFound: true},
	} {
		t.Run(name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			if c.path != "" {
				ps.Handle("GET", c.path, testkit.JSON(c.status, c.body))
			}
			obs, err := New().GetMandate(context.Background(), newConn(ps), sdk.MandateRef{ProviderReference: mandateReference, ProviderMandateID: c.id})
			if err != nil || obs.State != c.want || obs.NotFound != c.notFound {
				t.Fatalf("%+v %v", obs, err)
			}
			if name == "approved" && (obs.ProviderMandateID != "pm_1" || obs.ProviderCustomerID != "cus_1") {
				t.Fatalf("ids: %+v", obs)
			}
		})
	}
}

func TestExecuteMandate(t *testing.T) {
	ref := sdk.MandateRef{ProviderReference: mandateReference, ProviderMandateID: "pm_1", ProviderCustomerID: "cus_1", Method: sdk.MethodCard}
	req := sdk.ExecuteMandateRequest{OperationID: testOp, ProviderReference: testRef, Mandate: ref, Amount: sdk.Money{Amount: 125000, Currency: "USD"}, Description: "December"}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("succeeded", map[string]any{"amount_received": 125000})))
	obs, err := New().ExecuteMandate(context.Background(), newConn(ps), req)
	if err != nil || obs.State != sdk.AttemptSucceeded || obs.AmountCaptured != 125000 {
		t.Fatalf("%+v %v", obs, err)
	}
	f := form(t, lastCall(t, ps))
	if f.Get("off_session") != "true" || f.Get("confirm") != "true" || f.Get("customer") != "cus_1" || f.Get("payment_method") != "pm_1" ||
		f.Get("payment_method_types[0]") != "card" || f.Get("metadata[paymesh_ref]") != testRef {
		t.Fatalf("form = %v", f)
	}

	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(200, pi("processing", nil)))
	sepa := req
	sepa.Mandate.Method, sepa.Amount.Currency = sdk.MethodInternationalAPM, "EUR"
	if obs, err := New().ExecuteMandate(context.Background(), newConn(ps), sepa); err != nil || obs.State != sdk.AttemptProcessing {
		t.Fatalf("sepa: %+v %v", obs, err)
	}
	if f := form(t, lastCall(t, ps)); f.Get("payment_method_types[0]") != "sepa_debit" {
		t.Fatalf("sepa form = %v", f)
	}

	// The issuer wants the customer, who is not there: a decline, never a next action.
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_intents", testkit.JSON(402, map[string]any{"error": map[string]any{"type": "card_error", "code": "authentication_required",
		"decline_code": "authentication_required", "message": "x", "payment_intent": pi("requires_payment_method", nil)}}))
	obs, err = New().ExecuteMandate(context.Background(), newConn(ps), req)
	if err != nil || obs.State != sdk.AttemptFailed || obs.Failure == nil || obs.NextAction != nil {
		t.Fatalf("authentication required: %+v %v", obs, err)
	}

	req.Mandate.ProviderMandateID = "cs_test_1"
	if _, err := New().ExecuteMandate(context.Background(), newConn(nil), req); err == nil {
		t.Fatal("debited a mandate nobody approved")
	}
}

func TestRevokeMandate(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payment_methods/pm_1/detach", testkit.JSON(200, map[string]any{"id": "pm_1", "customer": nil}))
	obs, err := New().RevokeMandate(context.Background(), newConn(ps), sdk.MandateRef{ProviderMandateID: "pm_1"})
	if err != nil || obs.State != sdk.MandateRevoked {
		t.Fatalf("%+v %v", obs, err)
	}
}

func TestMandateWebhooks(t *testing.T) {
	conn := newConn(nil)
	one := func(typ string, obj any) sdk.Observation {
		t.Helper()
		obs := parse(t, conn, eventBody(t, typ, obj))
		if len(obs) != 1 {
			t.Fatalf("%s: %+v", typ, obs)
		}
		return obs[0]
	}
	if o := one("setup_intent.succeeded", setupIntentJSON("succeeded")); o.Kind != sdk.ObsMandate || o.Mandate.State != sdk.MandateActive ||
		o.Mandate.ProviderMandateID != "pm_1" || o.MandateRef.ProviderReference != mandateReference {
		t.Fatalf("approved: %+v", o)
	}
	if o := one("checkout.session.completed", setupSession("complete", "seti_1")); o.Mandate == nil || o.Mandate.State != sdk.MandatePendingConfirmation ||
		o.Mandate.ProviderMandateID != "" {
		t.Fatalf("completed: %+v", o)
	}
	if o := one("checkout.session.expired", setupSession("expired", nil)); o.Mandate == nil || o.Mandate.State != sdk.MandateExpired || o.Payment != nil {
		t.Fatalf("expired: %+v", o)
	}
	foreign := setupSession("complete", "seti_1")
	foreign["metadata"] = map[string]any{}
	if o := one("checkout.session.completed", foreign); !o.Ignored {
		t.Fatalf("foreign: %+v", o)
	}
}

func TestMandateCaps(t *testing.T) {
	c := mandateCaps()
	if slices.Contains(c.Currencies[sdk.MethodCard], "INR") || !slices.Contains(c.Currencies[sdk.MethodCard], "USD") || !slices.Contains(currencies, "INR") {
		t.Fatalf("currencies %v", c.Currencies)
	}
}
