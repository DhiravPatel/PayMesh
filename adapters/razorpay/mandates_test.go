package razorpay

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

const mandateReference = "mdt_01JDX7ZKQ0000000000000001"

func regOrder(status string, createdAt time.Time) map[string]any {
	o := orderJSON("order_M1", status)
	o["amount"], o["receipt"], o["created_at"] = 100, mandateReference, createdAt.Unix()
	o["notes"] = map[string]any{noteRef: mandateReference, noteCustomer: "cust_1"}
	return o
}

func regPayment(status string, createdAt time.Time, extra map[string]any) map[string]any {
	p := paymentJSON("pay_M1", status, map[string]any{"amount": 100, "order_id": "order_M1", "customer_id": "cust_1", "token_id": "token_1",
		"notes": map[string]any{noteRef: mandateReference}, "created_at": createdAt.Unix()})
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func tokenJSON(status string) map[string]any {
	return map[string]any{"id": "token_1", "entity": "token", "method": "upi", "recurring": status == "confirmed",
		"recurring_details": map[string]any{"status": status, "failure_reason": nil}}
}

func bodyOf(t *testing.T, c testkit.Call) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(c.Body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCreateMandate(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/customers", testkit.JSON(200, map[string]any{"id": "cust_1", "entity": "customer"}))
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, regOrder("created", t0)))
	req := sdk.CreateMandateRequest{MandateID: mandateReference, ProviderReference: mandateReference, Method: sdk.PaymentMethod{Type: sdk.MethodUPI},
		Customer:  &sdk.Customer{Name: "Asha", Email: "a@example.com", Phone: "+919999999999"},
		MaxAmount: sdk.Money{Amount: 49900, Currency: "INR"}, AmountRule: "max", Frequency: "monthly"}
	obs, err := New().CreateMandate(context.Background(), newConn(ps, nil), req)
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.MandateRequiresCustomerAction || obs.ProviderCustomerID != "cust_1" || obs.ProviderMandateID != "" {
		t.Fatalf("obs = %+v", obs)
	}
	opts := obs.NextAction.SDKHandoff.ClientPayload
	if opts["order_id"] != "order_M1" || opts["customer_id"] != "cust_1" || opts["recurring"] != true || opts["key"] != testKeyID {
		t.Fatalf("checkout options = %v", opts)
	}
	cu, o := bodyOf(t, ps.Calls()[0]), bodyOf(t, ps.Calls()[1])
	tk, _ := o["token"].(map[string]any)
	if cu["fail_existing"] != "0" || cu["contact"] != "+919999999999" || o["amount"] != float64(100) || o["method"] != "upi" ||
		o["customer_id"] != "cust_1" || o["receipt"] != mandateReference || o["unique_receipt"] != true ||
		tk["max_amount"] != float64(49900) || tk["frequency"] != "monthly" || tk["expire_at"] != float64(t0.AddDate(10, 0, 0).Unix()) {
		t.Fatalf("customer %v order %v", cu, o)
	}
	for name, mut := range map[string]func(*sdk.CreateMandateRequest){
		"no phone":   func(r *sdk.CreateMandateRequest) { r.Customer = &sdk.Customer{Email: "a@example.com"} },
		"netbanking": func(r *sdk.CreateMandateRequest) { r.Method.Type = sdk.MethodNetbanking },
		"USD":        func(r *sdk.CreateMandateRequest) { r.MaxAmount.Currency = "USD" },
		"too small":  func(r *sdk.CreateMandateRequest) { r.MaxAmount.Amount = 50 },
	} {
		bad := req
		mut(&bad)
		if _, err := New().CreateMandate(context.Background(), newConn(nil, nil), bad); sdk.AsAdapterError(err) == nil || sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestGetMandate(t *testing.T) {
	known := sdk.MandateRef{ProviderReference: mandateReference, ProviderMandateID: "token_1", ProviderCustomerID: "cust_1", Method: sdk.MethodUPI}
	fresh := sdk.MandateRef{ProviderReference: mandateReference, Method: sdk.MethodUPI}
	for name, c := range map[string]struct {
		ref      sdk.MandateRef
		orders   []any
		payments []any
		tokens   []any
		want     sdk.MandateState
		notFound bool
	}{
		"never created":                 {ref: fresh, notFound: true},
		"not approved yet":              {ref: fresh, orders: []any{regOrder("created", t0.Add(-time.Hour))}, want: sdk.MandateRequiresCustomerAction},
		"not approved in time":          {ref: fresh, orders: []any{regOrder("created", t0.Add(-25*time.Hour))}, want: sdk.MandateExpired},
		"failed try":                    {ref: fresh, orders: []any{regOrder("attempted", t0)}, payments: []any{regPayment("failed", t0, nil)}, want: sdk.MandateRequiresCustomerAction},
		"paid, token confirmed":         {ref: fresh, orders: []any{regOrder("paid", t0)}, payments: []any{regPayment("captured", t0, nil)}, tokens: []any{tokenJSON("confirmed")}, want: sdk.MandateActive},
		"dummy payment":                 {ref: fresh, orders: []any{regOrder("attempted", t0)}, payments: []any{regPayment("failed", t0, map[string]any{"error_reason": "upi_dummy_payment"})}, tokens: []any{tokenJSON("confirmed")}, want: sdk.MandateActive},
		"paid, token hidden":            {ref: fresh, orders: []any{regOrder("paid", t0)}, payments: []any{regPayment("captured", t0.Add(-time.Minute), nil)}, want: sdk.MandatePendingConfirmation},
		"paid an hour ago, hidden":      {ref: fresh, orders: []any{regOrder("paid", t0)}, payments: []any{regPayment("captured", t0.Add(-time.Hour), nil)}, want: sdk.MandateActive},
		"paid last week, hidden":        {ref: known, orders: []any{regOrder("paid", t0)}, payments: []any{regPayment("captured", t0.Add(-168*time.Hour), nil)}, want: ""},
		"paid, payment not listed":      {ref: fresh, orders: []any{regOrder("paid", t0)}, want: sdk.MandatePendingConfirmation},
		"initiated":                     {ref: known, tokens: []any{tokenJSON("initiated")}, want: sdk.MandatePendingConfirmation},
		"paused":                        {ref: known, tokens: []any{tokenJSON("paused")}, want: sdk.MandatePaused},
		"cancellation running":          {ref: known, tokens: []any{tokenJSON("cancellation_initiated")}, want: ""},
		"cancelled":                     {ref: known, tokens: []any{tokenJSON("cancelled")}, want: sdk.MandateRevoked},
		"rejected":                      {ref: known, tokens: []any{tokenJSON("rejected")}, want: sdk.MandateFailed},
		"card without details":          {ref: known, tokens: []any{map[string]any{"id": "token_1", "method": "card", "recurring": true}}, want: sdk.MandateActive},
		"another token of the customer": {ref: known, tokens: []any{map[string]any{"id": "token_2", "recurring": true}}, orders: []any{regOrder("paid", t0)}, payments: []any{regPayment("captured", t0.Add(-168*time.Hour), nil)}, want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			ps := testkit.NewProviderServer(t)
			ps.Handle("GET", "/v1/orders", testkit.JSON(200, list(c.orders...)))
			ps.Handle("GET", "/v1/orders/order_M1/payments", testkit.JSON(200, list(c.payments...)))
			ps.Handle("GET", "/v1/customers/cust_1/tokens", testkit.JSON(200, list(c.tokens...)))
			obs, err := New().GetMandate(context.Background(), newConn(ps, nil), c.ref)
			if err != nil || obs.State != c.want || obs.NotFound != c.notFound {
				t.Fatalf("state %q (not found %v), err %v", obs.State, obs.NotFound, err)
			}
			if c.want == sdk.MandateRequiresCustomerAction && obs.NextAction.SDKHandoff.ClientPayload["recurring"] != true {
				t.Fatal("no way to approve")
			}
			if c.want == sdk.MandateActive && obs.ProviderMandateID != "token_1" {
				t.Fatalf("token %q", obs.ProviderMandateID)
			}
		})
	}
}

func TestRevokeMandate(t *testing.T) {
	ref := sdk.MandateRef{ProviderReference: mandateReference, ProviderMandateID: "token_1", ProviderCustomerID: "cust_1", Method: sdk.MethodUPI}
	ps := testkit.NewProviderServer(t)
	ps.Handle("PUT", "/v1/customers/cust_1/tokens/token_1/cancel", testkit.JSON(200, map[string]any{"status": "cancellation_initiated"}))
	ps.Handle("DELETE", "/v1/customers/cust_1/tokens/token_1", testkit.JSON(200, map[string]any{"deleted": true}))
	obs, err := New().RevokeMandate(context.Background(), newConn(ps, nil), ref)
	if err != nil || obs.State != "" {
		t.Fatalf("upi: %+v %v", obs, err)
	}
	ref.Method = sdk.MethodCard
	if obs, err = New().RevokeMandate(context.Background(), newConn(ps, nil), ref); err != nil || obs.State != sdk.MandateRevoked {
		t.Fatalf("card: %+v %v", obs, err)
	}
}

func execReq() sdk.ExecuteMandateRequest {
	return sdk.ExecuteMandateRequest{AttemptID: attemptRef, ProviderReference: attemptRef, Amount: sdk.Money{Amount: 250000, Currency: "INR"},
		Description: "December plan!", Customer: &sdk.Customer{Email: "a@example.com", Phone: "+919999999999"},
		Mandate: sdk.MandateRef{ProviderReference: mandateReference, ProviderMandateID: "token_1", ProviderCustomerID: "cust_1", Method: sdk.MethodUPI}}
}

func TestExecuteMandate(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "created")))
	ps.Handle("POST", "/v1/payments/create/recurring", testkit.JSON(200, map[string]any{"razorpay_payment_id": "pay_D1"}))
	obs, err := New().ExecuteMandate(context.Background(), newConn(ps, nil), execReq())
	if err != nil || obs.State != sdk.AttemptProcessing || obs.ProviderPaymentID != "pay_D1" || obs.ProviderOrderID != "order_X1" || obs.NextAction != nil {
		t.Fatalf("obs = %+v, err %v", obs, err)
	}
	o, p := bodyOf(t, ps.Calls()[0]), bodyOf(t, ps.Calls()[1])
	if o["payment_capture"] != true || o["notification"] != nil || o["token"] != nil || o["customer_id"] != nil {
		t.Fatalf("order = %v", o)
	}
	if p["token"] != "token_1" || p["customer_id"] != "cust_1" || p["recurring"] != true || p["method"] != "upi" || p["order_id"] != "order_X1" ||
		p["amount"] != float64(250000) || p["contact"] != "+919999999999" || p["description"] != "December plan" {
		t.Fatalf("payment = %v", p)
	}

	// The order was tried before (a resend): never a second payment.
	ps = testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/orders", testkit.JSON(200, orderJSON("order_X1", "attempted")))
	if obs, err := New().ExecuteMandate(context.Background(), newConn(ps, nil), execReq()); err != nil || obs.State != sdk.AttemptProcessing || len(ps.Calls()) != 1 {
		t.Fatalf("resend: %+v %v, %d calls", obs, err, len(ps.Calls()))
	}
	bad := execReq()
	bad.Mandate.ProviderMandateID = ""
	if _, err := New().ExecuteMandate(context.Background(), newConn(nil, nil), bad); err == nil {
		t.Fatal("debit without a token accepted")
	}
}

