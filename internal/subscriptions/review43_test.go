package subscriptions

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
)

// Review 43, defect: a coupon for subscriptions and payment pages counted the uses that payments on
// payment pages hold only on the pages. A subscription took the last use of a coupon with
// max_redemptions 1 while a customer paid for an order with it; when that payment succeeded, the
// coupon had been used twice (the page's use was logged and not counted).
func TestReview43SubscriptionRespectsPageHolds(t *testing.T) {
	h := newHarness(t)
	cpn := h.call(201, "POST", "/v1/coupons", `{"code":"BOTH1","name":"Both","percent_off":1000,"duration":"once","max_redemptions":1,
		"applies_to":["subscriptions","payment_pages"]}`)["id"].(string)
	p, err := h.co.CreatePage(h.ctx, h.sc, checkout.CreatePageParams{Title: "Fee", Currency: "INR", AllowCoupons: true,
		CustomerFields: &checkout.CustomerFields{}, Items: []checkout.PageItemInput{{Name: "Fee", Amount: 10000}}}, nil)
	h.must(err)
	r := httptest.NewRequest("POST", "/page/"+p.Slug, strings.NewReader(url.Values{"coupon": {"both1"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	loc, _ := url.Parse(w.Header().Get("Location"))
	session := strings.TrimPrefix(loc.Path, "/checkout/")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(session, "cs_") {
		t.Fatalf("order: %d %s", w.Code, w.Body)
	}
	// The customer's payment waits for them: it holds the coupon's only use.
	h.p.mu.Lock()
	h.p.checkout = waiting
	h.p.mu.Unlock()
	h.must(h.pay(session))
	var held int
	h.must(h.d.TenantRead(h.ctx, h.sc, func(tx db.Tx) (err error) {
		held, err = checkout.HeldCoupon(h.ctx, tx, h.sc, cpn)
		return err
	}))
	if held != 1 {
		t.Fatalf("%d uses held", held)
	}
	if e := h.call(400, "POST", "/v1/subscriptions", `{"customer_id":"`+h.customer+`","plan_id":"`+h.plan+`","method":{"type":"upi"},"coupon":"BOTH1"}`); !strings.Contains(e["error"].(map[string]any)["message"].(string), "used up") {
		t.Fatalf("%v", e)
	}
	if got := h.call(200, "GET", "/v1/coupons/"+cpn, ""); got["times_redeemed"] != 0.0 {
		t.Fatalf("%v", got)
	}
}
