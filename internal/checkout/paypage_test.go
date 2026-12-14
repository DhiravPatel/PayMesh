package checkout

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
)

func (h *harness) newPage(p CreatePageParams) *PageObject {
	h.t.Helper()
	if p.Title == "" {
		p.Title = "Pottery workshop"
	}
	if p.Currency == "" {
		p.Currency = "INR"
	}
	o, err := h.svc.CreatePage(h.ctx, h.s, p, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

func (h *harness) page(id string) *PageObject {
	h.t.Helper()
	o, err := h.svc.GetPage(h.ctx, h.s, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return o
}

// order posts a page's form. It returns the session it opened, or the page shown instead.
func (h *harness) order(p *PageObject, form url.Values) (session string, code int, body string) {
	h.t.Helper()
	w := h.do("POST", "/page/"+p.Slug, strings.NewReader(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != http.StatusSeeOther {
		return "", w.Code, w.Body.String()
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	return strings.TrimPrefix(loc.Path, "/checkout/"), w.Code, ""
}

// orders calls the orders API as a key with the given scopes.
func (h *harness) orders(target string, scopes ...string) (int, []OrderObject) {
	h.t.Helper()
	w := h.as(target, scopes...)
	var out struct{ Data []OrderObject }
	_ = json.Unmarshal(w.body, &out)
	return w.code, out.Data
}

type answer struct {
	code int
	body []byte
}

func (h *harness) as(target string, scopes ...string) answer {
	h.t.Helper()
	pr := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", KeyID: "key_test", TenantID: h.s.TenantID, Environment: h.s.Environment, Scopes: scopes}
	r, _ := http.NewRequestWithContext(httpx.WithPrincipal(h.ctx, pr), "GET", target, nil)
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	return answer{w.Code, w.Body.Bytes()}
}

func n64(v int64) *int64 { return &v }
func nint(v int) *int    { return &v }

var workshop = CreatePageParams{Title: "Pottery workshop", Description: "Two hours.\nClay included.", ButtonText: "Book a place",
	SuccessMessage: "See you on Saturday!", ThemeColor: "#114488",
	Items: []PageItemInput{
		{Name: "Place", Amount: 150000, Required: true, MaxQuantity: nint(4), Stock: n64(5)},
		{Name: "Apron", Amount: 30000},
		{Name: "Donation", Amount: 10000, AmountType: AmountCustomerChoice, MinAmount: n64(5000)},
	},
	Fields: []PageField{
		{Key: "level", Label: "Your level", Type: "select", Options: []string{"Beginner", "Advanced"}, Required: true},
		{Key: "notes", Label: "Notes", Type: "textarea"},
	}}

// A customer orders items on a payment page and pays: the order records what they chose and entered,
// the page and its items count the sale, and the merchant sees the customer only when allowed to.
func TestPaymentPage(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(workshop)
	if p.URL != testBase+"/page/"+p.Slug || len(p.Slug) != pageSlugLen || p.Status != PageActive || len(p.Items) != 3 ||
		p.CustomerFields != (CustomerFields{Name: askRequired, Email: askRequired, Phone: askOptional}) {
		t.Fatalf("page %+v", p)
	}
	w := h.open("/page/" + p.Slug)
	body := w.Body.String()
	for _, want := range []string{"Pottery workshop", "<p>Two hours.</p>", "<p>Clay included.</p>", "Book a place", "₹1,500.00", "--pm-primary:#114488",
		`name="qty_` + p.Items[0].ID + `" type="number"`, `name="qty_` + p.Items[1].ID + `" type="checkbox"`, `name="amount_` + p.Items[2].ID + `"`,
		`autocomplete="email"`, "Beginner", "Test mode", "At least ₹50.00."} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	place, apron, gift := "qty_"+p.Items[0].ID, "qty_"+p.Items[1].ID, "amount_"+p.Items[2].ID
	good := func() url.Values {
		return url.Values{place: {"2"}, apron: {"1"}, gift: {"100.50"}, "name": {"Asha Rao"}, "email": {"asha@example.com"},
			"f_level": {"Beginner"}, "f_notes": {"I am <b>left</b>-handed"}}
	}
	for name, c := range map[string]struct {
		change url.Values
		want   string
	}{
		"no place":            {url.Values{place: {"0"}}, "Enter a quantity"},
		"too many places":     {url.Values{place: {"5"}}, "Enter a quantity up to 4"},
		"words for a number":  {url.Values{place: {"two"}}, "Enter a quantity up to 4"},
		"small donation":      {url.Values{gift: {"10"}}, "Pay at least"},
		"comma as decimal":    {url.Values{gift: {"100,50"}}, "Enter an amount such as"},
		"no name":             {url.Values{"name": {" "}}, "Enter your name."},
		"bad email":           {url.Values{"email": {"asha"}}, "valid email address"},
		"bad phone":           {url.Values{"phone": {"12"}}, "phone number"},
		"missing answer":      {url.Values{"f_level": {""}}, "This is required."},
		"answer not offered":  {url.Values{"f_level": {"Expert"}}, "Choose one of the options."},
		"card number in text": {url.Values{"f_notes": {"4111 1111 1111 1111"}}, "Do not enter card numbers"},
	} {
		form := good()
		for k, v := range c.change {
			form[k] = v
		}
		if _, code, body := h.order(p, form); code != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d, want 422 with %q", name, code, c.want)
		} else if strings.Contains(body, "4111") {
			t.Errorf("%s: the card number is shown again", name)
		} else if !strings.Contains(body, "left&lt;/b&gt;-handed") && name != "card number in text" {
			t.Errorf("%s: what the customer entered is lost or not escaped", name)
		}
	}
	cs, code, body := h.order(p, good())
	if code != http.StatusSeeOther {
		t.Fatalf("order: %d %s", code, body)
	}
	const total = 2*150000 + 30000 + 10050
	if got := h.session(cs); got.Amount != total || got.PaymentPageID != p.ID || got.Description != "Pottery workshop" || got.Metadata["payment_page_id"] != p.ID {
		t.Fatalf("session %+v", got)
	}
	if code, list := h.orders("/v1/payment_page_orders?payment_page_id="+p.ID, auth.ScopePaymentLinksRead); code != 200 || len(list) != 1 || list[0].Status != OrderOpen {
		t.Fatalf("open order: %d %+v", code, list)
	}
	ps, err := h.svc.Pay(h.ctx, h.s, cs, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.sim(ps.Payment.ID, "approve")
	got := h.page(p.ID)
	if got.OrdersPaid != 1 || got.AmountPaid != total || got.Items[0].Sold != 2 || got.Items[1].Sold != 1 || got.Items[2].Sold != 1 {
		t.Fatalf("after payment: %+v %+v", got, got.Items[0])
	}
	// The customer of the order became the payment's.
	pay, err := h.e.Get(h.ctx, h.s, ps.Payment.ID, payments.Expand{})
	if err != nil || pay.Metadata["payment_page_id"] != p.ID {
		t.Fatalf("payment %+v: %v", pay, err)
	}

	// Masked without personal-data access, refused when asked for without it, in full with it.
	_, list := h.orders("/v1/payment_page_orders?payment_id="+pay.ID+"&status=paid", auth.ScopePaymentsRead)
	if len(list) != 1 || list[0].PaidAt == nil || list[0].PaymentID != pay.ID || len(list[0].Lines) != 3 ||
		list[0].Lines[0] != (OrderLine{ItemID: p.Items[0].ID, Name: "Place", UnitAmount: 150000, Quantity: 2, Amount: 300000}) ||
		list[0].Customer.Email != "as***@example.com" || list[0].Customer.Name != "A. R." || list[0].Answers != nil {
		t.Fatalf("masked order %+v %+v", list, list[0].Customer)
	}
	one := "/v1/payment_page_orders/" + list[0].ID
	if a := h.as(one+"?expand[]=customer_pii", auth.ScopePaymentsRead); a.code != http.StatusForbidden {
		t.Fatalf("personal data without the scope: %d", a.code)
	}
	var full OrderObject
	_ = json.Unmarshal(h.as(one+"?expand[]=customer_pii", auth.ScopePaymentsRead, auth.ScopeCustomersPII).body, &full)
	if full.Customer == nil || full.Customer.Email != "asha@example.com" || len(full.Answers) != 2 || full.Answers[0] != (Answer{"level", "Your level", "Beginner"}) {
		t.Fatalf("full order %+v", full)
	}
	var reads int
	var event string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		if err := tx.QueryRow(h.ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'customer.pii_read' AND object_id = $2`, h.s.TenantID, list[0].ID).Scan(&reads); err != nil {
			return err
		}
		return tx.QueryRow(h.ctx, `SELECT payload::text FROM outbox_events WHERE tenant_id = $1 AND type = $2`, h.s.TenantID, EvPageOrderPaid).Scan(&event)
	}); err != nil {
		t.Fatal(err)
	}
	if reads != 1 {
		t.Errorf("%d audit records of reading personal data", reads)
	}
	if strings.Contains(event, "asha") || strings.Contains(event, "Rao") || !strings.Contains(event, list[0].ID) {
		t.Errorf("event %s", event)
	}
	// The receipt page says the merchant's own thanks.
	v, err := h.svc.sessionView(mustReq(t, h), h.s, cs, pageAccess{}, formSel{})
	if err != nil || !strings.Contains(v.Message, "See you on Saturday!") {
		t.Fatalf("result page: %v %+v", err, v)
	}
	var items []OrderLine
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		items, err = PageItems(h.ctx, tx, h.s, pay.ID)
		return err
	}); err != nil || len(items) != 3 {
		t.Fatalf("invoice items %+v: %v", items, err)
	}
}

func mustReq(t *testing.T, h *harness) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(h.ctx, "GET", "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Customers paying at once cannot buy more than there is: a payment holds its stock from its start
// until it fails.
func TestPaymentPageStock(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{Items: []PageItemInput{{Name: "Place", Amount: 10000, MaxQuantity: nint(5), Stock: n64(5)}},
		CustomerFields: &CustomerFields{}})
	input := "qty_" + p.Items[0].ID
	buy := func(n string) string {
		t.Helper()
		cs, code, body := h.order(p, url.Values{input: {n}})
		if code != http.StatusSeeOther {
			t.Fatalf("order of %s: %d %s", n, code, body)
		}
		return cs
	}
	// All of these fit when they are ordered; the payments of at most 5 may start.
	var sessions []string
	for range 5 {
		sessions = append(sessions, buy("2"))
	}
	// The payments must queue behind the item, which another transaction holds, and then go one at a time.
	release := h.holdRow(`SELECT 1 FROM payment_page_items WHERE id = $1 FOR UPDATE`, p.Items[0].ID)
	started := make([]string, len(sessions))
	var wg sync.WaitGroup
	for i, cs := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps, err := h.svc.Pay(h.ctx, h.s, cs, upiMethod("intent", ""), PayOptions{})
			switch {
			case err == nil:
				started[i] = ps.Payment.ID
			case !isCode(err, "invalid_request") || !strings.Contains(err.Error(), "left"):
				t.Errorf("payment %d: %v", i, err)
			}
		}()
	}
	h.waitLockWaiters(len(sessions))
	release()
	wg.Wait()
	var running []string
	for _, id := range started {
		if id != "" {
			running = append(running, id)
		}
	}
	if len(running) != 2 {
		t.Fatalf("%d payments of 2 places each started, with 5 places", len(running))
	}
	if _, code, body := h.order(p, url.Values{input: {"2"}}); code != 422 || !strings.Contains(body, "Only 1 left.") {
		t.Fatalf("with 4 of 5 held: %d", code)
	}
	// A failed payment gives its places back.
	h.sim(running[0], "approve")
	h.sim(running[1], "decline")
	if _, code, _ := h.order(p, url.Values{input: {"4"}}); code != 422 {
		t.Fatal("more than is left was ordered")
	}
	h.sim2(t, buy("3"), "approve")
	got := h.page(p.ID)
	if got.Items[0].Sold != 5 || got.OrdersPaid != 2 {
		t.Fatalf("sold %d in %d orders", got.Items[0].Sold, got.OrdersPaid)
	}
	w := h.open("/page/" + p.Slug)
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "sold out") || strings.Contains(w.Body.String(), "<form") {
		t.Fatalf("sold-out page: %d", w.Code)
	}
	// A session opened before the last place went says so on the checkout page.
	stuck := sessions[4]
	if started[4] != "" {
		stuck = sessions[3]
		for i := range sessions {
			if started[i] == "" {
				stuck = sessions[i]
			}
		}
	}
	if _, err := h.svc.Pay(h.ctx, h.s, stuck, upiMethod("intent", ""), PayOptions{}); !isCode(err, "invalid_request") || !strings.Contains(err.Error(), "sold out") {
		t.Fatalf("payment for something sold out: %v", err)
	}
}

// sim2 pays a session and answers its payment.
func (h *harness) sim2(t *testing.T, cs, action string) {
	t.Helper()
	ps, err := h.svc.Pay(h.ctx, h.s, cs, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.sim(ps.Payment.ID, action)
}

// Pages close when deactivated or past expires_at, for sessions already open too, and open again.
func TestPaymentPageClosed(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	end := time.Now().Add(2 * time.Hour)
	p := h.newPage(CreatePageParams{Items: []PageItemInput{{Name: "Fee", Amount: 10000}}, CustomerFields: &CustomerFields{}, ExpiresAt: &end})
	cs, code, body := h.order(p, url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("a page with one fixed item needs no choice: %d %s", code, body)
	}
	if _, err := h.svc.DeactivatePage(h.ctx, h.s, p.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, cs, upiMethod("intent", ""), PayOptions{}); !isCode(err, "checkout_session_closed") {
		t.Fatalf("payment on a closed page: %v", err)
	}
	if _, code, _ := h.order(p, url.Values{}); code != http.StatusGone {
		t.Fatalf("order on a closed page: %d", code)
	}
	if o, err := h.svc.ActivatePage(h.ctx, h.s, p.ID, nil); err != nil || o.Status != PageActive {
		t.Fatalf("activate: %+v %v", o, err)
	}
	h.offset.Store(int64(3 * time.Hour))
	if got := h.page(p.ID); got.Status != PageExpired {
		t.Fatalf("status %s", got.Status)
	}
	if w := h.open("/page/" + p.Slug); w.Code != http.StatusGone {
		t.Fatalf("expired page: %d", w.Code)
	}
	for status, want := range map[string]int{"": 1, PageExpired: 1, PageActive: 0, PageInactive: 0} {
		if list, _, err := h.svc.ListPages(h.ctx, h.s, httpx.Page{Limit: 10}, status); err != nil || len(list) != want {
			t.Errorf("list %q: %d pages, %v", status, len(list), err)
		}
	}
	if _, err := h.svc.UpdatePage(h.ctx, h.s, p.ID, UpdatePageParams{ExpiresAt: json.RawMessage("null")}, nil); err != nil {
		t.Fatal(err)
	}
	if w := h.open("/page/" + p.Slug); w.Code != http.StatusOK {
		t.Fatalf("page without expiry: %d", w.Code)
	}
	for _, path := range []string{"/page/none-such-page", "/page/UPPER", "/page/" + strings.Repeat("x", 90)} {
		if w := h.open(path); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// Changing a page keeps the sales of the items it keeps; items left out go, and their orders still
// name them.
func TestPaymentPageUpdate(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(workshop)
	place := "qty_" + p.Items[0].ID
	cs, _, _ := h.order(p, url.Values{place: {"1"}, "name": {"Asha"}, "email": {"a@example.com"}, "f_level": {"Advanced"}, "qty_" + p.Items[1].ID: {"1"}})
	h.sim2(t, cs, "approve")
	title, slug := "Pottery for all", "pottery-"+strings.ToLower(p.Slug)
	o, err := h.svc.UpdatePage(h.ctx, h.s, p.ID, UpdatePageParams{Title: &title, Slug: &slug, Items: []PageItemInput{
		{Name: "Clay", Amount: 5000}, {ID: p.Items[0].ID, Name: "Seat", Amount: 160000, Required: true, Stock: n64(8)}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.Title != title || o.Slug != slug || len(o.Items) != 2 || o.Items[0].Name != "Clay" || o.Items[0].ID == "" ||
		o.Items[1].ID != p.Items[0].ID || o.Items[1].Sold != 1 || o.Items[1].Amount != 160000 || len(o.Fields) != 2 {
		t.Fatalf("updated page %+v", o)
	}
	if _, list := h.orders("/v1/payment_page_orders", auth.ScopePaymentsRead); len(list) != 1 || len(list[0].Lines) != 2 || list[0].Lines[0].Name != "Place" ||
		list[0].Lines[1].Name != "Apron" {
		t.Fatalf("orders after the change: %+v", list)
	}
	if w := h.open("/page/" + p.Slug); w.Code != http.StatusNotFound {
		t.Errorf("the old address: %d", w.Code)
	}
	other := h.newPage(CreatePageParams{Items: []PageItemInput{{Name: "x", Amount: 1}}})
	for name, c := range map[string]struct {
		p     UpdatePageParams
		param string
	}{
		"slug of another page": {UpdatePageParams{Slug: &other.Slug}, "slug"},
		"item of another page": {UpdatePageParams{Items: []PageItemInput{{ID: other.Items[0].ID, Name: "x", Amount: 1}}}, "items[0].id"},
		"item twice":           {UpdatePageParams{Items: []PageItemInput{{ID: o.Items[0].ID, Name: "x", Amount: 1}, {ID: o.Items[0].ID, Name: "x", Amount: 1}}}, "items[1].id"},
		"no items":             {UpdatePageParams{Items: []PageItemInput{}}, "items"},
		"no title":             {UpdatePageParams{Title: ptr(" ")}, "title"},
	} {
		if _, err := h.svc.UpdatePage(h.ctx, h.s, p.ID, c.p, nil); !isParam(err, c.param) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPaymentPageValidation(t *testing.T) {
	h := newHarness(t)
	ok := PageItemInput{Name: "Place", Amount: 100}
	many := make([]PageItemInput, maxPageItems+1)
	for i := range many {
		many[i] = ok
	}
	for param, p := range map[string]CreatePageParams{
		"title":                 {Items: []PageItemInput{ok}, Currency: "INR"},
		"currency":              {Title: "t", Items: []PageItemInput{ok}, Currency: "XXX"},
		"slug":                  {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", Slug: "-no-"},
		"items":                 {Title: "t", Items: many, Currency: "INR"},
		"items[0].name":         {Title: "t", Items: []PageItemInput{{Amount: 1}}, Currency: "INR"},
		"items[0].amount":       {Title: "t", Items: []PageItemInput{{Name: "x", Amount: -1}}, Currency: "INR"},
		"items[0].min_amount":   {Title: "t", Items: []PageItemInput{{Name: "x", Amount: 5, MinAmount: n64(1)}}, Currency: "INR"},
		"items[0].max_quantity": {Title: "t", Items: []PageItemInput{{Name: "x", Amount: 5, MaxQuantity: nint(101)}}, Currency: "INR"},
		"items[0].stock":        {Title: "t", Items: []PageItemInput{{Name: "x", Amount: 5, Stock: n64(-1)}}, Currency: "INR"},
		"theme_color":           {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", ThemeColor: "red;}"},
		"return_url":            {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", ReturnURL: "javascript:alert(1)"},
		"fields[0].key":         {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", Fields: []PageField{{Key: "A b", Label: "x"}}},
		"fields[1].key":         {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", Fields: []PageField{{Key: "a", Label: "x"}, {Key: "a", Label: "y"}}},
		"fields[0].type":        {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", Fields: []PageField{{Key: "a", Label: "x", Type: "file"}}},
		"fields[0].options":     {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", Fields: []PageField{{Key: "a", Label: "x", Type: "select"}}},
		"customer_fields.phone": {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", CustomerFields: &CustomerFields{Phone: "maybe"}},
		"description":           {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", Description: "4111111111111111"},
		"expires_at":            {Title: "t", Items: []PageItemInput{ok}, Currency: "INR", ExpiresAt: ptr(time.Now())},
	} {
		if _, err := h.svc.CreatePage(h.ctx, h.s, p, nil); !isParam(err, param) {
			t.Errorf("%s: %v", param, err)
		}
	}
	a := h.newPage(CreatePageParams{Slug: "my-page", Items: []PageItemInput{ok}})
	if _, err := h.svc.CreatePage(h.ctx, h.s, CreatePageParams{Title: "t", Currency: "INR", Slug: a.Slug, Items: []PageItemInput{ok}}, nil); !isParam(err, "slug") {
		t.Errorf("slug in use: %v", err)
	}
	// A page of another tenant is not found.
	if _, err := h.svc.GetPage(h.ctx, db.Scope{TenantID: h.s.TenantID, Environment: "live"}, a.ID); !isCode(err, "resource_missing") {
		t.Errorf("page of the other environment: %v", err)
	}
}

func isParam(err error, param string) bool {
	return err != nil && strings.Contains(fmt.Sprint(err), "("+param+")")
}
