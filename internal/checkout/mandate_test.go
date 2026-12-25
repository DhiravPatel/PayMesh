package checkout

import (
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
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
	// The SDK's end is the signed return link, which brings a browser without the cookie back in.
	body := html.UnescapeString(w.Body.String())
	if !strings.Contains(body, `data-done="`+path+`/done?rt=`) || strings.Contains(body, token) {
		t.Errorf("provider page: %s", body)
	}
	if i := strings.Index(body, `data-done="`); i >= 0 {
		done := body[i+len(`data-done="`):]
		done = done[:strings.IndexByte(done, '"')]
		if loc := h.do("GET", done, nil, nil).Header().Get("Location"); !strings.Contains(loc, "token="+token) {
			t.Errorf("the provider page's return link %s lands on %s", done, loc)
		}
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
	// The mandate id alone is no key: the merchant's return_url carries it. A browser without the
	// page cookie lands on the page that asks for the link again, and gets no token.
	w = h.do("GET", path+"/done", nil, nil)
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != testBase+path || len(w.Result().Cookies()) != 0 {
		t.Fatalf("unsigned return: %d %s %v", w.Code, loc, w.Result().Cookies())
	}
	h.e.Now = func() time.Time { return time.Now().Add(-payments.ReturnWindow - time.Minute) }
	old := strings.TrimPrefix(h.e.MandateReturnLink(m.ID, nil), testBase)
	h.e.Now = nil
	for _, bad := range []string{old, path + "/done?rt=" + url.QueryEscape("9999999999.forged"), strings.Replace(old, m.ID, ids.New(ids.Mandate), 1)} {
		if w := h.do("GET", bad, nil, nil); strings.Contains(w.Header().Get("Location"), "token=") {
			t.Fatalf("return link %s hands out the token: %s", bad, w.Header().Get("Location"))
		}
	}
	// The customer may approve days after the set-up was sent: the link lasts until the approval
	// deadline (and a little after), not just the two hours of a payment's.
	// (Checked on the signature: landing days later would expire this mandate.)
	approveBy := time.Now().Add(7 * 24 * time.Hour)
	week, err := url.Parse(h.e.MandateReturnLink(m.ID, &approveBy))
	if err != nil {
		t.Fatal(err)
	}
	rt := week.Query().Get(payments.ReturnParam)
	for _, c := range []struct {
		at   time.Time
		want bool
	}{{time.Now().Add(5 * 24 * time.Hour), true}, {approveBy.Add(30 * time.Minute), true}, {approveBy.Add(2 * time.Hour), false}} {
		h.e.Now = func() time.Time { return c.at }
		if got := h.e.CheckReturn(m.ID, rt); got != c.want {
			t.Errorf("mandate return link at %s: %v, want %v", c.at, got, c.want)
		}
	}
	h.e.Now = nil
	// A deadline past MaxApproval is capped.
	far := time.Now().Add(90 * 24 * time.Hour)
	capped, err := url.Parse(h.e.MandateReturnLink(m.ID, &far))
	if err != nil {
		t.Fatal(err)
	}
	exp, _, _ := strings.Cut(capped.Query().Get(payments.ReturnParam), ".")
	if limit := time.Now().Add(payments.MaxApproval + 2*time.Hour).Unix(); exp > strconv.FormatInt(limit, 10) || !h.e.CheckReturn(m.ID, capped.Query().Get(payments.ReturnParam)) {
		t.Errorf("a link for a deadline past MaxApproval: exp %s", exp)
	}
	signed := strings.TrimPrefix(h.e.MandateReturnLink(m.ID, nil), testBase)
	fb := h.browser(true)
	w = fb.get(signed) // declined: they can try again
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
