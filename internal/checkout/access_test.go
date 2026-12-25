package checkout

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
)

// browser follows redirects like a customer's browser. jar nil: cookies are refused.
type browser struct {
	h    *harness
	jar  *cookiejar.Jar
	hops []string // URLs requested by the last navigation; the last one is in the address bar
}

func (h *harness) browser(cookies bool) *browser {
	b := &browser{h: h}
	if cookies {
		b.jar, _ = cookiejar.New(nil)
	}
	return b
}

// open loads a URL in a fresh browser that keeps cookies.
func (h *harness) open(target string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.browser(true).get(target)
}

func (b *browser) get(target string) *httptest.ResponseRecorder {
	b.h.t.Helper()
	b.hops = nil
	return b.nav(http.MethodGet, target, nil)
}

func (b *browser) post(target string, form url.Values) *httptest.ResponseRecorder {
	b.h.t.Helper()
	b.hops = nil
	return b.nav(http.MethodPost, target, form)
}

func (b *browser) nav(method, target string, form url.Values) *httptest.ResponseRecorder {
	b.h.t.Helper()
	base, _ := url.Parse(testBase)
	u, err := base.Parse(target)
	if err != nil {
		b.h.t.Fatal(err)
	}
	b.hops = append(b.hops, u.String())
	if u.Host != base.Host {
		b.h.t.Fatalf("left the site: %v", b.hops)
	}
	if len(b.hops) > 6 {
		b.h.t.Fatalf("redirect loop: %v", b.hops)
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, u.RequestURI(), body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if b.jar != nil {
		for _, c := range b.jar.Cookies(u) {
			r.AddCookie(c)
		}
	}
	w := httptest.NewRecorder()
	b.h.mux.ServeHTTP(w, r)
	if b.jar != nil {
		b.jar.SetCookies(u, w.Result().Cookies())
	}
	if w.Code == http.StatusSeeOther {
		return b.nav(http.MethodGet, w.Header().Get("Location"), nil)
	}
	return w
}

func (b *browser) address() string { return strings.TrimPrefix(b.hops[len(b.hops)-1], testBase) }

func (b *browser) wantPage(w *httptest.ResponseRecorder, address, text string) {
	b.h.t.Helper()
	if w.Code != http.StatusOK || b.address() != address || !strings.Contains(w.Body.String(), text) {
		b.h.t.Fatalf("want %q at %s, got %d at %s (%v): %s", text, address, w.Code, b.address(), b.hops, w.Body)
	}
}

var formSecretRe = regexp.MustCompile(`name="client_secret" value="([^"]+)"`)

// formSecret is the value the method form would post.
func formSecret(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	m := formSecretRe.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatalf("no method form: %s", w.Body)
	}
	return m[1]
}

