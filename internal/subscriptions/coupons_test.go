package subscriptions

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
)

func TestCoupons(t *testing.T) {
	h := newHarness(t)
	ten := h.call(201, "POST", "/v1/coupons", `{"code":"welcome10","name":"Welcome","percent_off":1000,"duration":"repeating","duration_periods":2,"max_redemptions":3}`)
	if ten["code"] != "WELCOME10" || ten["times_redeemed"] != 0.0 {
		t.Fatalf("%v", ten)
	}
	for _, body := range []string{`{"name":"x","duration":"once"}`, `{"name":"x","percent_off":1000,"amount_off":100,"currency":"INR","duration":"once"}`,
		`{"name":"x","percent_off":10001,"duration":"once"}`, `{"name":"x","amount_off":100,"duration":"once"}`, `{"name":"x","percent_off":100,"duration":"repeating"}`,
		`{"name":"x","percent_off":100,"duration":"forever","duration_periods":2}`, `{"code":"WELCOME10","name":"x","percent_off":100,"duration":"once"}`,
		`{"code":"a b","name":"x","percent_off":100,"duration":"once"}`} {
		h.call(400, "POST", "/v1/coupons", body)
	}
	// Two payments 10% off, then the full price.
	id := h.subscribe(`,"coupon":"welcome10"`)
	h.run()
	o := h.get(id)
	if o["coupon_id"] != ten["id"] || o["coupon_periods_left"] != 1.0 {
		t.Fatalf("%v", o)
	}
	h.goTo("2027-02-11T10:00:00+05:30")
	h.goTo("2027-03-11T10:00:00+05:30")
	c := h.charges(id)
	if len(c) != 3 || c[0].Amount != 44910 || c[1].Amount != 44910 || c[2].Amount != 49900 || len(c[0].Lines) != 2 || c[0].Lines[1].Description != "Discount: Welcome" {
		t.Fatalf("%+v", c)
	}
	if o = h.get(id); o["coupon_id"] != nil {
		t.Fatalf("the coupon ended: %v", o)
	}

	// A fixed amount, for every payment; never more than the price. Given and taken away later.
	off := h.call(201, "POST", "/v1/coupons", `{"name":"Big","amount_off":60000,"currency":"INR","duration":"forever"}`)["id"].(string)
	path := "/v1/subscriptions/" + id
	h.call(200, "PATCH", path, fmt.Sprintf(`{"coupon":%q}`, off))
	h.goTo("2027-04-11T10:00:00+05:30")
	if c = h.charges(id); c[3].Amount != 0 || c[3].Status != ChargePaid {
		t.Fatalf("%+v", c[3])
	}
	h.call(200, "PATCH", path, `{"coupon":null}`)
	h.goTo("2027-05-11T10:00:00+05:30")
	if c = h.charges(id); c[4].Amount != 49900 {
		t.Fatalf("%+v", c[4])
	}

	// The limit holds when redemptions race.
	var wg sync.WaitGroup
	results := make([]map[string]any, 4)
	for i := range results {
		wg.Go(func() {
			results[i] = h.call(0, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},"coupon":"WELCOME10"}`, h.customer, h.plan))
		})
	}
	wg.Wait()
	ok := 0
	for _, r := range results {
		if r["error"] == nil {
			ok++
		}
	}
	if got := h.call(200, "GET", "/v1/coupons/"+ten["id"].(string), ""); ok != 2 || got["times_redeemed"] != 3.0 {
		t.Fatalf("%d redeemed, coupon %v", ok, got)
	}
	// The same coupon again is refused; one given to a subscription nobody approves is given back.
	h.call(400, "PATCH", path, fmt.Sprintf(`{"coupon":%q}`, ten["id"]))
	once := h.call(201, "POST", "/v1/coupons", `{"name":"Once","percent_off":500,"duration":"once","max_redemptions":1}`)["id"].(string)
	h.call(201, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},"coupon":%q}`, h.customer, h.plan, once))
	h.wait(31 * 24 * time.Hour) // not approved: cancelled
	if got := h.call(200, "GET", "/v1/coupons/"+once, ""); got["times_redeemed"] != 0.0 {
		t.Fatalf("%v", got)
	}
	h.call(200, "PATCH", "/v1/coupons/"+off, `{"active":false}`)
	if e := h.call(400, "PATCH", path, fmt.Sprintf(`{"coupon":%q}`, off)); e["error"] == nil {
		t.Fatal("an inactive coupon was given")
	}
	if l := h.call(200, "GET", "/v1/coupons?active=true", "")["data"].([]any); len(l) != 2 { // Welcome and Once
		t.Fatalf("%v", l)
	}
}

