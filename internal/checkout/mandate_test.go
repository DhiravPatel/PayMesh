package checkout

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

func (h *harness) createMandate(returnURL string) *payments.MandateObject {
	h.t.Helper()
	name, email, phone := "Asha", "asha@example.com", "+919999999999"
	var cu *customers.Customer
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) (err error) {
		cu, err = h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name, Email: &email, Phone: &phone})
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	end := time.Now().AddDate(1, 0, 0)
	m, err := h.e.CreateMandate(h.ctx, h.s, payments.CreateMandateParams{CustomerID: cu.ID, Method: sdk.PaymentMethod{Type: sdk.MethodUPI},
		AmountRule: "max", MaxAmount: 49900, Currency: "INR", Frequency: "monthly", EndAt: &end, ReturnURL: returnURL})
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func TestMandatePage(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	m := h.createMandate("")
	path := "/checkout/mandate/" + m.ID
	if m.Status != sdk.MandateRequiresCustomerAction || !strings.HasPrefix(m.CheckoutURL, testBase+path+"?token=") {
		t.Fatalf("mandate %s, checkout_url %q", m.Status, m.CheckoutURL)
	}
	token := h.e.PageToken(m.ID)
	b := h.browser(true)
	w := b.get(strings.TrimPrefix(m.CheckoutURL, testBase))
	b.wantPage(w, path, "Approve recurring payments")
	for _, want := range []string{"Up to", "499.00", "Every month", "Until", "/sandbox/"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("page without %q: %s", want, w.Body)
		}
	}

	// Status for page.js: only with the token or the cookie.
	st := h.do("GET", path+"/status", nil, map[string]string{"PayMesh-Client-Secret": token})
	if st.Code != 200 || !strings.Contains(st.Body.String(), `"status":"requires_customer_action"`) || !strings.Contains(st.Body.String(), `"type":"redirect"`) ||
		strings.Contains(st.Body.String(), "cus_") {
		t.Errorf("status: %d %s", st.Code, st.Body)
	}
	for _, target := range []string{path, path + "?token=nope", path + "/status", path + "/provider/open"} {
		if w := h.do("GET", target, nil, nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "499") {
			t.Errorf("%s without a token: %d", target, w.Code)
		}
	}

	// A provider that approves in its own SDK.
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE mandates SET next_action=$2 WHERE id=$1 AND tenant_id=$3`, m.ID,
			`{"type":"sdk_handoff","sdk_handoff":{"provider":"razorpay","client_payload":{"order_id":"order_1"}}}`, h.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.wantPage(b.get(path), path, "Continue to Razorpay")
	w = b.get(path + "/provider/open")
	b.wantPage(w, path+"/provider/open", "Opening Razorpay")
	if body := html.UnescapeString(w.Body.String()); !strings.Contains(body, `data-done="`+path+`/done"`) || strings.Contains(body, token) {
		t.Errorf("provider page: %s", body)
	}

	// The customer comes back (Cashfree posts) before and after approving.
	b.wantPage(b.post(path+"/done", nil), path, "Approve recurring payments")
	if _, err := h.sbx.SimAct(h.ctx, m.ProviderMandateID, "approve"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	b.wantPage(b.get(path+"/done"), path, "Recurring payments approved")
	b.wantPage(b.get(path+"/provider/open"), path, "Recurring payments approved")
	if got, err := h.e.GetMandate(h.ctx, h.s, m.ID); err != nil || got.Status != sdk.MandateActive || got.CheckoutURL != "" {
		t.Errorf("approved mandate: %+v %v", got, err)
	}

	// With a return_url the customer goes on to the merchant.
	m = h.createMandate("https://shop.example/subscribed?plan=1")
	if _, err := h.sbx.SimAct(h.ctx, m.ProviderMandateID, "decline"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	path = "/checkout/mandate/" + m.ID
	fb := h.browser(true)
	w = fb.get(path + "/done") // declined: they can try again
	fb.wantPage(w, path, "The last try did not work")
	if !strings.Contains(html.UnescapeString(w.Body.String()), "https://shop.example/subscribed?mandate_id="+m.ID+"&plan=1&status=requires_customer_action") {
		t.Errorf("no way back to the merchant: %s", w.Body)
	}
	if w := h.do("POST", path+"/start", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("start without the token: %d", w.Code)
	}
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE operations SET created_at = created_at - interval '2 minutes' WHERE target_id=$1`, m.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w = fb.post(path+"/start", url.Values{"token": {h.e.PageToken(m.ID)}})
	fb.wantPage(w, path, "/sandbox/")
	again, err := h.e.GetMandate(h.ctx, h.s, m.ID)
	if err != nil || again.ProviderMandateID == m.ProviderMandateID || !strings.Contains(w.Body.String(), `data-action-ref="redirect:mdt_`) {
		t.Fatalf("second set-up: %+v %v", again, err)
	}
	if _, err := h.sbx.SimAct(h.ctx, again.ProviderMandateID, "approve"); err != nil {
		t.Fatal(err)
	}
	h.advance(5 * time.Second)
	w = h.do("GET", path+"/done", nil, nil)
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "https://shop.example/subscribed?mandate_id="+m.ID+"&plan=1&status=active" {
		t.Errorf("return: %d %s", w.Code, loc)
	}
}
