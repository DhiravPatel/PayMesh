package adyen

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

const (
	savedCardID = "QWERTY1234567890"
	cardShopper = "att_01JZZZZZZZZZZZZZZZZZZZZZZZ" // the attempt that saved the card
)

func savedCards(shopper string, ids ...string) testkit.Route {
	list := []map[string]any{}
	for _, id := range ids {
		list = append(list, map[string]any{"id": id, "type": "scheme", "brand": "mc", "lastFour": "4444",
			"expiryMonth": "03", "expiryYear": "2030", "holderName": "Asha Rao", "supportedRecurringProcessingModels": []string{"CardOnFile"}})
	}
	return testkit.JSON(200, map[string]any{"merchantAccount": testMA, "shopperReference": shopper, "storedPaymentMethods": list})
}

func saveReq(flow, usage string) sdk.CreatePaymentRequest {
	r := cardReq(flow)
	r.SetupFutureUsage = usage
	r.ProviderCustomerID = "att_01JEARLIERCARDXXXXXXXXXXXX" // an earlier card's shopper: not reused
	r.Customer = &sdk.Customer{ID: "cus_1"}
	return r
}

func tokenReq(offSession bool) sdk.CreatePaymentRequest {
	r := req(sdk.MethodCard)
	r.Method.Card = &sdk.CardMethod{Token: "pmt_1"}
	r.SavedMethodToken, r.ProviderCustomerID, r.OffSession = savedCardID, cardShopper, offSession
	return r
}

func TestSaveCardSession(t *testing.T) {
	for name, c := range map[string]struct {
		flow, usage, model string
		manual             bool
	}{
		"sdk on_session":           {"sdk", "on_session", cardOnFile, false},
		"sdk off_session":          {"sdk", "off_session", onDemand, false},
		"hosted off_session":       {"hosted", "off_session", onDemand, false},
		"hosted on_session manual": {"hosted", "on_session", cardOnFile, true},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("POST", "/v71/sessions", sessionOK)
		r := saveReq(c.flow, c.usage)
		if c.manual {
			r.CaptureMethod = sdk.CaptureManual
		}
		obs, err := New().CreatePayment(context.Background(), newConn(ps), r)
		if err != nil || obs.State != sdk.AttemptRequiresAction {
			t.Fatalf("%s: %+v %v", name, obs, err)
		}
		b := jsonBody(t, lastCall(t, ps))
		for k, want := range map[string]any{"storePaymentMethodMode": "enabled", "shopperReference": testRef,
			"recurringProcessingModel": c.model, "shopperInteraction": "Ecommerce"} {
			if b[k] != want {
				t.Errorf("%s: %s = %v, want %v", name, k, b[k], want)
			}
		}
		if meta, _ := b["metadata"].(map[string]any); meta[metaSave] != "1" {
			t.Errorf("%s: metadata %v", name, meta)
		}
		if c.manual && b["reference"] != testRef+refManual {
			t.Errorf("%s: reference %v", name, b["reference"])
		}
	}

	// Without setup_future_usage nothing is stored.
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	if _, err := New().CreatePayment(context.Background(), newConn(ps), cardReq("sdk")); err != nil {
		t.Fatal(err)
	}
	b := jsonBody(t, lastCall(t, ps))
	meta, _ := b["metadata"].(map[string]any)
	for _, k := range []string{"storePaymentMethodMode", "shopperReference", "recurringProcessingModel", "shopperInteraction"} {
		if _, ok := b[k]; ok {
			t.Errorf("%s sent without saving", k)
		}
	}
	if _, ok := meta[metaSave]; ok {
		t.Error("save hint sent without saving")
	}
}

