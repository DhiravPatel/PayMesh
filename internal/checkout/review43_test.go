package checkout

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Review 43, defect: a percentage that rounds to nothing on a small order (0.01% of ₹49) was applied as
// a discount of ₹0.00: the order named the coupon and, once paid, used up one of its redemptions
// without taking anything off.
func TestReview43CouponThatTakesNothingOff(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 4900}}})
	h.coupon("TINY", 1, 0, "max_redemptions = 1")
	if _, status, body := h.order(p, url.Values{"coupon": {"TINY"}}); status != 422 || !strings.Contains(body, "cannot be used for this order") {
		t.Fatalf("%d %s", status, body)
	}
	if n := h.count(`SELECT count(*) FROM payment_page_orders`); n != 0 {
		t.Fatalf("%d orders", n)
	}
	// On a larger order the same code takes something off.
	big := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 1000000}}})
	cs, status, body := h.order(big, url.Values{"coupon": {"TINY"}})
	if status != http.StatusSeeOther || h.session(cs).Amount != 999900 {
		t.Fatalf("%d %s", status, body)
	}
}