// ASVS V8.3.1: the client secret of a link does not stay in the address bar.
func TestSessionPageMovesSecretToCookie(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	clean := "/checkout/" + cs.ID
	link := clean + "?client_secret=" + url.QueryEscape(cs.ClientSecret)

	// First response: cookie and the cookie check, nothing cacheable.
	w := h.do("GET", link+"&utm_source=sms", nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("first hop: %d %v", w.Code, w.Header())
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Name != "pm_"+cs.ID || c[0].Path != clean || !c[0].HttpOnly || c[0].Secure || c[0].Domain != "" ||
		c[0].SameSite != http.SameSiteLaxMode || c[0].Value != cs.ClientSecret || c[0].MaxAge <= 0 {
		t.Fatalf("cookie %+v", c)
	}

	b := h.browser(true)
	w = b.get(link + "&utm_source=sms")
	b.wantPage(w, clean+"?utm_source=sms", "Choose how to pay")
	if len(b.hops) != 3 {
		t.Fatalf("hops %v", b.hops)
	}
	if !strings.Contains(w.Header().Get("Vary"), "Cookie") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", w.Header())
	}
	if strings.Contains(w.Body.String(), "?client_secret=") {
		t.Fatalf("secret in a URL of the page: %s", w.Body)
	}
	// The cookie lasts as long as the session, no longer.
	if c := w.Result().Cookies(); len(c) != 1 || c[0].MaxAge > int(defaultSessionTTL/time.Second) || c[0].MaxAge < int(defaultSessionTTL/time.Second)-60 {
		t.Fatalf("cookie lifetime %+v", c)
	}
	// Reload, back button, second tab; the link opened again skips the check.
	b.wantPage(b.get(clean), clean, "Choose how to pay")
	b.wantPage(b.get(link), clean, "Choose how to pay")
	if len(b.hops) != 2 {
		t.Fatalf("link opened again: %v", b.hops)
	}
	// Another payment in the same browser does not disturb the first.
	other := h.createSession()
	b.wantPage(b.get("/checkout/"+other.ID+"?client_secret="+other.ClientSecret), "/checkout/"+other.ID, "Choose how to pay")
	b.wantPage(b.get(clean), clean, "Choose how to pay")

	// A damaged link is refused even if the cookie is there; an unknown session looks the same as
	// one without a cookie.
	if w := b.get(clean + "?client_secret=nope"); w.Code != http.StatusNotFound {
		t.Fatalf("wrong secret: %d", w.Code)
	}
	for _, id := range []string{cs.ID, ids.New(ids.CheckoutSession)} {
		w := h.do("GET", "/checkout/"+id+"?a=1", nil, nil)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Open your payment link again") ||
			!strings.Contains(w.Body.String(), `data-kind="lost"`) || !strings.Contains(w.Body.String(), `data-reload-href="/checkout/`+id+`?a=1"`) {
			t.Fatalf("clean URL without a cookie: %d %s", w.Code, w.Body)
		}
	}
	// A wrong value (planted by a sibling host) does not hide the right one.
	w = h.do("GET", clean, nil, map[string]string{"Cookie": "pm_" + cs.ID + "=" + other.ClientSecret + "; pm_" + cs.ID + "=" + cs.ClientSecret})
	if w.Code != http.StatusOK {
		t.Fatalf("planted cookie: %d", w.Code)
	}

	// The form posts the secret and comes back to the clean URL.
	w = b.get(clean)
	w = b.post(clean+"/pay", url.Values{"client_secret": {formSecret(t, w)}, "method": {"upi"}, "upi_flow": {"qr"}})
	b.wantPage(w, clean, "Scan to pay with UPI")
	if len(b.hops) != 2 {
		t.Fatalf("form hops %v", b.hops)
	}
}

