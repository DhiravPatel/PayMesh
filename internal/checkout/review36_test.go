package checkout

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// createPortalAs calls POST /v1/customer_portal/sessions as a restricted key with scopes.
func (h *harness) createPortalAs(customer string, scopes ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest("POST", "/v1/customer_portal/sessions", strings.NewReader(`{"customer":"`+customer+`"}`))
	r.Header.Set("Content-Type", "application/json")
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", KeyID: "key_review36", TenantID: h.s.TenantID,
		Environment: h.s.Environment, Scopes: scopes}
	r = r.WithContext(httpx.WithPrincipal(r.Context(), p))
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	return w
}

// portalBody opens a portal URL in a browser that keeps cookies and returns the page.
func (h *harness) portalBody(link string) string {
	h.t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		h.t.Fatal(err)
	}
	w := h.browser(true).get(u.RequestURI())
	if w.Code != http.StatusOK {
		h.t.Fatalf("portal: %d", w.Code)
	}
	return w.Body.String()
}

// Review 36, defect: POST /v1/customer_portal/sessions required only customers:write, but the
// link it returns hands its holder each subscription's page (where the customer can cancel; the
// subscriptions API gives manage_url only to mandates:write callers) and the payment history with
// receipts (payments:read). A restricted key with customers:write alone could cancel any
// customer's subscription or read their payments through a portal it opened itself.
func TestReview36PortalCreateNeedsTheScopesItHandsOut(t *testing.T) {
	h := newHarness(t)
	asha := h.newCustomer("asha@example.com")
	for name, scopes := range map[string][]string{
		"customers:write only":       {auth.ScopeCustomersWrite},
		"without mandates:write":     {auth.ScopeCustomersWrite, auth.ScopePaymentsRead},
		"without payments:read":      {auth.ScopeCustomersWrite, auth.ScopeMandatesWrite},
		"without customers:write":    {auth.ScopePaymentsRead, auth.ScopeMandatesWrite},
		"customers:* and mandates:*": {"customers:*", "mandates:*"},
	} {
		if w := h.createPortalAs(asha, scopes...); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := h.createPortalAs(asha, auth.ScopeCustomersWrite, auth.ScopePaymentsRead, auth.ScopeMandatesWrite); w.Code != http.StatusCreated {
		t.Fatalf("all scopes: %d %s", w.Code, w.Body)
	}
}

// Review 36, defect: the portal linked every invoice and credit note to its page, which shows the
// buyer's name, tax number and address. GET /v1/invoices gives that URL only to callers with
// customers:read_pii; a portal opened by a caller without it handed the page out anyway.
func TestReview36PortalInvoiceLinksNeedPII(t *testing.T) {
	h := newHarness(t)
	asha := h.newCustomer("asha@example.com")
	inv := "inv_" + ids.ULIDAt(h.svc.now())
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO invoices (id, tenant_id, environment, kind, status, payment_id, customer_id, currency, amount)
			VALUES ($1,$2,$3,'invoice','draft',$4,$5,'INR',45000)`, inv, h.s.TenantID, h.s.Environment, ids.New(ids.Payment), asha)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	link := func(scopes ...string) string {
		t.Helper()
		w := h.createPortalAs(asha, scopes...)
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		var o struct{ URL string }
		if err := json.Unmarshal(w.Body.Bytes(), &o); err != nil {
			t.Fatal(err)
		}
		return o.URL
	}
	base := []string{auth.ScopeCustomersWrite, auth.ScopePaymentsRead, auth.ScopeMandatesWrite}
	body := h.portalBody(link(base...))
	if !strings.Contains(body, "Invoices") || !strings.Contains(body, "₹450.00") {
		t.Fatalf("the invoice is not listed")
	}
	if strings.Contains(body, "/checkout/invoice/"+inv) {
		t.Fatalf("a portal opened without customers:read_pii links the invoice page")
	}
	if body := h.portalBody(link(append(base, auth.ScopeCustomersPII)...)); !strings.Contains(body, "/checkout/invoice/"+inv) {
		t.Fatalf("a portal opened with customers:read_pii does not link the invoice page")
	}
}

// Review 36, defect: the portal listed authorized payments (a hold that may still be released) as
// "Paid" with a receipt link that only answers 404 (receipts are for succeeded payments), and a
// succeeded payment with its requested amount rather than what was captured.
func TestReview36PortalPaymentAmounts(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	asha := h.newCustomer("asha@example.com")
	card := &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{}}
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 10018, Currency: "INR", OrderID: "ord_r36_hold", Method: card, Confirm: true,
		CaptureMethod: sdk.CaptureManual, Customer: &payments.CustomerParams{ID: asha}, Description: "Held order",
		ReturnURL: "https://shop.example/return"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != "authorized" {
		t.Skipf("sandbox did not authorize: %s", p.Status)
	}
	ps, err := h.svc.CreatePortalSession(h.ctx, h.s, CreatePortalParams{Customer: asha}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := h.portalBody(ps.URL)
	if !strings.Contains(body, "Held order") {
		t.Fatalf("the held payment is not listed")
	}
	if strings.Contains(body, "/checkout/receipt/"+p.ID) || strings.Contains(body, "<td>Paid</td>") {
		t.Fatalf("an authorized payment is shown as paid with a receipt")
	}

	// Captured in part: the page shows what was charged.
	amount := int64(5000)
	c, err := h.e.Capture(h.ctx, h.s, p.ID, &amount, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "succeeded" {
		t.Skipf("capture: %s", c.Status)
	}
	ps, err = h.svc.CreatePortalSession(h.ctx, h.s, CreatePortalParams{Customer: asha}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body = h.portalBody(ps.URL)
	if !strings.Contains(body, "₹50.00") || strings.Contains(body, "₹100.18") {
		t.Fatalf("a partly captured payment does not show what was charged")
	}
	if !strings.Contains(body, "/checkout/receipt/"+p.ID) {
		t.Fatalf("the captured payment has no receipt")
	}
}

// Review 36, defect: expires_in was converted to a time.Duration before the bounds check, so a
// huge value overflowed and could wrap into the allowed range (3600 + 2^55 seconds became an hour).
func TestReview36PortalExpiresInOverflow(t *testing.T) {
	h := newHarness(t)
	asha := h.newCustomer("asha@example.com")
	for _, n := range []int{3600 + 1<<55, -(1 << 62), 1 << 62} {
		_, err := h.svc.CreatePortalSession(h.ctx, h.s, CreatePortalParams{Customer: asha, ExpiresIn: ptr(n)}, nil)
		if ae, ok := apierr.As(err); !ok || ae.Param != "expires_in" {
			t.Errorf("expires_in %d: %v", n, err)
		}
	}
}
