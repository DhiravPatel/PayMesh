package checkout

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

func (h *harness) newCustomer(email string) string {
	h.t.Helper()
	name := "Asha"
	var id string
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		c, err := h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name, Email: &email})
		if c != nil {
			id = c.ID
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// savedCard stores a saved card of customer at connection conn.
func (h *harness) savedCard(customer, conn, last4 string) string {
	h.t.Helper()
	id := ids.New(ids.PaymentMethod)
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO payment_method_tokens (id, tenant_id, environment, customer_id, connection_id, type, token_kind, display,
			provider_token_enc) VALUES ($1,$2,$3,$4,$5,'card','provider_token',$6,'\x01')`, id, h.s.TenantID, h.s.Environment, customer, conn,
			`{"brand":"visa","last4":"`+last4+`","exp_month":4,"exp_year":2031}`)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// The portal shows one customer's payments and saved methods and lets them remove a method of their
// own. Its link moves the secret into a cookie, works until it expires or is revoked, and wrong or
// foreign secrets find nothing.
func TestCustomerPortal(t *testing.T) {
	h := newHarness(t)
	conn := h.addConn()
	actor := &audit.Event{TenantID: h.s.TenantID, Environment: "test", ActorType: audit.ActorSystem, ActorID: "test"}
	asha, ravi := h.newCustomer("asha@example.com"), h.newCustomer("ravi@example.com")
	card := h.savedCard(asha, conn, "4242")
	other := h.savedCard(ravi, conn, "1881")
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 45000, Currency: "INR", OrderID: "ord_portal_1", Method: upiMethod("intent", ""),
		Confirm: true, Customer: &payments.CustomerParams{ID: asha}, Description: "Annual plan"})
	if err != nil {
		t.Fatal(err)
	}
	h.sim(p.ID, "approve")
	if _, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 9900, Currency: "INR", OrderID: "ord_portal_2", Method: upiMethod("intent", ""),
		Confirm: true, Customer: &payments.CustomerParams{ID: ravi}, Description: "Ravi's order"}); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]CreatePortalParams{
		"no customer":          {},
		"unknown customer":     {Customer: "cus_00000000000000000000000000"},
		"too short":            {Customer: asha, ExpiresIn: ptr(60)},
		"too long":             {Customer: asha, ExpiresIn: ptr(3 * 86400)},
		"return url not https": {Customer: asha, ReturnURL: "http://shop.example/account"},
	} {
		if _, err := h.svc.CreatePortalSession(h.ctx, h.s, c, actor); err == nil {
			t.Errorf("%s: accepted", name)
		} else if _, ok := apierr.As(err); !ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	ps, err := h.svc.CreatePortalSession(h.ctx, h.s, CreatePortalParams{Customer: asha, ReturnURL: "https://shop.example/account"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if ps.URL == "" || !strings.Contains(ps.URL, "/portal/"+ps.ID+"?token=") || ps.ExpiresAt.Sub(ps.CreatedAt.Time) != time.Hour {
		t.Fatalf("session %+v", ps)
	}
	u, _ := url.Parse(ps.URL)
	token := u.Query().Get("token")
	b := h.browser(true)
	w := b.get(u.RequestURI())
	b.wantPage(w, "/portal/"+ps.ID, "Your account with")
	body := w.Body.String()
	for _, want := range []string{"Annual plan", "₹450.00", "Receipt", "/checkout/receipt/" + p.ID, "Visa ending 4242", "as***@example.com",
		"Return to", "https://shop.example/account"} {
		if !strings.Contains(body, want) {
			t.Errorf("portal lacks %q", want)
		}
	}
	for _, foreign := range []string{"Ravi's order", "1881", "ravi@"} {
		if strings.Contains(body, foreign) {
			t.Errorf("portal shows another customer's %q", foreign)
		}
	}

	// Removing: a foreign method is not found, the customer's own goes, a second time says so.
	remove := func(pmt, secret string) *http.Response {
		t.Helper()
		w := h.do("POST", "/portal/"+ps.ID+"/methods/"+pmt+"/remove", strings.NewReader(url.Values{"token": {secret}}.Encode()),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		return w.Result()
	}
	if r := remove(card, "wrong-secret"); r.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong secret: %d", r.StatusCode)
	}
	if r := remove(other, token); r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "done=gone") {
		t.Fatalf("another customer's method: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if r := remove(card, token); r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "done=removed") {
		t.Fatalf("remove: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	var status string
	var audited int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		if err := tx.QueryRow(h.ctx, `SELECT status FROM payment_method_tokens WHERE id = $1`, other).Scan(&status); err != nil {
			return err
		}
		if status != "active" {
			t.Errorf("another customer's method is %s", status)
		}
		if err := tx.QueryRow(h.ctx, `SELECT status FROM payment_method_tokens WHERE id = $1`, card).Scan(&status); err != nil {
			return err
		}
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment_method.detached' AND object_id = $1
			AND details->>'via' = 'customer_portal'`, card).Scan(&audited)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "detached" || audited != 1 {
		t.Fatalf("removed method %s, %d audit rows", status, audited)
	}
	if ev := h.events(card); len(ev) != 1 || ev[0] != "payment_method.detached" {
		t.Fatalf("events of the removed method %v", ev)
	}

	// Another customer's link, a revoked link and an expired link.
	page := func(link string) int {
		t.Helper()
		lu, _ := url.Parse(link)
		return h.browser(true).get(lu.RequestURI()).Code
	}
	if code := page("/portal/" + ps.ID + "?token=" + url.QueryEscape("x"+token[1:])); code != http.StatusNotFound {
		t.Fatalf("wrong secret: %d", code)
	}
	if _, err := h.svc.ExpirePortalSession(h.ctx, h.s, ps.ID, actor); err != nil {
		t.Fatal(err)
	}
	if code := page(ps.URL); code != http.StatusGone {
		t.Fatalf("revoked link: %d", code)
	}
	short, err := h.svc.CreatePortalSession(h.ctx, h.s, CreatePortalParams{Customer: asha, ExpiresIn: ptr(300)}, actor)
	if err != nil {
		t.Fatal(err)
	}
	h.offset.Store(int64(6 * time.Minute))
	if code := page(short.URL); code != http.StatusGone {
		t.Fatalf("expired link: %d", code)
	}
	if _, err := h.svc.ExpirePortalSession(h.ctx, h.s, "cps_00000000000000000000000000", actor); !isCode(err, "resource_missing") {
		t.Fatalf("unknown session: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// Without its secret and cookie the portal asks to be opened again, in its own words.
func TestCustomerPortalLost(t *testing.T) {
	h := newHarness(t)
	if w := h.browser(false).get("/portal/cps_00000000000000000000000000"); w.Code != http.StatusNotFound ||
		!strings.Contains(w.Body.String(), "Open your account page again") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// Phase 60: with allow_details_update the customer replaces their own details. The page shows the
// stored ones masked, fields left empty stay, a wrong value says what is wrong, and a change is audited
// and sent as customer.updated without personal data. Without it there is no form and no route.
func TestCustomerPortalDetails(t *testing.T) {
	h := newHarness(t)
	actor := &audit.Event{TenantID: h.s.TenantID, Environment: "test", ActorType: audit.ActorSystem, ActorID: "test"}
	asha := h.newCustomer("asha@example.com")
	open := func(allow bool) (*PortalSessionObject, string) {
		t.Helper()
		ps, err := h.svc.CreatePortalSession(h.ctx, h.s, CreatePortalParams{Customer: asha, AllowDetailsUpdate: allow}, actor)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(ps.URL)
		return ps, u.Query().Get("token")
	}
	post := func(id string, form url.Values) *http.Response {
		t.Helper()
		return h.do("POST", "/portal/"+id+"/details", strings.NewReader(form.Encode()),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"}).Result()
	}

	plain, plainToken := open(false)
	if plain.AllowDetailsUpdate || plain.Status != "open" {
		t.Fatalf("plain session %+v", plain)
	}
	if body := h.browser(true).get(strings.TrimPrefix(plain.URL, testBase)).Body.String(); strings.Contains(body, "Your details") {
		t.Fatal("a link without allow_details_update shows the form")
	}
	if r := post(plain.ID, url.Values{"token": {plainToken}, "email": {"x@example.com"}}); r.StatusCode != http.StatusNotFound {
		t.Fatalf("details through a link that does not allow them: %d", r.StatusCode)
	}

	ps, token := open(true)
	b := h.browser(true)
	body := b.get(strings.TrimPrefix(ps.URL, testBase)).Body.String()
	for _, want := range []string{"Your details", "(now as***@example.com)", "(now A.)", `name="tax_id"`, `value="IN"`} {
		if !strings.Contains(body, want) {
			t.Errorf("details form lacks %q", want)
		}
	}
	if r := post(ps.ID, url.Values{"token": {"wrong"}, "email": {"x@example.com"}}); r.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong secret: %d", r.StatusCode)
	}
	for problem, form := range map[string]url.Values{
		"nothing": {},
		"email":   {"email": {"not an address"}},
		"phone":   {"phone": {"12"}},
		"tax_id":  {"tax_id": {"NOTAGSTIN"}},
		"address": {"city": {"Pune"}},
	} {
		form.Set("token", token)
		r := post(ps.ID, form)
		if r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "problem="+problem) {
			t.Errorf("%s: %d %s", problem, r.StatusCode, r.Header.Get("Location"))
		}
	}
	if body := b.get("/portal/" + ps.ID + "?problem=email").Body.String(); !strings.Contains(body, portalProblems["email"]) {
		t.Error("the page does not say what was wrong")
	}
	if n := len(h.events(asha)); n != 0 {
		t.Fatalf("refused changes sent %d events", n)
	}

	r := post(ps.ID, url.Values{"token": {token}, "email": {"Asha.New@Example.com"}, "phone": {"+91 98765 43210"}, "tax_id": {"27aapfu0939f1zv"},
		"line1": {"12 MG Road"}, "city": {"Pune"}, "state": {"Maharashtra"}, "postal_code": {"411001"}, "country": {"in"}})
	if r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "done=details") {
		t.Fatalf("save: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	var c *customers.Customer
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) (err error) { c, err = h.e.Customers.Get(h.ctx, tx, h.s, asha); return err }); err != nil {
		t.Fatal(err)
	}
	if c.Email != "asha.new@example.com" || c.Phone != "+919876543210" || c.TaxID != "27AAPFU0939F1ZV" || c.Name != "Asha" ||
		c.Address == nil || c.Address.Line1 != "12 MG Road" || c.Address.Country != "IN" {
		t.Fatalf("customer after the change: %+v %+v", c, c.Address)
	}
	if ev := h.events(asha); len(ev) != 1 || ev[0] != "customer.updated" {
		t.Fatalf("events %v", ev)
	}
	var payload, extra string
	var audited int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		if err := tx.QueryRow(h.ctx, `SELECT payload::text, coalesce(extra::text,'') FROM outbox_events WHERE object_id = $1`, asha).Scan(&payload, &extra); err != nil {
			return err
		}
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM audit_events WHERE action = 'customer.updated' AND object_id = $1
			AND details->>'via' = 'customer_portal' AND actor_id = $2`, asha, "customer_portal:"+ps.ID).Scan(&audited)
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "asha.new@") || strings.Contains(payload, "98765") || strings.Contains(payload, "27AAPFU0939F1ZV") ||
		!strings.Contains(extra, `"via": "customer_portal"`) || !strings.Contains(extra, `["address", "email", "phone", "tax_id"]`) {
		t.Fatalf("event payload %s extra %s", payload, extra)
	}
	if audited != 1 {
		t.Fatalf("%d audit rows", audited)
	}
	body = b.get("/portal/" + ps.ID + "?done=details").Body.String()
	if !strings.Contains(body, "Your details were saved.") || !strings.Contains(body, "(now as***@example.com)") || strings.Contains(body, "asha.new@example.com") {
		t.Fatalf("page after saving: %s", body)
	}

	// The merchant sees the customer's links, and which still work.
	if _, err := h.svc.ExpirePortalSession(h.ctx, h.s, plain.ID, actor); err != nil {
		t.Fatal(err)
	}
	all, more, err := h.svc.ListPortalSessions(h.ctx, h.s, asha, false, httpxPage(10, ""))
	if err != nil || more || len(all) != 2 || all[0].ID != ps.ID || all[0].Status != "open" || all[1].Status != "revoked" ||
		!all[0].AllowDetailsUpdate || all[0].LastUsedAt == nil || all[0].URL != "" {
		t.Fatalf("list %+v %v %v", all, more, err)
	}
	opened, _, err := h.svc.ListPortalSessions(h.ctx, h.s, asha, true, httpxPage(10, ""))
	if err != nil || len(opened) != 1 || opened[0].ID != ps.ID {
		t.Fatalf("open list %+v %v", opened, err)
	}
	page, more, err := h.svc.ListPortalSessions(h.ctx, h.s, asha, false, httpxPage(1, ""))
	if err != nil || !more || len(page) != 1 {
		t.Fatalf("first page %+v %v %v", page, more, err)
	}
	if page, more, err = h.svc.ListPortalSessions(h.ctx, h.s, asha, false, httpxPage(1, ps.ID)); err != nil || more || len(page) != 1 || page[0].ID != plain.ID {
		t.Fatalf("second page %+v %v %v", page, more, err)
	}
}

func httpxPage(limit int, after string) httpx.Page {
	return httpx.Page{Limit: limit, StartingAfter: after}
}