// A browser that refuses cookies can still pay, without a redirect loop.
func TestSessionPageWithoutCookies(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	b := h.browser(false)
	inPlace := "/checkout/" + cs.ID + "?client_secret=" + cs.ClientSecret + "&cookie_check=1"
	w := b.get("/checkout/" + cs.ID + "?client_secret=" + cs.ClientSecret)
	b.wantPage(w, inPlace, "Choose how to pay")
	if len(b.hops) != 2 {
		t.Fatalf("hops %v", b.hops)
	}
	// A rejected form shows the form again; a good one lands on the same page.
	if w := b.post("/checkout/"+cs.ID+"/pay", url.Values{"client_secret": {formSecret(t, w)}, "method": {"netbanking"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid form: %d", w.Code)
	}
	w = b.post("/checkout/"+cs.ID+"/pay", url.Values{"client_secret": {formSecret(t, w)}, "method": {"upi"}, "upi_flow": {"qr"}})
	b.wantPage(w, inPlace, "Scan to pay with UPI")
	h.sim(h.session(cs.ID).PaymentID, "approve")
	// "Check payment status now" keeps working.
	m := regexp.MustCompile(`data-reload-href="([^"]+)"`).FindStringSubmatch(w.Body.String())
	b.wantPage(b.get(strings.ReplaceAll(m[1], "&amp;", "&")), inPlace, "Payment successful")
	// If cookies work after all, the same URL is cleaned.
	b = h.browser(true)
	b.get(inPlace)
	b.wantPage(b.get(inPlace), "/checkout/"+cs.ID, "Payment successful")
}

// The page cookie, which a browser attaches by itself, must not authorise a payment (CSRF).
func TestPageCookieNeverPays(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	b := h.browser(true)
	b.get("/checkout/" + cs.ID + "?client_secret=" + cs.ClientSecret)
	for _, target := range []string{"/checkout/" + cs.ID + "/pay", "/checkout/" + cs.ID + "/pay?client_secret=" + cs.ClientSecret} {
		if w := b.post(target, url.Values{"method": {"upi"}, "upi_flow": {"qr"}}); w.Code != http.StatusNotFound {
			t.Fatalf("POST %s without the form secret: %d", target, w.Code)
		}
	}
	hdr := map[string]string{"Cookie": "pm_" + cs.ID + "=" + cs.ClientSecret, "Content-Type": "application/json", "Idempotency-Key": "k"}
	if w := h.do("POST", "/v1/checkout/sessions/"+cs.ID+"/pay", strings.NewReader(`{"payment_method":"upi"}`), hdr); w.Code != http.StatusUnauthorized {
		t.Fatalf("API pay with the cookie only: %d", w.Code)
	}
	if got := h.session(cs.ID); got.PaymentID != "" {
		t.Fatalf("payment created: %+v", got)
	}
}

func TestPaymentPageMovesTokenToCookie(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 45000, Currency: "INR", OrderID: "ord_page_1", Method: upiMethod("intent", ""), Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	clean, token := "/checkout/pay/"+p.ID, h.e.PageToken(p.ID)
	b := h.browser(true)
	w := b.get(strings.TrimPrefix(p.CheckoutURL, testBase))
	b.wantPage(w, clean, "Approve in your UPI app")
	if len(b.hops) != 3 || strings.Contains(w.Body.String(), "token=") || !strings.Contains(w.Body.String(), `data-poll-src="`+clean+`/status"`) {
		t.Fatalf("hops %v, page %s", b.hops, w.Body)
	}
	c := w.Result().Cookies()
	// left is measured after the page was served: under load it can be a few seconds short.
	if left := int(time.Until(p.ExpiresAt.Time) / time.Second); len(c) != 1 || c[0].Path != clean || c[0].MaxAge > left+10 || c[0].MaxAge < left-60 {
		t.Fatalf("cookie %+v, payment expires in %d s", c, left)
	}
	off := h.browser(false)
	off.wantPage(off.get(clean+"?token="+token), clean+"?cookie_check=1&token="+token, "Approve in your UPI app")

	// Status polls: header (page.js), cookie, and the query of pages opened before the upgrade.
	for name, hdr := range map[string]map[string]string{
		"header": {"PayMesh-Client-Secret": token}, "cookie": {"Cookie": "pm_" + p.ID + "=" + token}, "query": nil,
	} {
		target := clean + "/status"
		if name == "query" {
			target += "?token=" + token
		}
		if w := h.do("GET", target, nil, hdr); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), p.ID) {
			t.Fatalf("status with %s: %d %s", name, w.Code, w.Body)
		}
	}
	for _, hdr := range []map[string]string{nil, {"PayMesh-Client-Secret": "x", "Cookie": "pm_" + p.ID + "=" + token}, {"Cookie": "pm_" + p.ID + "=x"}} {
		if w := h.do("GET", clean+"/status", nil, hdr); w.Code != http.StatusNotFound {
			t.Fatalf("status with %v: %d", hdr, w.Code)
		}
	}

	// A pepper rotation: links and cookies signed with the previous key keep working, and the
	// browser moves on to the current one.
	h.e.PreviousTokenKey, h.e.TokenKey = h.e.TokenKey, []byte("page-token-key-rotated-0123456789")
	fresh := h.browser(true)
	for _, b := range []*browser{b, fresh} {
		w := b.get(clean + "?token=" + token)
		b.wantPage(w, clean, "Approve in your UPI app")
		if c := w.Result().Cookies(); len(c) != 1 || c[0].Value != h.e.PageToken(p.ID) {
			t.Fatalf("cookie after the rotation: %+v", c)
		}
	}
	h.e.PreviousTokenKey = nil
	b.wantPage(b.get(clean), clean, "Approve in your UPI app")
}

