package cashfree

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

const mandateReference = "mdt_01JD6Z8Q7M4X2NABCDEFGHJKMN"

var mandateRef = sdk.MandateRef{ProviderReference: mandateReference, ProviderMandateID: "77001", Method: sdk.MethodUPI}

func subscriptionJSON(status string) map[string]any {
	return map[string]any{"cf_subscription_id": "77001", "subscription_id": mandateReference, "subscription_status": status,
		"subscription_session_id": "sub_session_1"}
}

func chargeJSON(status string, extra map[string]any) map[string]any {
	c := map[string]any{"payment_id": attemptRef, "cf_txn_id": "88001", "cf_order_id": "99001", "payment_amount": json.Number("499.00"),
		"payment_currency": "INR", "payment_status": status, "failure_details": nil}
	for k, v := range extra {
		c[k] = v
	}
	return c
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
	ps.Handle("POST", "/pg/subscriptions", testkit.JSON(200, subscriptionJSON("INITIALIZED")))
	req := sdk.CreateMandateRequest{OperationID: "op_m", MandateID: mandateReference, ProviderReference: mandateReference,
		Method: sdk.PaymentMethod{Type: sdk.MethodUPI}, Customer: &sdk.Customer{Name: "Asha", Email: "a@example.com", Phone: "9999999999"},
		MaxAmount: sdk.Money{Amount: 49900, Currency: "INR"}, Frequency: "monthly", ReturnURL: "https://paymesh.test/done", Deadline: t0.Add(time.Hour)}
	obs, err := New().CreateMandate(context.Background(), newConn(ps, nil), req)
	if err != nil {
		t.Fatal(err)
	}
	if obs.State != sdk.MandateRequiresCustomerAction || obs.ProviderMandateID != "77001" {
		t.Fatalf("obs = %+v", obs)
	}
	if p := obs.NextAction.SDKHandoff.ClientPayload; p["subscription_session_id"] != "sub_session_1" || p["mode"] != "sandbox" {
		t.Fatalf("payload = %v", p)
	}
	call := ps.Calls()[0]
	if call.Header.Get("x-api-version") != subscriptionAPIVersion || call.Header.Get("x-idempotency-key") == "" {
		t.Fatalf("headers = %v", call.Header)
	}
	b := bodyOf(t, call)
	plan, _ := b["plan_details"].(map[string]any)
	auth, _ := b["authorization_details"].(map[string]any)
	if b["subscription_id"] != mandateReference || b["subscription_expiry_time"] != "2036-12-04T00:00:00Z" || plan["plan_type"] != "ON_DEMAND" ||
		plan["plan_max_amount"] != 499.0 || auth["authorization_amount"] != 1.0 || auth["authorization_amount_refund"] != true {
		t.Fatalf("body = %s", call.Body)
	}
	for name, mut := range map[string]func(*sdk.CreateMandateRequest){
		"no customer": func(r *sdk.CreateMandateRequest) { r.Customer = nil },
		"no email":    func(r *sdk.CreateMandateRequest) { r.Customer = &sdk.Customer{Phone: "9999999999"} },
		"netbanking":  func(r *sdk.CreateMandateRequest) { r.Method.Type = sdk.MethodNetbanking },
		"USD":         func(r *sdk.CreateMandateRequest) { r.MaxAmount.Currency = "USD" },
		"too small":   func(r *sdk.CreateMandateRequest) { r.MaxAmount.Amount = 50 },
		"reference":   func(r *sdk.CreateMandateRequest) { r.ProviderReference = attemptRef },
	} {
		bad := req
		mut(&bad)
		if _, err := New().CreateMandate(context.Background(), newConn(nil, nil), bad); sdk.AsAdapterError(err) == nil || sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCreateMandateWithoutSession(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	s := subscriptionJSON("INITIALIZED")
	delete(s, "subscription_session_id")
	ps.Handle("POST", "/pg/subscriptions", testkit.JSON(200, s))
	_, err := New().CreateMandate(context.Background(), newConn(ps, nil), sdk.CreateMandateRequest{OperationID: "op_m", ProviderReference: mandateReference,
		Method: sdk.PaymentMethod{Type: sdk.MethodCard}, Customer: &sdk.Customer{Email: "a@example.com", Phone: "9999999999"},
		MaxAmount: sdk.Money{Amount: 49900, Currency: "INR"}, EndAt: t0.AddDate(1, 0, 0)})
	if err == nil {
		t.Fatal("a mandate nobody can approve was accepted")
	}
}

func TestGetMandate(t *testing.T) {
	for status, want := range map[string]sdk.MandateState{
		"INITIALIZED": sdk.MandateRequiresCustomerAction, "BANK_APPROVAL_PENDING": sdk.MandatePendingConfirmation, "ACTIVE": sdk.MandateActive,
		"ON_HOLD": sdk.MandatePaused, "CUSTOMER_PAUSED": sdk.MandatePaused, "LINK_EXPIRED": sdk.MandateExpired, "COMPLETED": sdk.MandateExpired,
		"CUSTOMER_CANCELLED": sdk.MandateRevoked, "CANCELLED": sdk.MandateRevoked, "SOMETHING_NEW": "",
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", "/pg/subscriptions/"+mandateReference, testkit.JSON(200, subscriptionJSON(status)))
		obs, err := New().GetMandate(context.Background(), newConn(ps, nil), mandateRef)
		if err != nil || obs.State != want || obs.ProviderStatusRaw != status {
			t.Errorf("%s: %+v %v", status, obs, err)
		}
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/pg/subscriptions/", testkit.JSON(404, map[string]any{"code": "subscription_not_found", "type": "invalid_request_error", "message": "x"}))
	if obs, err := New().GetMandate(context.Background(), newConn(ps, nil), mandateRef); err != nil || !obs.NotFound {
		t.Fatalf("missing: %+v %v", obs, err)
	}
}

func TestRevokeMandate(t *testing.T) {
	refused := testkit.JSON(400, map[string]any{"code": "subscription_status_invalid", "type": "invalid_request_error", "message": "x"})
	for name, c := range map[string]struct {
		answer any
		now    string
		want   sdk.MandateState
		fails  bool
	}{
		"cancelled":     {answer: "CANCELLED", want: sdk.MandateRevoked},
		"accepted":      {answer: "ACTIVE", want: ""},
		"ended already": {now: "CUSTOMER_CANCELLED", want: sdk.MandateRevoked},
		"refused":       {now: "ACTIVE", fails: true},
	} {
		ps := testkit.NewProviderServer(t)
		if s, ok := c.answer.(string); ok {
			ps.Handle("POST", "/pg/subscriptions/"+mandateReference+"/manage", testkit.JSON(200, subscriptionJSON(s)))
		} else {
			ps.Handle("POST", "/pg/subscriptions/"+mandateReference+"/manage", refused)
		}
		ps.Handle("GET", "/pg/subscriptions/"+mandateReference, testkit.JSON(200, subscriptionJSON(c.now)))
		obs, err := New().RevokeMandate(context.Background(), newConn(ps, nil), mandateRef)
		if (err != nil) != c.fails || obs.State != c.want {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
		if b := bodyOf(t, ps.Calls()[0]); b["action"] != "CANCEL" {
			t.Errorf("%s: body %v", name, b)
		}
	}
}

func TestChargeDate(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ now, want, day string }{
		{"2026-12-04T15:30:00+05:30", "", "2026-12-05"},
		{"2026-12-04T20:54:00+05:30", "", "2026-12-05"},
		{"2026-12-04T20:55:00+05:30", "", "2026-12-06"},
		{"2026-12-04T23:59:00+05:30", "", "2026-12-06"},
		{"2026-12-04T20:00:00Z", "", "2026-12-06"}, // 01:30 on the 5th in India
		{"2026-12-31T21:30:00+05:30", "", "2027-01-02"},
		{"2026-12-04T15:30:00+05:30", "2026-12-04T16:00:00+05:30", "2026-12-05"},
		{"2026-12-04T15:30:00+05:30", "2026-12-10T20:00:00Z", "2026-12-11"},
	} {
		var want time.Time
		if c.want != "" {
			want = at(c.want)
		}
		if got := chargeDate(at(c.now), want).Format("2006-01-02"); got != c.day {
			t.Errorf("now %s, wanted %q: %s, want %s", c.now, c.want, got, c.day)
		}
	}
}

func TestExecuteMandate(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/subscriptions/pay", testkit.JSON(200, chargeJSON("INITIALIZED", nil)))
	req := sdk.ExecuteMandateRequest{OperationID: "op_x", ProviderReference: attemptRef, Mandate: mandateRef,
		Amount: sdk.Money{Amount: 49900, Currency: "INR"}, Description: "December"}
	obs, err := New().ExecuteMandate(context.Background(), newConn(ps, nil), req)
	if err != nil || obs.State != sdk.AttemptProcessing || obs.ProviderPaymentID != "88001" {
		t.Fatalf("%+v %v", obs, err)
	}
	b := bodyOf(t, ps.Calls()[0])
	if b["subscription_id"] != mandateReference || b["payment_id"] != attemptRef || b["payment_type"] != "CHARGE" ||
		b["payment_amount"] != 499.0 || b["payment_schedule_date"] != "2026-12-05T00:00:00+05:30" {
		t.Fatalf("body = %v", b)
	}
	req.Amount.Currency = "USD"
	if _, err := New().ExecuteMandate(context.Background(), newConn(nil, nil), req); err == nil {
		t.Fatal("USD accepted")
	}
}

func TestChargeInquiryAndCancel(t *testing.T) {
	ref := sdk.PaymentRef{ProviderReference: attemptRef, ProviderPaymentID: "88001", Mandate: &mandateRef}
	path := "/pg/subscriptions/" + mandateReference + "/payments/" + attemptRef
	for name, c := range map[string]struct {
		charge map[string]any
		want   sdk.AttemptState
		code   sdk.FailureCode
	}{
		"waiting":   {chargeJSON("PENDING", nil), sdk.AttemptProcessing, ""},
		"paid":      {chargeJSON("SUCCESS", nil), sdk.AttemptSucceeded, ""},
		"no money":  {chargeJSON("FAILED", map[string]any{"failure_details": map[string]any{"failure_reason": "Insufficient funds"}}), sdk.AttemptFailed, sdk.FailInsufficientFunds},
		"no reason": {chargeJSON("FAILED", map[string]any{"failure_details": ""}), sdk.AttemptFailed, sdk.FailProcessingError},
		"cancelled": {chargeJSON("CANCELLED", nil), sdk.AttemptCancelled, ""},
		"new state": {chargeJSON("ODD", nil), sdk.AttemptUnknown, ""},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", path, testkit.JSON(200, c.charge))
		obs, err := New().GetPayment(context.Background(), newConn(ps, nil), ref)
		if err != nil || obs.State != c.want || c.code != "" && (obs.Failure == nil || obs.Failure.Code != c.code) {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
		if c.want == sdk.AttemptSucceeded && obs.AmountCaptured != 49900 {
			t.Errorf("captured %v", obs.AmountCaptured)
		}
	}

	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", path+"/manage", testkit.JSON(400, map[string]any{"code": "payment_status_invalid", "type": "invalid_request_error", "message": "x"}))
	ps.Handle("GET", path, testkit.JSON(200, chargeJSON("SUCCESS", nil)))
	if obs, err := New().CancelPending(context.Background(), newConn(ps, nil), ref); err != nil || obs.State != sdk.AttemptSucceeded {
		t.Fatalf("cancelling a paid charge: %+v %v", obs, err)
	}
}

func TestChargeRefund(t *testing.T) {
	path := "/pg/subscriptions/" + mandateReference + "/refunds"
	answer := map[string]any{"payment_id": attemptRef, "cf_refund_id": "55001", "refund_id": refundRef, "refund_amount": json.Number("100.00"), "refund_status": "INITIALIZED"}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", path, testkit.JSON(200, answer))
	ps.Handle("GET", path+"/"+refundRef, testkit.JSON(200, answer))
	pay := sdk.PaymentRef{ProviderReference: attemptRef, ProviderPaymentID: "88001", Mandate: &mandateRef}
	obs, err := New().CreateRefund(context.Background(), newConn(ps, nil), sdk.CreateRefundRequest{OperationID: "op_r", ProviderReference: refundRef,
		Payment: pay, Amount: sdk.Money{Amount: 10000, Currency: "INR"}, Speed: "instant"})
	if err != nil || obs.State != sdk.RefundProcessing || obs.ProviderRefundID != "55001" {
		t.Fatalf("%+v %v", obs, err)
	}
	if b := bodyOf(t, ps.Calls()[0]); b["payment_id"] != attemptRef || b["subscription_id"] != mandateReference || b["refund_speed"] != "STANDARD" || b["refund_id"] != refundRef {
		t.Fatalf("body = %v", b)
	}
	got, err := New().GetRefund(context.Background(), newConn(ps, nil), sdk.RefundRef{ProviderReference: refundRef, Payment: pay})
	if err != nil || got.State != sdk.RefundProcessing {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSubscriptionWebhooks(t *testing.T) {
	event := func(typ string, data any) []byte {
		b, err := json.Marshal(map[string]any{"type": typ, "event_time": "2026-12-04T15:30:00+05:30", "data": data})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	details := func(s map[string]any) map[string]any { return map[string]any{"subscription_details": s} }

	o := parse(t, event("SUBSCRIPTION_STATUS_CHANGED", details(subscriptionJSON("ACTIVE"))))
	if o.Kind != sdk.ObsMandate || o.Mandate.State != sdk.MandateActive || o.MandateRef.ProviderReference != mandateReference {
		t.Fatalf("active: %+v", o)
	}
	o = parse(t, event("SUBSCRIPTION_PAYMENT_SUCCESS", chargeJSON("SUCCESS", nil)))
	if o.Kind != sdk.ObsPayment || o.Payment.State != sdk.AttemptSucceeded || o.Payment.AmountCaptured != 49900 || o.PaymentRef.ProviderReference != attemptRef {
		t.Fatalf("paid: %+v", o)
	}
	o = parse(t, event("SUBSCRIPTION_REFUND_STATUS", map[string]any{"payment_id": attemptRef, "cf_refund_id": "55001", "refund_id": refundRef,
		"refund_amount": json.Number("100.00"), "refund_status": "SUCCESS"}))
	if o.Kind != sdk.ObsRefund || o.Refund.State != sdk.RefundSucceeded || o.RefundRef.ProviderReference != refundRef {
		t.Fatalf("refund: %+v", o)
	}

	foreign := subscriptionJSON("ACTIVE")
	foreign["subscription_id"] = "my-own-plan"
	for name, body := range map[string][]byte{
		"another subscription": event("SUBSCRIPTION_STATUS_CHANGED", details(foreign)),
		"not approved yet":     event("SUBSCRIPTION_STATUS_CHANGED", details(subscriptionJSON("INITIALIZED"))),
		"approval payment":     event("SUBSCRIPTION_PAYMENT_SUCCESS", chargeJSON("SUCCESS", map[string]any{"payment_id": "AUTH_1"})),
		"card reminder":        event("SUBSCRIPTION_CARD_EXPIRY_REMINDER", details(subscriptionJSON("ACTIVE"))),
	} {
		if o := parse(t, body); !o.Ignored {
			t.Errorf("%s: %+v", name, o)
		}
	}
}
