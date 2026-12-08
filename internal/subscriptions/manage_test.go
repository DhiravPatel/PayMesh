package subscriptions

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// visit opens the customer's subscription page as a browser without cookies.
func (h *harness) visit(id string) string {
	h.t.Helper()
	u, err := url.Parse(h.get(id)["manage_url"].(string))
	h.must(err)
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, httptest.NewRequest("GET", u.Path+"?"+u.RawQuery+"&cookie_check=1", nil))
	if w.Code == http.StatusSeeOther { // the cookie check
		next := w.Header().Get("Location")
		w = httptest.NewRecorder()
		h.mux.ServeHTTP(w, httptest.NewRequest("GET", next, nil))
	}
	if w.Code != 200 {
		h.t.Fatalf("page: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func (h *harness) post(id, action, how, token string) int {
	r := httptest.NewRequest("POST", "/checkout/subscription/"+id+"/"+action, strings.NewReader(url.Values{"token": {token}, "how": {how}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	return w.Code
}

func (h *harness) has(body string, want ...string) {
	h.t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			h.t.Fatalf("page without %q: %s", s, body)
		}
	}
}

func TestCustomerCancels(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	token := h.e.PageToken(id)
	body := h.visit(id)
	h.has(body, "Your subscription is active", "499.00", "Every month", "Next payment", "Paid", "/checkout/receipt/pay_", "end of the period you paid for")
	if strings.Contains(body, "Asha") || strings.Contains(body, "asha@") || strings.Contains(body, "cus_") {
		t.Fatal("personal data on the page")
	}
	if c := h.post(id, "cancel", "later", "wrong"); c != http.StatusNotFound {
		t.Fatalf("wrong token: %d", c)
	}
	h.post(id, "cancel", "now", token) // not what the page offers
	if o := h.status(id, StatusActive); o["cancel_at_period_end"] != false {
		t.Fatalf("%v", o)
	}
	if c := h.post(id, "cancel", "later", token); c != http.StatusSeeOther {
		t.Fatalf("cancel: %d", c)
	}
	if o := h.status(id, StatusActive); o["cancel_at_period_end"] != true || o["cancellation_reason"] != "requested_by_customer" {
		t.Fatalf("%v", o)
	}
	h.has(h.visit(id), "It ends on", "Keep my subscription")
	h.post(id, "keep", "", token)
	if o := h.status(id, StatusActive); o["cancel_at_period_end"] != false || o["cancellation_reason"] != nil || o["next_billing_at"] == nil {
		t.Fatalf("%v", o)
	}

	// The merchant's cancellation is theirs to take back.
	path := "/v1/subscriptions/" + id
	h.call(200, "POST", path+"/cancel", `{"at_period_end":true}`)
	h.post(id, "keep", "", token)
	if o := h.get(id); o["cancel_at_period_end"] != true {
		t.Fatalf("%v", o)
	}
	h.call(400, "PATCH", path, `{"cancel_at_period_end":true}`)
	if o := h.call(200, "PATCH", path, `{"cancel_at_period_end":false}`); o["cancel_at_period_end"] != false || o["cancellation_reason"] != nil {
		t.Fatalf("%v", o)
	}
	h.wait(31 * day)
	h.debits(2)

	// Switched off.
	h.system(`UPDATE tenants SET settings = settings || '{"subscription_self_cancel": false}' WHERE id=$1`, h.sc.TenantID)
	h.e.Tenants.Invalidate(h.sc.TenantID)
	if body := h.visit(id); strings.Contains(body, "Cancel subscription") {
		t.Fatal("cancel offered")
	}
	if c := h.post(id, "cancel", "later", token); c != http.StatusConflict {
		t.Fatalf("switched off: %d", c)
	}
}

// With a failed payment, cancelling ends the subscription and the payment is not tried again.
func TestCustomerCancelsAfterFailure(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailInsufficientFunds)
	h.has(h.visit(id), "did not go through", c.PayURL, "Your subscription ends now")
	h.post(id, "cancel", "now", h.e.PageToken(id))
	if o := h.status(id, StatusCancelled); o["cancellation_reason"] != "requested_by_customer" {
		t.Fatalf("%v", o)
	}
	h.wait(3 * day)
	h.debits(1)
	h.has(h.visit(id), "This subscription has ended", "Not charged")

	o := h.call(201, "POST", "/v1/subscriptions", `{"customer_id":"`+h.customer+`","plan_id":"`+h.plan+`","method":{"type":"upi"}}`)
	h.has(h.visit(o["id"].(string)), "Approve the payments", "/checkout/mandate/")
}