// A coupon says where it can be used: one for payment pages only is refused on a subscription, and
// a page coupon needs a code.
func TestCouponAppliesTo(t *testing.T) {
	h := newHarness(t)
	pages := h.call(201, "POST", "/v1/coupons", `{"code":"page10","name":"Pages","percent_off":1000,"duration":"once","applies_to":["payment_pages"]}`)
	if fmt.Sprint(pages["applies_to"]) != "[payment_pages]" {
		t.Fatalf("%v", pages)
	}
	if e := h.call(400, "POST", "/v1/subscriptions", fmt.Sprintf(`{"customer_id":%q,"plan_id":%q,"method":{"type":"upi"},"coupon":"PAGE10"}`, h.customer, h.plan)); e["error"] == nil {
		t.Fatal("a coupon for payment pages was given to a subscription")
	}
	for _, body := range []string{`{"name":"x","percent_off":100,"duration":"once","applies_to":["payment_pages"]}`,
		`{"code":"OK1","name":"x","percent_off":100,"duration":"once","applies_to":[]}`, `{"code":"OK2","name":"x","percent_off":100,"duration":"once","applies_to":["links"]}`} {
		h.call(400, "POST", "/v1/coupons", body)
	}
	plain := h.call(201, "POST", "/v1/coupons", `{"name":"No code","percent_off":100,"duration":"once"}`)
	if fmt.Sprint(plain["applies_to"]) != "[subscriptions]" {
		t.Fatalf("default applies_to: %v", plain)
	}
	h.call(400, "PATCH", "/v1/coupons/"+plain["id"].(string), `{"applies_to":["payment_pages"]}`)
	both := h.call(200, "PATCH", "/v1/coupons/"+pages["id"].(string), `{"applies_to":["subscriptions","payment_pages","subscriptions"]}`)
	if fmt.Sprint(both["applies_to"]) != "[subscriptions payment_pages]" {
		t.Fatalf("%v", both)
	}
	h.subscribe(`,"coupon":"page10"`)
}

// A key for subscriptions only cannot make or change codes that reduce payment page orders.
func TestPageCouponsNeedPageScope(t *testing.T) {
	h := newHarness(t)
	as := func(want int, method, path, body string, scopes ...string) {
		t.Helper()
		p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: h.sc.TenantID, Environment: h.sc.Environment, Scopes: scopes}
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(httpx.WithPrincipal(h.ctx, p)))
		if w.Code != want {
			t.Fatalf("%s %s %v: %d %s", method, path, scopes, w.Code, w.Body)
		}
	}
	free := `{"code":"FREE","name":"Free","percent_off":10000,"duration":"once","applies_to":["payment_pages"]}`
	as(403, "POST", "/v1/coupons", free, auth.ScopeMandatesWrite)
	as(201, "POST", "/v1/coupons", free, auth.ScopeMandatesWrite, auth.ScopePaymentLinksWrite)
	sub := h.call(201, "POST", "/v1/coupons", `{"code":"SUB5","name":"Five","percent_off":500,"duration":"once"}`)["id"].(string)
	as(403, "PATCH", "/v1/coupons/"+sub, `{"applies_to":["payment_pages"]}`, auth.ScopeMandatesWrite)
	as(200, "PATCH", "/v1/coupons/"+sub, `{"name":"Five off"}`, auth.ScopeMandatesWrite)
	both := h.call(201, "POST", "/v1/coupons", `{"code":"BOTH","name":"Both","percent_off":500,"duration":"once","applies_to":["subscriptions","payment_pages"]}`)["id"].(string)
	as(403, "PATCH", "/v1/coupons/"+both, `{"active":true}`, auth.ScopeMandatesWrite)
	as(200, "PATCH", "/v1/coupons/"+both, `{"active":true}`, auth.ScopeMandatesWrite, auth.ScopePaymentsWrite)
}