// Indian cards: RBI card-on-file rules and e-mandates for recurring debits.
func TestSavedCardINR(t *testing.T) {
	off := saveReq("sdk", "off_session")
	off.Amount.Currency = "INR"
	if _, err := New().CreatePayment(context.Background(), newConn(nil), off); adapterErr(t, err).Class != sdk.ErrUnsupported {
		t.Errorf("off_session save in INR: %v", err)
	}
	pay := tokenReq(true)
	pay.Amount.Currency = "INR"
	if _, err := New().CreatePayment(context.Background(), newConn(nil), pay); adapterErr(t, err).Class != sdk.ErrUnsupported {
		t.Errorf("off-session INR payment: %v", err)
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/sessions", sessionOK)
	on := saveReq("sdk", "on_session")
	on.Amount.Currency = "INR"
	if _, err := New().CreatePayment(context.Background(), newConn(ps), on); err != nil {
		t.Errorf("on_session save in INR: %v", err)
	}
}

func authorisation(ref, success string, extra map[string]string) []byte {
	it := defaultItem("AUTHORISATION", success)
	it.ref, it.extra = ref, extra
	return notificationBody("false", itemJSON(it, testHMAC))
}

func TestSavedCardWebhook(t *testing.T) {
	hint := map[string]string{"metadata." + metaSave: "1"}
	stored := map[string]string{"metadata." + metaSave: "1", "tokenization.storedPaymentMethodId": savedCardID,
		"tokenization.shopperReference": testRef, "tokenization.store.operationType": "created"}
	for name, c := range map[string]struct {
		ref, success string
		extra        map[string]string
		list         testkit.Route
		late, early  bool
		lookup       bool
		token        bool
		fails        bool
	}{
		"found":                         {ref: testRef, success: "true", extra: hint, list: savedCards(testRef, savedCardID), lookup: true, token: true},
		"found, manual capture":         {ref: testRef + refManual, success: "true", extra: hint, list: savedCards(testRef, savedCardID), lookup: true, token: true},
		"found by tokenization only":    {ref: testRef, success: "true", extra: map[string]string{"tokenization.storedPaymentMethodId": savedCardID}, list: savedCards(testRef, savedCardID), lookup: true, token: true},
		"found by shopper details":      {ref: testRef, success: "true", extra: map[string]string{"shopperReference": testRef}, list: savedCards(testRef, savedCardID), lookup: true, token: true},
		"hint, not stored":              {ref: testRef, success: "true", extra: hint, list: savedCards(testRef), lookup: true},
		"stored, not visible yet":       {ref: testRef, success: "true", extra: stored, list: savedCards(testRef), lookup: true, fails: true},
		"stored, not visible, too late": {ref: testRef, success: "true", extra: stored, list: savedCards(testRef), lookup: true, late: true},
		"lookup down":                   {ref: testRef, success: "true", extra: hint, list: testkit.JSON(503, map[string]any{}), lookup: true, fails: true},
		"stored, event date far ahead":  {ref: testRef, success: "true", extra: stored, list: savedCards(testRef), lookup: true, early: true},
		"lookup down, too late":         {ref: testRef, success: "true", extra: hint, list: testkit.JSON(503, map[string]any{}), lookup: true, late: true},
		"role missing":                  {ref: testRef, success: "true", extra: stored, list: testkit.JSON(403, map[string]any{"errorCode": "010"}), lookup: true},
		"other shopper":                 {ref: testRef, success: "true", extra: hint, list: savedCards("someone else", savedCardID), lookup: true, fails: true},
		"no save":                       {ref: testRef, success: "true", list: savedCards(testRef, savedCardID)},
		"paid with a saved card":        {ref: testRef, success: "true", extra: map[string]string{"shopperReference": cardShopper, "tokenization.storedPaymentMethodId": savedCardID}, list: savedCards(cardShopper, savedCardID)},
		"refused":                       {ref: testRef, success: "false", extra: stored, list: savedCards(testRef, savedCardID)},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", pathTokens, c.list)
		now := t0
		if c.late {
			now = t0.Add(tokenWait)
		}
		if c.early {
			now = t0.Add(-tokenWait)
		}
		conn := testkit.Conn(sdk.EnvTest, creds(), settings(), ps.Client(), testkit.NewFakeClock(now))
		out, err := New().ParseWebhook(context.Background(), conn, sdk.VerifiedWebhook{RawBody: authorisation(c.ref, c.success, c.extra)})
		if (err != nil) != c.fails {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if lookups := len(ps.Calls()); (lookups > 0) != c.lookup {
			t.Errorf("%s: %d lookups", name, lookups)
		} else if c.lookup {
			if q := ps.Calls()[0].Query; q.Get("shopperReference") != testRef || q.Get("merchantAccount") != testMA {
				t.Errorf("%s: query %v", name, q)
			}
		}
		if c.fails {
			// A passing class: the core retries it without spending the malformed-payload budget.
			if ae := new(sdk.AdapterError); !errors.As(err, &ae) || ae.Class != sdk.ErrProviderUnavailable {
				t.Errorf("%s: %T %v, want a provider_unavailable adapter error", name, err, err)
			}
			continue
		}
		if len(out) != 1 || out[0].Payment == nil {
			t.Fatalf("%s: %+v", name, out)
		}
		tok := out[0].Payment.SavedMethodToken
		if (tok != nil) != c.token {
			t.Errorf("%s: token %+v", name, tok)
			continue
		}
		if tok != nil {
			want := sdk.TokenDisplay{Brand: "mastercard", Last4: "4444", ExpMonth: 3, ExpYear: 2030}
			if tok.Token != savedCardID || tok.Kind != "provider_token" || tok.Portable || tok.ProviderCustomerID != testRef || tok.Display != want {
				t.Errorf("%s: token %+v", name, tok)
			}
		}
		if want := authorisedState(captureFor(conn, c.ref)); c.success == "true" && out[0].Payment.State != want {
			t.Errorf("%s: state %s", name, out[0].Payment.State)
		}
	}
}

func TestPayWithSavedCardOffSession(t *testing.T) {
	for name, c := range map[string]struct {
		answer map[string]any
		want   sdk.AttemptState
		code   sdk.FailureCode
	}{
		"paid":      {map[string]any{"resultCode": "Authorised", "pspReference": "P1"}, sdk.AttemptSucceeded, ""},
		"refused":   {map[string]any{"resultCode": "Refused", "pspReference": "P1", "refusalReasonCode": "12"}, sdk.AttemptFailed, sdk.FailInsufficientFunds},
		"challenge": {map[string]any{"resultCode": "IdentifyShopper", "action": map[string]any{"type": "threeDS2", "token": "x"}}, sdk.AttemptFailed, sdk.FailAuthenticationRequired},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("GET", pathTokens, storedCardWith(onDemand)) // saved for off-session (review31_test.go)
		ps.Handle("POST", "/v71/payments", testkit.JSON(200, c.answer))
		obs, err := New().CreatePayment(context.Background(), newConn(ps), tokenReq(true))
		if err != nil || obs.State != c.want || obs.NextAction != nil || (c.code == "") != (obs.Failure == nil) || (obs.Failure != nil && obs.Failure.Code != c.code) {
			t.Errorf("%s: %+v %v", name, obs, err)
		}
		call := lastCall(t, ps)
		b := jsonBody(t, call)
		pm, _ := b["paymentMethod"].(map[string]any)
		if pm["type"] != "scheme" || pm["storedPaymentMethodId"] != savedCardID || b["shopperReference"] != cardShopper ||
			b["shopperInteraction"] != contAuth || b["recurringProcessingModel"] != onDemand || b["reference"] != testRef ||
			b["returnUrl"] != nil || b["storePaymentMethod"] != nil || call.Header.Get("idempotency-key") == "" {
			t.Errorf("%s: body %s", name, call.Body)
		}
	}

	// Manual capture works as for any card payment.
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", pathTokens, storedCardWith(onDemand)) // saved for off-session (review31_test.go)
	ps.Handle("POST", "/v71/payments", testkit.JSON(200, map[string]any{"resultCode": "Authorised", "pspReference": "P1"}))
	r := tokenReq(true)
	r.CaptureMethod = sdk.CaptureManual
	obs, err := New().CreatePayment(context.Background(), newConn(ps), r)
	b := jsonBody(t, lastCall(t, ps))
	ad, _ := b["additionalData"].(map[string]any)
	if err != nil || obs.State != sdk.AttemptAuthorized || b["reference"] != testRef+refManual || ad["manualCapture"] != "true" {
		t.Errorf("manual: %+v %v %v", obs, err, b)
	}

	for name, mut := range map[string]func(*sdk.CreatePaymentRequest){
		"no shopper":      func(r *sdk.CreatePaymentRequest) { r.ProviderCustomerID = "" },
		"mandate shopper": func(r *sdk.CreatePaymentRequest) { r.ProviderCustomerID = testMandate },
		"no token":        func(r *sdk.CreatePaymentRequest) { r.SavedMethodToken = "" },
	} {
		bad := tokenReq(true)
		mut(&bad)
		if _, err := New().CreatePayment(context.Background(), newConn(nil), bad); adapterErr(t, err).Class != sdk.ErrBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPayWithSavedCardOnSession(t *testing.T) {
	if _, err := New().CreatePayment(context.Background(), newConn(nil), tokenReq(false)); adapterErr(t, err).Class != sdk.ErrUnsupported {
		t.Fatalf("one-click without the setting: %v", err)
	}
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v71/payments", testkit.JSON(200, map[string]any{"resultCode": "RedirectShopper",
		"action": map[string]any{"type": "redirect", "url": "https://issuer.example/3ds", "method": "GET"}}))
	set := settings()
	set[settingOneClick] = "true"
	conn := testkit.Conn(sdk.EnvTest, creds(), set, ps.Client(), testkit.NewFakeClock(t0))
	r := tokenReq(false)
	r.RequestThreeDS = true
	obs, err := New().CreatePayment(context.Background(), conn, r)
	if err != nil || obs.State != sdk.AttemptRequiresAction || obs.NextAction == nil || obs.NextAction.Redirect == nil ||
		obs.NextAction.Redirect.URL != "https://issuer.example/3ds" {
		t.Fatalf("%+v %v", obs, err)
	}
	b := jsonBody(t, lastCall(t, ps))
	auth, _ := b["authenticationData"].(map[string]any)
	if b["recurringProcessingModel"] != cardOnFile || b["shopperInteraction"] != contAuth || b["returnUrl"] != r.ReturnURL ||
		b["channel"] != "Web" || b["shopperReference"] != cardShopper || auth["attemptAuthentication"] != "always" {
		t.Errorf("body %v", b)
	}
}

func TestRemoveMethod(t *testing.T) {
	ref := sdk.SavedMethodRef{Token: savedCardID, ProviderCustomerID: cardShopper}
	notFound := testkit.JSON(404, map[string]any{"status": 404, "errorCode": "000"})
	for name, c := range map[string]struct {
		answer, list testkit.Route
		fails        bool
	}{
		"deleted":      {answer: testkit.Raw(204, "", nil)},
		"gone already": {answer: notFound, list: savedCards(cardShopper)},
		"refused":      {answer: testkit.JSON(422, map[string]any{"status": 422, "errorCode": "803"}), list: savedCards(cardShopper, savedCardID), fails: true},
		"list fails":   {answer: notFound, list: testkit.JSON(500, map[string]any{}), fails: true},
		"role missing": {answer: testkit.JSON(403, map[string]any{}), list: savedCards(cardShopper), fails: true},
		"down":         {answer: testkit.JSON(503, map[string]any{}), list: savedCards(cardShopper), fails: true},
	} {
		ps := testkit.NewProviderServer(t)
		ps.Handle("DELETE", pathTokens+"/"+savedCardID, c.answer)
		if c.list != nil {
			ps.Handle("GET", pathTokens, c.list)
		}
		err := New().RemoveMethod(context.Background(), newConn(ps), ref)
		if (err != nil) != c.fails {
			t.Errorf("%s: %v", name, err)
		}
		del := ps.Calls()[0]
		if del.Method != http.MethodDelete || del.Query.Get("shopperReference") != cardShopper || del.Query.Get("merchantAccount") != testMA {
			t.Errorf("%s: %+v", name, del)
		}
	}
	// No customer record at Adyen: nothing to erase once the card is gone.
	ps := testkit.NewProviderServer(t)
	if err := New().RemoveMethod(context.Background(), newConn(ps), sdk.SavedMethodRef{ProviderCustomerID: cardShopper, EraseCustomer: true}); err != nil || len(ps.Calls()) != 0 {
		t.Errorf("erase: %v %d calls", err, len(ps.Calls()))
	}
	if err := New().RemoveMethod(context.Background(), newConn(nil), sdk.SavedMethodRef{Token: savedCardID, ProviderCustomerID: testMandate}); adapterErr(t, err).Class != sdk.ErrBadRequest {
		t.Errorf("mandate card: %v", err)
	}
}

func TestSavedCardCapabilities(t *testing.T) {
	caps, _ := New().Capabilities(context.Background(), newConn(nil))
	if !caps.Payment.SaveMethod {
		t.Fatal("SaveMethod not declared")
	}
	for _, m := range caps.Methods {
		if m.Type == sdk.MethodCard && !slices.Contains(m.Flows, "token") {
			t.Fatal("token flow not declared")
		}
	}
	if _, ok := sdk.Optional[sdk.MethodRemover](New()); !ok {
		t.Fatal("no MethodRemover")
	}
	if tokenWait >= 30*time.Minute { // the fifth and last parse try must apply the payment
		t.Fatal("tokenWait too long")
	}
}
