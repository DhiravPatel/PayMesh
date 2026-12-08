package adyen

import (
	"context"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

const (
	testMandate = "mdt_01KBMCVT80ABCDEFGHJKMNPQRS" // 2025-12-04 10:00 UTC
	testToken   = "M5N7TQ4TG5PFWR50"
	pathTokens  = "/v71/storedPaymentMethods"
)

var (
	setupTime   = time.Date(2025, 12, 4, 10, 0, 0, 0, time.UTC)
	newMandate  = sdk.MandateRef{ProviderReference: testMandate, Method: sdk.MethodCard}
	mandateUsed = sdk.MandateRef{ProviderReference: testMandate, ProviderMandateID: testToken, Method: sdk.MethodCard}
)

func stored(ids ...string) testkit.Route {
	list := []map[string]any{}
	for _, id := range ids {
		list = append(list, map[string]any{"id": id, "type": "scheme"})
	}
	return testkit.JSON(200, map[string]any{"merchantAccount": testMA, "shopperReference": testMandate, "storedPaymentMethods": list})
}

func TestCreateMandate(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", testkit.JSON(201, map[string]any{"id": "CS1", "url": "https://eu.adyen.link/PL1"}))
	req := sdk.CreateMandateRequest{OperationID: testOp, MandateID: testMandate, ProviderReference: testMandate, Method: sdk.PaymentMethod{Type: sdk.MethodCard},
		MaxAmount: sdk.Money{Amount: 4900, Currency: "EUR"}, ReturnURL: "https://paymesh.test/done", Customer: &sdk.Customer{Email: "a@example.com"}}
	obs, err := New().CreateMandate(context.Background(), newConn(ps), req)
	if err != nil || obs.State != sdk.MandateRequiresCustomerAction || obs.ProviderMandateID != "" || obs.NextAction.Redirect.URL != "https://eu.adyen.link/PL1" {
		t.Fatalf("%+v %v", obs, err)
	}
	b := jsonBody(t, lastCall(t, ps))
	amt, _ := b["amount"].(map[string]any)
	for k, want := range map[string]any{"mode": "hosted", "reference": testMandate, "shopperReference": testMandate, "storePaymentMethodMode": "enabled",
		"recurringProcessingModel": onDemand, "shopperInteraction": "Ecommerce", "expiresAt": "2025-12-05T09:50:00Z", "shopperEmail": nil} {
		if b[k] != want {
			t.Errorf("%s = %v, want %v", k, b[k], want)
		}
	}
	if amt["value"] != 0.0 || amt["currency"] != "EUR" {
		t.Errorf("amount = %v", amt)
	}
	for name, mut := range map[string]func(*sdk.CreateMandateRequest){
		"INR":       func(r *sdk.CreateMandateRequest) { r.MaxAmount.Currency = "INR" },
		"upi":       func(r *sdk.CreateMandateRequest) { r.Method.Type = sdk.MethodUPI },
		"reference": func(r *sdk.CreateMandateRequest) { r.ProviderReference = testRef },
	} {
		bad := req
		mut(&bad)
		if _, err := New().CreateMandate(context.Background(), newConn(nil), bad); adapterErr(t, err).ReachedProvider != sdk.ReachNo {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGetMandate(t *testing.T) {
	for name, c := range map[string]struct {
		ref      sdk.MandateRef
		answer   testkit.Route
		age      time.Duration
		want     sdk.MandateState
		notFound bool
		fails    bool
	}{
		"waiting":            {ref: newMandate, answer: stored(), age: time.Hour, notFound: true},
		"approved":           {ref: newMandate, answer: stored(testToken), age: time.Hour, want: sdk.MandateActive},
		"approved very late": {ref: newMandate, answer: stored(testToken), age: 48 * time.Hour, want: sdk.MandateActive},
		"never approved":     {ref: newMandate, answer: stored(), age: 25 * time.Hour, want: sdk.MandateExpired},
		"card gone":          {ref: mandateUsed, answer: stored(), age: 999 * time.Hour, notFound: true},
		"role missing":       {ref: mandateUsed, answer: testkit.JSON(403, map[string]any{"errorCode": "010"}), fails: true},
		"not about the mandate": {ref: newMandate, answer: testkit.JSON(200, map[string]any{"shopperReference": "x",
			"storedPaymentMethods": []map[string]any{{"id": testToken}}}), fails: true},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", pathTokens, c.answer)
		conn := testkit.Conn(sdk.EnvTest, creds(), settings(), ps.Client(), testkit.NewFakeClock(setupTime.Add(c.age)))
		obs, err := New().GetMandate(context.Background(), conn, c.ref)
		if (err != nil) != c.fails || obs.State != c.want || obs.NotFound != c.notFound || (c.want == sdk.MandateActive && obs.ProviderMandateID != testToken) {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
	}
}

func TestRevokeMandate(t *testing.T) {
	gone := testkit.JSON(422, map[string]any{"status": 422, "errorCode": "803"})
	for name, c := range map[string]struct {
		answer, list testkit.Route
		fails        bool
	}{
		"deleted":      {answer: testkit.Raw(204, "", nil)},
		"gone already": {answer: gone, list: stored()},
		"refused":      {answer: gone, list: stored(testToken), fails: true},
		"role missing": {answer: testkit.JSON(403, map[string]any{}), list: stored(), fails: true},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("DELETE", pathTokens+"/"+testToken, c.answer)
		if c.list != nil {
			ps.Handle("GET", pathTokens, c.list)
		}
		obs, err := New().RevokeMandate(context.Background(), newConn(ps), mandateUsed)
		if (err != nil) != c.fails || (err == nil && obs.State != sdk.MandateRevoked) {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
	}
}

func TestExecuteMandate(t *testing.T) {
	req := sdk.ExecuteMandateRequest{OperationID: testOp, ProviderReference: testRef, Mandate: mandateUsed, Amount: sdk.Money{Amount: 4900, Currency: "EUR"}}
	for name, c := range map[string]struct {
		answer map[string]any
		want   sdk.AttemptState
		code   sdk.FailureCode
	}{
		"paid":      {map[string]any{"resultCode": "Authorised", "pspReference": "P1"}, sdk.AttemptSucceeded, ""},
		"refused":   {map[string]any{"resultCode": "Refused", "pspReference": "P1", "refusalReasonCode": "12"}, sdk.AttemptFailed, sdk.FailInsufficientFunds},
		"challenge": {map[string]any{"resultCode": "RedirectShopper", "action": map[string]any{"type": "redirect", "url": "https://x"}}, sdk.AttemptFailed, sdk.FailAuthenticationRequired},
		"Adyen tries again": {map[string]any{"resultCode": "Refused", "pspReference": "P1", "refusalReasonCode": "12",
			"additionalData": map[string]any{"retry.rescueScheduled": "true"}}, sdk.AttemptProcessing, ""},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v71/payments", testkit.JSON(200, c.answer))
		obs, err := New().ExecuteMandate(context.Background(), newConn(ps), req)
		if err != nil || obs.State != c.want || obs.NextAction != nil || (c.code == "") != (obs.Failure == nil) || (obs.Failure != nil && obs.Failure.Code != c.code) {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
		call := lastCall(t, ps)
		b := jsonBody(t, call)
		pm, _ := b["paymentMethod"].(map[string]any)
		if pm["storedPaymentMethodId"] != testToken || b["shopperReference"] != testMandate || b["shopperInteraction"] != contAuth ||
			b["reference"] != testRef || call.Header.Get("idempotency-key") == "" {
			t.Errorf("%s: body %s", name, call.Body)
		}
	}
	req.Mandate = newMandate
	if _, err := New().ExecuteMandate(context.Background(), newConn(nil), req); err == nil {
		t.Fatal("a mandate without a card was debited")
	}
}

// The approval is a payment of zero: it must never be reported as a payment.
func TestMandateWebhook(t *testing.T) {
	for name, c := range map[string]struct {
		success string
		list    testkit.Route
		want    sdk.MandateState
	}{
		"approved":      {"true", stored(testToken), sdk.MandateActive},
		"card not seen": {"true", stored(), sdk.MandatePendingConfirmation},
		"refused":       {"false", stored(), ""},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", pathTokens, c.list)
		out, err := New().ParseWebhook(context.Background(), newConn(ps), sdk.VerifiedWebhook{RawBody: []byte(`{"live":"false","notificationItems":[{"NotificationRequestItem":{` +
			`"eventCode":"AUTHORISATION","success":"` + c.success + `","pspReference":"P1","merchantAccountCode":"` + testMA + `","merchantReference":"` + testMandate +
			`","amount":{"currency":"EUR","value":0},"additionalData":{"tokenization.storedPaymentMethodId":"OTHER"}}}]}`)})
		if err != nil || len(out) != 1 || out[0].Kind != sdk.ObsMandate {
			t.Fatalf("%s: %+v %v", name, out, err)
		}
		if c.want == "" {
			if !out[0].Ignored {
				t.Errorf("%s: %+v", name, out[0])
			}
			continue
		}
		if m := out[0].Mandate; m.State != c.want || (c.want == sdk.MandateActive && m.ProviderMandateID != testToken) {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

// Nobody captures a debit on an account with manual capture, so there are none.
func TestMandateNeedsAutomaticCapture(t *testing.T) {
	conn := testkit.Conn(sdk.EnvTest, creds(), map[string]string{"merchant_account": testMA, "capture_mode": "manual"}, nil, testkit.NewFakeClock(t0))
	if caps, _ := New().Capabilities(context.Background(), conn); len(caps.Mandates.Methods) != 0 {
		t.Fatal("mandates offered")
	}
	_, err := New().ExecuteMandate(context.Background(), conn, sdk.ExecuteMandateRequest{OperationID: testOp, ProviderReference: testRef, Mandate: mandateUsed,
		Amount: sdk.Money{Amount: 4900, Currency: "EUR"}})
	if adapterErr(t, err).Class != sdk.ErrUnsupported {
		t.Fatal(err)
	}
}
