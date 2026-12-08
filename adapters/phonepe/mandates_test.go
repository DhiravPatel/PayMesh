package phonepe

import (
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const (
	mandateReference = "mdt_01KBMCVT80ABCDEFGHJKMNPQRS"
	pathSub          = prefix + pathSubscriptions + "/" + mandateReference
)

var mandateRef = sdk.MandateRef{ProviderReference: mandateReference, Method: sdk.MethodUPI}

func mandateReq() sdk.CreateMandateRequest {
	return sdk.CreateMandateRequest{OperationID: "op_m", MandateID: mandateReference, ProviderReference: mandateReference,
		Method: sdk.PaymentMethod{Type: sdk.MethodUPI}, MaxAmount: sdk.Money{Amount: 49900, Currency: "INR"}, Frequency: "monthly",
		ReturnURL: returnURL, Deadline: t0.Add(time.Minute)}
}

func TestCreateMandate(t *testing.T) {
	ps := server(t)
	ps.Handle("POST", prefix+pathPay, payOK)
	obs, err := New().CreateMandate(ctx, newConn(ps, nil), mandateReq())
	if err != nil || obs.State != sdk.MandateRequiresCustomerAction || obs.NextAction.Redirect.URL == "" {
		t.Fatalf("%+v %v", obs, err)
	}
	want := `{"merchantOrderId":"` + mandateReference + `","amount":200,"expireAfter":3600,"paymentFlow":{"type":"SUBSCRIPTION_CHECKOUT_SETUP",` +
		`"merchantUrls":{"redirectUrl":"` + returnURL + `"},"subscriptionDetails":{"subscriptionType":"RECURRING","merchantSubscriptionId":"` + mandateReference +
		`","authWorkflowType":"PENNY_DROP","amountType":"VARIABLE","maxAmount":49900,"frequency":"ON_DEMAND","expireAt":2080339200000}}}`
	if got := string(ps.Calls()[1].Body); got != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
	for name, mut := range map[string]func(*sdk.CreateMandateRequest){
		"card":       func(r *sdk.CreateMandateRequest) { r.Method.Type = sdk.MethodCard },
		"USD":        func(r *sdk.CreateMandateRequest) { r.MaxAmount.Currency = "USD" },
		"too much":   func(r *sdk.CreateMandateRequest) { r.MaxAmount.Amount = maxMandate + 1 },
		"reference":  func(r *sdk.CreateMandateRequest) { r.ProviderReference = attemptRef },
		"return url": func(r *sdk.CreateMandateRequest) { r.ReturnURL = "" },
	} {
		bad := mandateReq()
		mut(&bad)
		if _, err := New().CreateMandate(ctx, newConn(nil, nil), bad); adapterErr(t, err).ReachedProvider != sdk.ReachNo {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGetMandate(t *testing.T) {
	const missing = `{"code":"NOT_FOUND","message":"x"}`
	for name, c := range map[string]struct {
		sub, order string
		want       sdk.MandateState
		notFound   bool
	}{
		"active":                 {sub: "ACTIVE", want: sdk.MandateActive},
		"paused":                 {sub: "PAUSED", want: sdk.MandatePaused},
		"revoked":                {sub: "REVOKED", want: sdk.MandateRevoked},
		"cancelled":              {sub: "CANCELLED", want: sdk.MandateRevoked},
		"being revoked":          {sub: "REVOKE_IN_PROGRESS"},
		"not approved yet":       {sub: "ACTIVATION_IN_PROGRESS", order: "PENDING", want: sdk.MandateRequiresCustomerAction},
		"approved":               {sub: "ACTIVATION_IN_PROGRESS", order: "COMPLETED", want: sdk.MandatePendingConfirmation},
		"set-up failed":          {sub: "ACTIVATION_IN_PROGRESS", order: "FAILED", want: sdk.MandateFailed},
		"no subscription":        {order: "PENDING", want: sdk.MandateRequiresCustomerAction},
		"nothing":                {notFound: true},
		"a state we do not know": {sub: "SOMETHING_NEW", order: "SOMETHING_NEW"},
	} {
		ps := server(t)
		sub, order := raw(400, missing), raw(400, noOrder)
		if c.sub != "" {
			sub = raw(200, `{"merchantSubscriptionId":"`+mandateReference+`","subscriptionId":"OMS1","state":"`+c.sub+`"}`)
		}
		if c.order != "" {
			order = raw(200, `{"orderId":"OMO1","state":"`+c.order+`","amount":200}`)
		}
		ps.Handle("GET", pathSub+"/status", sub)
		ps.Handle("GET", pathOrder, order)
		obs, err := New().GetMandate(ctx, newConn(ps, nil), mandateRef)
		if err != nil || obs.State != c.want || obs.NotFound != c.notFound {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
	}
	ps := server(t)
	ps.Handle("GET", pathSub+"/status", raw(500, `{}`))
	if _, err := New().GetMandate(ctx, newConn(ps, nil), mandateRef); err == nil {
		t.Fatal("an outage is not an answer")
	}
}

func TestRevokeMandate(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		now    string
		want   sdk.MandateState
		fails  bool
	}{
		"done":          {204, "CANCELLED", sdk.MandateRevoked, false},
		"accepted":      {204, "CANCEL_IN_PROGRESS", "", false},
		"not yet":       {204, "ACTIVE", "", false},
		"ended already": {400, "REVOKED", sdk.MandateRevoked, false},
		"refused":       {400, "ACTIVE", "", true},
	} {
		ps := server(t)
		ps.Handle("POST", pathSub+"/cancel", raw(c.status, ""))
		ps.Handle("GET", pathSub+"/status", raw(200, `{"state":"`+c.now+`"}`))
		obs, err := New().RevokeMandate(ctx, newConn(ps, nil), mandateRef)
		if (err != nil) != c.fails || obs.State != c.want {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
	}
}

func TestExecuteMandate(t *testing.T) {
	req := sdk.ExecuteMandateRequest{OperationID: "op_x", ProviderReference: attemptRef, Mandate: mandateRef, Amount: sdk.Money{Amount: 49900, Currency: "INR"}}
	ps := server(t)
	ps.Handle("POST", prefix+pathSubscriptions+"/notify", raw(200, `{"orderId":"OMO9","state":"NOTIFICATION_IN_PROGRESS","expireAt":1776489226123}`))
	obs, err := New().ExecuteMandate(ctx, newConn(ps, nil), req)
	if err != nil || obs.State != sdk.AttemptProcessing || obs.ProviderOrderID != "OMO9" {
		t.Fatalf("%+v %v", obs, err)
	}
	want := `{"amount":49900,"merchantOrderId":"` + attemptRef + `","paymentFlow":{"autoDebit":true,"merchantSubscriptionId":"` + mandateReference +
		`","redemptionRetryStrategy":"STANDARD","type":"SUBSCRIPTION_CHECKOUT_REDEMPTION"}}`
	if got := string(ps.Calls()[1].Body); got != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}

	// A refusal is final only when PhonePe has no such order: a repeated order id is refused too.
	for _, c := range []struct {
		order string
		final bool
	}{{noOrder, true}, {`{"orderId":"OMO9","state":"NOTIFIED","amount":49900}`, false}} {
		ps := server(t)
		ps.Handle("POST", prefix+pathSubscriptions+"/notify", raw(417, `{"code":"INVALID_TRANSACTION_ID"}`))
		status := 200
		if c.final {
			status = 400
		}
		ps.Handle("GET", pathOrder+attemptRef+"/status", raw(status, c.order))
		_, err := New().ExecuteMandate(ctx, newConn(ps, nil), req)
		if got := adapterErr(t, err).Definitive(); got != c.final {
			t.Errorf("order %s: final = %v", c.order, got)
		}
	}
}

// PhonePe tries a debit several times: only the order's state counts, and nobody has to act.
func TestDebitStatus(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want sdk.AttemptState
	}{
		"notified":   {`"state":"NOTIFIED"`, sdk.AttemptProcessing},
		"one failed": {`"state":"PENDING","paymentDetails":[{"transactionId":"OM1","state":"FAILED","errorCode":"INSUFFICIENT_BALANCE"}]`, sdk.AttemptProcessing},
		"paid":       {`"state":"COMPLETED","paymentDetails":[{"transactionId":"OM2","state":"COMPLETED","paymentMode":"UPI_AUTO_PAY"}]`, sdk.AttemptSucceeded},
		"failed":     {`"state":"FAILED","errorCode":"INSUFFICIENT_BALANCE","detailedErrorCode":"Z9"`, sdk.AttemptFailed},
		"expired":    {`"state":"EXPIRED"`, sdk.AttemptUnknown},
	} {
		ps := server(t)
		ps.Handle("GET", pathOrder+attemptRef+"/status", raw(200, `{"orderId":"OMO9","amount":49900,"paymentFlow":{"type":"SUBSCRIPTION_CHECKOUT_REDEMPTION"},`+c.body+`}`))
		obs, err := New().GetPayment(ctx, newConn(ps, nil), sdk.PaymentRef{ProviderReference: attemptRef, Mandate: &mandateRef})
		if err != nil || obs.State != c.want {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
	}
}

func TestMandateWebhooks(t *testing.T) {
	ps := server(t)
	ps.Handle("GET", pathSub+"/status", raw(200, `{"state":"REVOKED"}`))
	ps.Handle("GET", pathOrder+attemptRef+"/status", raw(200, `{"orderId":"OMO9","state":"COMPLETED","amount":49900,"paymentFlow":{"type":"SUBSCRIPTION_REDEMPTION"}}`))
	parse := func(body string) sdk.Observation {
		t.Helper()
		out, err := New().ParseWebhook(ctx, newConn(ps, nil), sdk.VerifiedWebhook{RawBody: []byte(body)})
		if err != nil || len(out) != 1 {
			t.Fatalf("%s: %+v %v", body, out, err)
		}
		return out[0]
	}
	for _, body := range []string{
		`{"event":"subscription.revoked","payload":{"merchantSubscriptionId":"` + mandateReference + `","state":"ACTIVE"}}`, // the body is not believed
		`{"event":"checkout.order.completed","payload":{"merchantOrderId":"` + mandateReference + `","state":"COMPLETED"}}`,
	} {
		if o := parse(body); o.Kind != sdk.ObsMandate || o.Mandate.State != sdk.MandateRevoked || o.MandateRef.ProviderReference != mandateReference {
			t.Errorf("%s: %+v", body, o)
		}
	}
	o := parse(`{"event":"subscription.redemption.order.completed","payload":{"merchantOrderId":"` + attemptRef + `"}}`)
	if o.Kind != sdk.ObsPayment || o.Payment.State != sdk.AttemptSucceeded || o.Payment.AmountCaptured != 49900 {
		t.Fatalf("debit: %+v", o)
	}
	for _, body := range []string{
		`{"event":"subscription.redemption.transaction.failed","payload":{"merchantOrderId":"` + attemptRef + `"}}`,
		`{"event":"subscription.revoked","payload":{"merchantSubscriptionId":"Sub123"}}`,
		`{"event":"subscription.revoked","payload":{"merchantSubscriptionId":"mdt_` + strings.Repeat("/", 3) + `"}}`,
	} {
		if o := parse(body); !o.Ignored {
			t.Errorf("%s: %+v", body, o)
		}
	}
}