// A debit has no next step for the customer: "created" means it is on its way, and an order
// without a payment was never debited.
func TestGetDebit(t *testing.T) {
	ref := sdk.PaymentRef{ProviderReference: attemptRef, Mandate: &sdk.MandateRef{ProviderMandateID: "token_1"}}
	for name, c := range map[string]struct {
		created  time.Time
		payments []any
		want     sdk.AttemptState
	}{
		"just sent":     {created: t0.Add(-time.Minute), want: sdk.AttemptProcessing},
		"never started": {created: t0.Add(-time.Hour), want: sdk.AttemptFailed},
		"waiting":       {created: t0.Add(-20 * time.Hour), payments: []any{paymentJSON("pay_D1", "created", nil)}, want: sdk.AttemptProcessing},
		"debited":       {created: t0.Add(-26 * time.Hour), payments: []any{paymentJSON("pay_D1", "captured", nil)}, want: sdk.AttemptSucceeded},
		"refused":       {created: t0.Add(-26 * time.Hour), payments: []any{paymentJSON("pay_D1", "failed", nil)}, want: sdk.AttemptFailed},
	} {
		t.Run(name, func(t *testing.T) {
			o := orderJSON("order_X1", "created")
			o["created_at"] = c.created.Unix()
			ps := testkit.NewProviderServer(t)
			ps.Handle("GET", "/v1/orders", testkit.JSON(200, list(o)))
			ps.Handle("GET", "/v1/orders/order_X1/payments", testkit.JSON(200, list(c.payments...)))
			obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
			if err != nil || obs.State != c.want || obs.NextAction != nil || (c.want == sdk.AttemptFailed) != (obs.Failure != nil) {
				t.Fatalf("obs = %+v, err %v", obs, err)
			}
		})
	}
}