// PayMesh's own redirects set the cookie themselves; they work without cookies too.
func TestOwnRedirectsCarryTheCookie(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookies := range []bool{true, false} {
		b := h.browser(cookies)
		w := b.post(strings.TrimPrefix(l.URL, testBase), url.Values{})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Choose how to pay") || len(b.hops) != 3 {
			t.Fatalf("link (cookies %v): %d %v", cookies, w.Code, b.hops)
		}
		if strings.Contains(b.address(), "client_secret") == cookies {
			t.Fatalf("link (cookies %v) ends at %s", cookies, b.address())
		}
		p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 45000, Currency: "INR", OrderID: ids.New("ord_"), Method: upiMethod("intent", ""), Confirm: true})
		if err != nil {
			t.Fatal(err)
		}
		atts, err := h.e.Attempts(h.ctx, h.s, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		w = b.get(h.returnLink(atts[0].ID))
		if w.Code != http.StatusOK || !strings.HasPrefix(b.address(), "/checkout/pay/"+p.ID) || len(b.hops) != 3 || strings.Contains(b.address(), "token=") == cookies {
			t.Fatalf("return (cookies %v): %d %v", cookies, w.Code, b.hops)
		}
		// The attempt id alone is no key: without the signed link the browser needs the cookie.
		w = h.do("GET", "/checkout/return/"+atts[0].ID+"/done", nil, nil)
		if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != testBase+"/checkout/pay/"+p.ID || len(w.Result().Cookies()) != 0 {
			t.Fatalf("unsigned return: %d %s", w.Code, loc)
		}
		h.e.Now = func() time.Time { return time.Now().Add(-payments.ReturnWindow - time.Minute) }
		old := h.returnLink(atts[0].ID)
		h.e.Now = nil
		other, _ := url.Parse(h.returnLink(atts[0].ID))
		forged := "/checkout/return/" + atts[0].ID + "/done?rt=" + url.QueryEscape(strings.Replace(other.Query().Get("rt"), ".", "0.", 1))
		for _, bad := range []string{old, forged, "/checkout/return/" + atts[0].ID + "?rt=" + url.QueryEscape(other.Query().Get("rt")+"x")} {
			if w := h.do("GET", bad, nil, nil); strings.Contains(w.Header().Get("Location"), "token=") || len(w.Result().Cookies()) != 0 {
				t.Fatalf("return link %s hands out the token: %s", bad, w.Header().Get("Location"))
			}
		}
	}

	// A merchant return_url that names somebody else's payment page gets no cookie for it.
	victim := ids.New(ids.Payment)
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 45000, Currency: "INR", OrderID: "ord_steal", Method: upiMethod("intent", ""),
		ReturnURL: testBase + "/checkout/pay/" + victim + "?token=guess", Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	atts, _ := h.e.Attempts(h.ctx, h.s, p.ID)
	if w := h.do("GET", "/checkout/return/"+atts[0].ID, nil, nil); w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 0 {
		t.Fatalf("return_url to another payment page: %d %v", w.Code, w.Header())
	}
}

