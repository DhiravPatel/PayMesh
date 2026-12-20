package checkout

import (
	"html"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
)

// setHandoff makes a payment wait for a provider's browser SDK.
func (h *harness) setHandoff(paymentID, provider string) {
	h.t.Helper()
	na := `{"type":"sdk_handoff","sdk_handoff":{"provider":"` + provider + `","client_payload":{"key":"rzp_test_1","order_id":"order_1","name":"A \"quoted\" <shop>"}}}`
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE payments SET next_action=$2 WHERE id=$1 AND tenant_id=$3`, paymentID, na, h.s.TenantID)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

// The hosted pages hand a payment to the provider's SDK on a page without any secret, whose
// scripts cannot call PayMesh.
func TestProviderPage(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	clean := "/checkout/" + cs.ID
	b := h.browser(true)
	w := b.get(clean + "?client_secret=" + cs.ClientSecret)
	b.wantPage(b.post(clean+"/pay", url.Values{"client_secret": {formSecret(t, w)}, "method": {"upi"}, "upi_flow": {"qr"}}), clean, "Scan to pay with UPI")
	payment := h.session(cs.ID).PaymentID
	h.setHandoff(payment, "razorpay")

	open := clean + "/provider/open"
	w = b.get(clean)
	b.wantPage(w, clean, "Continue to Razorpay")
	if !strings.Contains(w.Body.String(), `href="`+open+`" data-auto-continue`) {
		t.Fatalf("no link to the provider page: %s", w.Body)
	}
	w = b.get(open)
	b.wantPage(w, open, "Opening Razorpay")
	body := html.UnescapeString(w.Body.String())
	if !strings.Contains(body, `"order_id":"order_1"`) || !strings.Contains(body, `data-back="`+clean+`"`) ||
		!strings.Contains(body, `data-done="/checkout/return/att_`) || strings.Contains(body, cs.ClientSecret) {
		t.Fatalf("provider page: %s", body)
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, d := range []string{"connect-src", "frame-src", "form-action"} {
		if !strings.Contains(csp, "; "+d+" https://*.razorpay.com;") {
			t.Errorf("%s is not limited to the provider: %s", d, csp)
		}
	}
	if strings.Contains(csp, "cashfree") || w.Header().Get("Cross-Origin-Opener-Policy") != "same-origin-allow-popups" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", w.Header())
	}

	// Without the cookie or with a wrong secret: nothing.
	for _, target := range []string{open, open + "?client_secret=nope", "/checkout/pay/" + payment + "/provider/open"} {
		if w := h.do("GET", target, nil, nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "order_1") {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	// A browser that keeps no cookies gets there with the secret in the URL.
	nb := h.browser(false)
	w = nb.get(clean + "?client_secret=" + cs.ClientSecret)
	if !strings.Contains(html.UnescapeString(w.Body.String()), open+"?client_secret="+cs.ClientSecret) {
		t.Errorf("no link for a browser without cookies: %s", w.Body)
	}
	if w := nb.get(open + "?client_secret=" + cs.ClientSecret); !strings.Contains(w.Body.String(), "Opening Razorpay") {
		t.Errorf("provider page without cookies: %d", w.Code)
	}

	// The payment page opens it too.
	pb := h.browser(true)
	token := h.svc.engine.PageToken(payment)
	pb.wantPage(pb.get("/checkout/pay/"+payment+"?token="+token), "/checkout/pay/"+payment, "Continue to Razorpay")
	pb.wantPage(pb.get("/checkout/pay/"+payment+"/provider/open"), "/checkout/pay/"+payment+"/provider/open", "Opening Razorpay")

	// An SDK the hosted page does not know, and a payment that moved on.
	h.setHandoff(payment, "unknownpay")
	b.wantPage(b.get(open), clean, "cannot continue on this page")
	h.setHandoff(payment, "razorpay")
	h.sim(payment, "approve")
	b.wantPage(b.get(open), clean, "Payment successful")
}

// The error box of the handoff page has its own display, which would win over the hidden attribute:
// every customer saw "could not be opened" (found with a real Razorpay payment on 2026-12-20).
func TestHiddenElementsStayHidden(t *testing.T) {
	css, err := os.ReadFile("assets/page.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "[hidden] { display: none !important; }") {
		t.Fatal("page.css must hide [hidden] elements whatever their class says")
	}
}