func TestMandateWebhooks(t *testing.T) {
	for ev, want := range map[string]sdk.MandateState{"token.confirmed": sdk.MandateActive, "token.rejected": sdk.MandateFailed,
		"token.paused": sdk.MandatePaused, "token.cancelled": sdk.MandateRevoked} {
		o := parse(t, eventBody(ev, map[string]any{"token": map[string]any{"entity": map[string]any{"id": "token_1", "method": "card", "recurring": true}}}))[0]
		if o.Kind != sdk.ObsMandate || o.Mandate.State != want || o.MandateRef.ProviderMandateID != "token_1" {
			t.Errorf("%s: %+v", ev, o.Mandate)
		}
	}
	entity := func(p map[string]any) map[string]any { return map[string]any{"payment": map[string]any{"entity": p}} }
	o := parse(t, eventBody("payment.captured", entity(regPayment("captured", t0, nil))))[0]
	if o.Kind != sdk.ObsMandate || o.Mandate.State != sdk.MandatePendingConfirmation || o.Mandate.ProviderMandateID != "token_1" ||
		o.Mandate.ProviderCustomerID != "cust_1" || o.MandateRef.ProviderReference != mandateReference {
		t.Errorf("registration: %+v %+v", o.Mandate, o.MandateRef)
	}
	o = parse(t, eventBody("order.paid", map[string]any{"order": map[string]any{"entity": regOrder("paid", t0)},
		"payment": map[string]any{"entity": regPayment("captured", t0, map[string]any{"notes": []any{}})}}))[0]
	if o.Kind != sdk.ObsMandate || o.MandateRef.ProviderReference != mandateReference {
		t.Errorf("order.paid: %+v", o)
	}
	// A failed try, and a refund of the ₹1, change nothing.
	if o := parse(t, eventBody("payment.failed", entity(regPayment("failed", t0, nil))))[0]; !o.Ignored {
		t.Errorf("failed try: %+v", o)
	}
	refunded := entity(regPayment("refunded", t0, nil))
	refunded["refund"] = map[string]any{"entity": refundJSON("rfnd_1", "processed")}
	if o := parse(t, eventBody("refund.processed", refunded))[0]; !o.Ignored {
		t.Errorf("refund: %+v", o)
	}
}

// The ₹1 of a registration is no PayMesh payment, so reconciliation must not look for one.
func TestRegistrationInReports(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	o := regOrder("paid", t0)
	o["payments"] = list(regPayment("captured", t0, nil))
	ps.Handle("GET", "/v1/orders", testkit.JSON(200, list(o)))
	page, err := New().ListTransactions(context.Background(), newConn(ps, nil), sdk.TxnQuery{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != sdk.TxnAdjustment {
		t.Fatalf("items %+v, err %v", page.Items, err)
	}
}

func TestMandateDebitLimit(t *testing.T) {
	for set, want := range map[string]int64{"": 1_500_000, "100000": 10_000_000, "x": 1_500_000} {
		if got := mandateCaps(newConn(nil, map[string]string{"mandate_debit_limit": set})).MaxAmountNoAuth["INR"]; got != want {
			t.Errorf("limit %q = %d, want %d", set, got, want)
		}
	}
}