// Over https the cookie is Secure with the __Secure- prefix; a base path is part of every path.
func TestPageCookieSecureAndBasePath(t *testing.T) {
	s := &Service{baseURL: "https://pay.example/gw", https: true, log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
	id := ids.New(ids.CheckoutSession)
	p := s.sessionPage(id)
	verify := func(v string) error {
		if v != "good" {
			return db.ErrNotFound
		}
		return nil
	}
	w := httptest.NewRecorder()
	_, done, err := s.openPage(w, httptest.NewRequest("GET", "/checkout/"+id+"?client_secret=good", nil), p, verify)
	if err != nil || !done || w.Header().Get("Location") != "/gw/checkout/"+id+"?client_secret=good&cookie_check=1" {
		t.Fatalf("%v %v %v", done, err, w.Header())
	}
	c := w.Result().Cookies()[0]
	if c.Name != "__Secure-pm_"+id || !c.Secure || c.Path != "/gw/checkout/"+id {
		t.Fatalf("cookie %+v", c)
	}
	// A failing lookup is an error, not a missing cookie: the customer is told to reload.
	r := httptest.NewRequest("GET", "/checkout/"+id, nil)
	r.AddCookie(&http.Cookie{Name: c.Name, Value: "good"})
	boom := errors.New("database down")
	if _, _, err := s.openPage(httptest.NewRecorder(), r, p, func(string) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("lookup failure: %v", err)
	}
}

func TestPageCookieLifetime(t *testing.T) {
	now := time.Now()
	pay := func(st sm.PaymentStatus, left time.Duration) *payments.Object {
		return &payments.Object{Status: string(st), ExpiresAt: stamp.At(now.Add(left))}
	}
	for _, tc := range []struct {
		name   string
		status string
		left   time.Duration
		p      *payments.Object
		want   time.Duration
	}{
		{"open", StatusOpen, 20 * time.Minute, nil, 20 * time.Minute},
		{"payment outlives the session", StatusOpen, 2 * time.Minute, pay(sm.PaymentRequiresCustomerAction, 15*time.Minute), 15 * time.Minute},
		{"being confirmed after expiry", StatusOpen, -time.Minute, pay(sm.PaymentProcessing, -time.Minute), confirmingPageCookie},
		{"failed, may retry", StatusOpen, 9 * time.Minute, pay(sm.PaymentFailed, 20*time.Minute), 9 * time.Minute},
		{"complete", StatusComplete, 20 * time.Minute, pay(sm.PaymentSucceeded, 20*time.Minute), 0},
	} {
		if got := sessionCookieAge(&session{Status: tc.status, ExpiresAt: now.Add(tc.left)}, tc.p, now); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	s := &Service{}
	for in, want := range map[time.Duration]int{-time.Hour: 900, 0: 900, time.Hour: 3600, 90 * 24 * time.Hour: 7 * 86400} {
		w := httptest.NewRecorder()
		s.setPageCookie(w, s.paymentPage("pay_1"), "x", in)
		if got := w.Result().Cookies()[0].MaxAge; got != want {
			t.Errorf("Max-Age for %s: %d, want %d", in, got, want)
		}
	}
}

// ASVS V5.1.5: return_url only to the account's domains, at creation and again when the customer
// is sent back. A domain removed in between never stops a payment.
func TestReturnURLDomains(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	allow := func(domains string) {
		t.Helper()
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(h.ctx, `UPDATE tenants SET settings = jsonb_set(settings, '{return_url_domains}', $2::jsonb) WHERE id = $1`, h.s.TenantID, domains)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		h.e.Tenants.Invalidate(h.s.TenantID)
	}
	refused := func(what string, err error) {
		t.Helper()
		if !isCode(err, "invalid_request") || !strings.Contains(err.Error(), "return_url_domains") {
			t.Fatalf("%s: %v", what, err)
		}
	}
	card := &sdk.PaymentMethod{Type: sdk.MethodCard, Card: &sdk.CardMethod{}}
	const good, bad = "https://shop.example/return", "https://evil.example/return"
	allow(`["shop.example"]`)

	session := h.createSession()
	_, err := h.svc.CreateSession(h.ctx, h.s, CreateSessionParams{Amount: 100, Currency: "INR", OrderID: "o1", ReturnURL: bad})
	refused("session", err)
	link, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR", ReturnURL: good}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR", ReturnURL: bad}, nil)
	refused("link", err)
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 100, Currency: "INR", OrderID: "o2", Method: card, ReturnURL: good, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 100, Currency: "INR", OrderID: "o3", Method: card, ReturnURL: bad, Confirm: true})
	refused("payment", err)
	later, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 100, Currency: "INR", OrderID: "o4", Method: card, ReturnURL: good})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.e.Confirm(h.ctx, h.s, later.ID, payments.ConfirmParams{ReturnURL: bad})
	refused("confirm", err)
	_, err = h.e.CreateMandate(h.ctx, h.s, payments.CreateMandateParams{CustomerID: ids.New(ids.Customer), Method: *upiMethod("intent", ""),
		AmountRule: "max", MaxAmount: 100, Currency: "INR", Frequency: "monthly", ReturnURL: bad})
	refused("mandate", err)

	atts, err := h.e.Attempts(h.ctx, h.s, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w := h.do("GET", "/checkout/return/"+atts[0].ID, nil, nil); !strings.HasPrefix(w.Header().Get("Location"), good) {
		t.Fatalf("allowed return: %v", w.Header())
	}

	// The domain is removed: what exists still works, without sending anybody there.
	allow(`["other.example"]`)
	b := h.browser(true)
	w := b.get(h.returnLink(atts[0].ID))
	if w.Code != http.StatusOK || b.address() != "/checkout/pay/"+p.ID || strings.Contains(w.Body.String(), "shop.example") {
		t.Fatalf("return to a removed domain: %d %v %s", w.Code, b.hops, w.Body)
	}
	if _, err := h.e.Confirm(h.ctx, h.s, later.ID, payments.ConfirmParams{}); err != nil {
		t.Fatalf("confirm after the removal: %v", err)
	}
	for _, start := range []string{strings.TrimPrefix(link.URL, testBase), "/checkout/" + session.ID + "?client_secret=" + session.ClientSecret} {
		b := h.browser(true)
		var w *httptest.ResponseRecorder
		if strings.HasPrefix(start, "/pay/") {
			w = b.post(start, url.Values{})
		} else {
			w = b.get(start)
		}
		b.wantPage(w, b.address(), "Choose how to pay")
		clean := b.address()
		b.wantPage(b.post(clean+"/pay", url.Values{"client_secret": {formSecret(t, w)}, "method": {"upi"}, "upi_flow": {"qr"}}), clean, "Scan to pay with UPI")
		h.sim(h.session(strings.TrimPrefix(clean, "/checkout/")).PaymentID, "approve")
		w = b.get(clean)
		b.wantPage(w, clean, "Payment successful")
		if strings.Contains(w.Body.String(), "shop.example") {
			t.Fatalf("link to a removed domain: %s", w.Body)
		}
	}
	if got := (&pageView{tenant: &tenant.Tenant{Settings: tenant.Settings{ReturnURLDomains: []string{"shop.example"}}}}).allowedReturn(good); got != good {
		t.Fatalf("allowedReturn = %q", got)
	}
}

// A wrong client secret or page token counts as a failed authentication, once per request; opening
// a clean URL without one does not.
func TestWrongPageSecretsAreCounted(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	cs := h.createSession()
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 45000, Currency: "INR", OrderID: "ord_count_1", Method: upiMethod("intent", ""), Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	session, pay := "/checkout/"+cs.ID, "/checkout/pay/"+p.ID
	wrong := cs.ClientSecret[:len(cs.ClientSecret)-1] + "!"
	for _, c := range []struct {
		name, method, target string
		hdr                  map[string]string
		want                 float64
	}{
		{"session link", "GET", session + "?client_secret=" + url.QueryEscape(wrong), nil, 1},
		{"session cookies", "GET", session, map[string]string{"Cookie": "pm_" + cs.ID + "=x; pm_" + cs.ID + "=y"}, 1},
		{"session without secret", "GET", session, nil, 0},
		{"payment link", "GET", pay + "?token=x", nil, 1},
		{"payment without token", "GET", pay, nil, 0},
		{"status header", "GET", pay + "/status", map[string]string{"PayMesh-Client-Secret": "x"}, 1},
		{"status cookie", "GET", pay + "/status", map[string]string{"Cookie": "pm_" + p.ID + "=x"}, 1},
		{"status without token", "GET", pay + "/status", nil, 0},
		{"right link", "GET", session + "?client_secret=" + url.QueryEscape(cs.ClientSecret), nil, 0},
	} {
		before := authFailures.With("client_secret", "invalid_secret").Value()
		w := h.do(c.method, c.target, nil, c.hdr)
		if got := authFailures.With("client_secret", "invalid_secret").Value() - before; got != c.want {
			t.Errorf("%s (%d): counted %v, want %v", c.name, w.Code, got, c.want)
		}
	}
	for secret, want := range map[string]float64{wrong: 1, "": 0} {
		before := authFailures.With("client_secret", "invalid_secret").Value()
		h.browser(false).post(session+"/pay", url.Values{"client_secret": {secret}, "method": {"upi"}})
		if got := authFailures.With("client_secret", "invalid_secret").Value() - before; got != want {
			t.Errorf("form with secret %q: counted %v, want %v", secret, got, want)
		}
	}
}
