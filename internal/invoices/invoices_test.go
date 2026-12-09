package invoices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/tax"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

type harness struct {
	t   *testing.T
	ctx context.Context
	d   *db.DB
	s   db.Scope
	sbx *all.Sandbox
	reg *registry.Registry
	e   *payments.Engine
	svc *Service
	srv *httptest.Server
	now time.Time
}

const indianSeller = `{"automatic": true, "legal_name": "Asha Traders Pvt Ltd", "address": {"line1": "1 MG Road", "city": "Bengaluru", "state": "Karnataka", "postal_code": "560001", "country": "IN"},
	"tax_id": "29AAGCB7383J1Z4", "tax_rate": 1800, "code": "998314"}`

func newHarness(t *testing.T, invoicing string) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	h := &harness{t: t, ctx: context.Background(), d: d, now: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)}
	h.s = db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_inv"), Environment: "test"}
	h.sql(`UPDATE tenants SET timezone = 'Asia/Kolkata', settings = settings || jsonb_build_object('upi_collect_enabled', true, 'invoicing', $2::jsonb) WHERE id = $1`,
		h.s.TenantID, invoicing)
	key, err := vault.GenerateKey()
	h.must(err)
	kek, err := vault.NewLocalKEK(key)
	h.must(err)
	v := vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	base := "http://localhost:8080"
	h.sbx = all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: base})
	h.reg, err = registry.New(d, v, append(all.Providers(), h.sbx), base, true, log)
	h.must(err)
	facts := &risk.PGFacts{DB: d, Pepper: []byte("test-pepper-0123456789abcdef")}
	h.e = payments.New(d, v, h.reg, health.New(health.Config{}, nil), &risk.Engine{Facts: facts}, facts, &tenant.Cache{DB: d, TTL: time.Millisecond},
		base, []byte("page-token-key-0123456789abcdef"), log)
	h.svc = New(d, h.e, nil, log)
	h.svc.Now = func() time.Time { return h.now }
	co, err := checkout.New(checkout.Config{DB: d, Engine: h.e, Log: log})
	h.must(err)
	co.Invoices = h.svc
	mux := http.NewServeMux()
	co.Routes(mux)
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	conn := ids.New(ids.Connection)
	h.must(d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := tx.Exec(h.ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, settings, routing_order)
			VALUES ($1,$2,$3,'sandbox','Sandbox','active','{"upi":["collect"]}','{INR}','{}',0)`, conn, h.s.TenantID, h.s.Environment); err != nil {
			return err
		}
		return v.PutSecrets(h.ctx, tx, vault.SecretRef{Scope: h.s, OwnerType: "connection", OwnerID: conn},
			map[string][]byte{"webhook_secret": []byte("whsec_test_0123456789abcdef0123456789")}, 0)
	}))
	return h
}

func (h *harness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) sql(q string, args ...any) {
	h.t.Helper()
	h.must(h.d.System(h.ctx, func(tx db.Tx) error { _, err := tx.Exec(h.ctx, q, args...); return err }))
}

// paid makes a payment that succeeds.
func (h *harness) paid(amount int64, billing *payments.Address) *payments.Object {
	h.t.Helper()
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: amount, Currency: "INR", OrderID: ids.New("ord_"), Description: "Consulting",
		Method: &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "success@sandbox"}}, Confirm: true,
		Customer: &payments.CustomerParams{Name: "Ravi Kumar", Email: "ravi@example.com"}, Billing: billing})
	h.must(err)
	_, err = h.sbx.AdvanceClock(h.ctx, h.s.TenantID, 10*time.Second)
	h.must(err)
	if p, err = h.e.Sync(h.ctx, h.s, p.ID); err != nil || p.Status != "succeeded" {
		h.t.Fatalf("payment %v %v", p, err)
	}
	return p
}

func (h *harness) refund(paymentID string, amount int64) string {
	h.t.Helper()
	r, err := h.e.CreateRefund(h.ctx, h.s, payments.RefundParams{PaymentID: paymentID, Amount: &amount})
	h.must(err)
	_, err = h.sbx.AdvanceClock(h.ctx, h.s.TenantID, 10*time.Second)
	h.must(err)
	if got, err := h.e.SyncRefund(h.ctx, h.s, r.ID); err != nil || got.Status != "succeeded" {
		h.t.Fatalf("refund %+v %v", got, err)
	}
	return r.ID
}

func (h *harness) jobs(kind string) (n int) {
	h.t.Helper()
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind=$1`, kind).Scan(&n)
	}))
	return n
}

func (h *harness) credits(invoiceID string) []*Invoice {
	h.t.Helper()
	var out []*Invoice
	h.must(h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT `+cols+from+`WHERE i.invoice_id=$1 AND i.tenant_id=$2 ORDER BY i.number`, invoiceID, h.s.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			i, err := h.svc.scan(h.ctx, tx, rows)
			if err != nil {
				return err
			}
			out = append(out, i)
		}
		return rows.Err()
	}))
	return out
}

func (h *harness) page(u string, form url.Values) string {
	h.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	u = strings.Replace(u, "http://localhost:8080", h.srv.URL, 1)
	resp, err := c.Get(u)
	h.must(err)
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if form != nil {
		token := strings.SplitN(strings.Split(string(b), `name="token" value="`)[1], `"`, 2)[0]
		form.Set("token", token)
		resp, err = c.PostForm(strings.Split(u, "?")[0]+"/details", form)
		h.must(err)
		b, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if resp.StatusCode != 200 {
		h.t.Fatalf("%s: %d %s", u, resp.StatusCode, b)
	}
	return string(b)
}

// Karnataka to Karnataka: CGST and SGST. The refunds get credit notes that add up to the invoice.
func TestIntraStateWithCreditNotes(t *testing.T) {
	h := newHarness(t, indianSeller)
	p := h.paid(118000, &payments.Address{Line1: "4 Church St", City: "Bengaluru", State: "KA", Country: "IN"})
	if n := h.jobs(payments.JobInvoice); n != 1 {
		t.Fatalf("%d invoice jobs", n)
	}
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if inv.Number != "INV-2627-00001" || inv.Title != "Tax invoice" || inv.Place != "29" || inv.Taxable != 100000 || inv.Tax != 18000 || inv.IssueDate != "2026-12-09" {
		t.Fatalf("%+v", inv)
	}
	if b, _ := json.Marshal(inv.Taxes); string(b) != `[{"name":"CGST","rate":"9","amount":9000},{"name":"SGST","rate":"9","amount":9000}]` {
		t.Errorf("taxes %s", b)
	}
	if o := h.svc.Render(inv, false); o.Buyer.Name != "R. K." || o.Buyer.Address.Line1 != "" || o.Buyer.Address.State != "KA" {
		t.Errorf("masked buyer %+v", o.Buyer)
	}
	// Making it again changes nothing.
	again, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	if err != nil || again.ID != inv.ID {
		t.Fatal(again, err)
	}
	if _, err := h.svc.Make(h.ctx, h.s, p.ID, nil, true, "key_1"); err == nil {
		t.Fatal("a second invoice")
	}

	r1 := h.refund(p.ID, 33333)
	h.must(h.svc.Credit(h.ctx, h.s, p.ID))
	h.must(h.svc.Credit(h.ctx, h.s, p.ID))
	// Switching invoicing off later does not stop credit notes of the invoices made before.
	h.sql(`UPDATE tenants SET settings = settings - 'invoicing' WHERE id = $1`, h.s.TenantID)
	h.refund(p.ID, 118000-33333)
	h.must(h.svc.Credit(h.ctx, h.s, p.ID))
	cns := h.credits(inv.ID)
	if len(cns) != 2 || cns[0].Number != "CN-2627-00001" || cns[0].RefundID != r1 || cns[0].Amount != 33333 || cns[1].Amount != 84667 {
		t.Fatalf("credit notes %+v", cns)
	}
	if tax := cns[0].Tax + cns[1].Tax; tax != 18000 || cns[0].Tax%2 != 0 || cns[0].OriginalNumber != inv.Number {
		t.Errorf("credited tax %d, first %d", tax, cns[0].Tax)
	}
	// An issued document never changes.
	err = h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE invoices SET amount = 1 WHERE id = $1`, inv.ID)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "cannot be changed") {
		t.Errorf("changed an issued invoice: %v", err)
	}
	page := h.page(h.svc.URL(inv.ID), nil)
	for _, want := range []string{"Tax invoice", "INV-2627-00001", "29AAGCB7383J1Z4", "Karnataka (29)", "CGST 9%", "₹1,180.00", "998314", "Ravi Kumar", "reverse charge"} {
		if !strings.Contains(page, want) {
			t.Errorf("page without %q", want)
		}
	}
}

// The customer's state is not known: a draft, which the customer completes on the page.
func TestDraftCompletedByCustomer(t *testing.T) {
	h := newHarness(t, indianSeller)
	p := h.paid(59000, nil)
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if inv.Status != StatusDraft || inv.DraftReason != ReasonState || inv.Number != "" {
		t.Fatalf("%+v", inv)
	}
	var ae *apierr.Error
	if _, err := h.svc.Make(h.ctx, h.s, p.ID, nil, true, "key_1"); !errors.As(err, &ae) || ae.Code != "invoice_details_missing" || ae.Param != "buyer.address.state" || ae.Details["draft_reason"] != ReasonState {
		t.Fatalf("manual without a state: %v", err)
	}
	page := h.page(h.svc.URL(inv.ID), url.Values{"state": {"27"}, "name": {"Ravi Kumar"}})
	for _, want := range []string{"INV-2627-00001", "IGST 18%", "Maharashtra (27)"} {
		if !strings.Contains(page, want) {
			t.Errorf("page without %q: %s", want, page)
		}
	}
	// A GSTIN decides the place of supply; a wrong one is refused.
	p2 := h.paid(59000, nil)
	wrong, right := "27AAPFU0939F1ZW", "27AAPFU0939F1ZV"
	q := &Request{Buyer: &BuyerInput{TaxID: &wrong}}
	if _, err := h.svc.Make(h.ctx, h.s, p2.ID, q, true, "key_1"); !errors.As(err, &ae) || ae.Param != "buyer.tax_id" {
		t.Fatalf("wrong GSTIN: %v", err)
	}
	q.Buyer.TaxID = &right
	if inv, err = h.svc.Make(h.ctx, h.s, p2.ID, q, true, "key_1"); err != nil || inv.Place != "27" || inv.Number != "INV-2627-00002" {
		t.Fatalf("%+v %v", inv, err)
	}
	// From INR 50,000 an unregistered buyer is named.
	p3 := h.paid(6_000_000, &payments.Address{State: "Goa", Country: "IN"})
	if inv, err = h.svc.Make(h.ctx, h.s, p3.ID, nil, false, "system"); err != nil || inv.DraftReason != ReasonBuyer {
		t.Fatalf("%+v %v", inv, err)
	}
}

// Lines with their own rates must add up to the payment; numbers start again in April.
func TestLinesAndYears(t *testing.T) {
	h := newHarness(t, strings.Replace(indianSeller, `"automatic": true,`, `"assume_home_state": true,`, 1))
	p := h.paid(10500+11800, nil)
	if n := h.jobs(payments.JobInvoice); n != 0 {
		t.Fatalf("%d jobs without automatic invoices", n)
	}
	rate5 := 500
	q := &Request{}
	h.must(json.Unmarshal([]byte(`{"lines": [{"description": "Book", "code": "4901", "amount": 10500, "tax_rate": 500}, {"description": "Course", "amount": 10000}]}`), q))
	if _, err := h.svc.Make(h.ctx, h.s, p.ID, q, true, "key_1"); err == nil || !strings.Contains(err.Error(), "add up") {
		t.Fatalf("lines that do not add up: %v", err)
	}
	q.Lines[1].Amount, q.Lines[0].TaxRate = 11800, &rate5
	h.now = time.Date(2027, 3, 31, 19, 0, 0, 0, time.UTC) // 1 April in India
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, q, true, "key_1")
	h.must(err)
	if inv.Number != "INV-2728-00001" || inv.IssueDate != "2027-04-01" || inv.Place != "29" || inv.Taxable != 10000+10000 {
		t.Fatalf("%+v", inv)
	}
	if b, _ := json.Marshal(inv.Taxes); string(b) != `[{"name":"CGST","rate":"2.5","amount":250},{"name":"SGST","rate":"2.5","amount":250},{"name":"CGST","rate":"9","amount":900},{"name":"SGST","rate":"9","amount":900}]` {
		t.Errorf("taxes %s", b)
	}
	cn, err := h.svc.CreditNote(h.ctx, h.s, inv.ID, 11150, "goodwill", "key_1")
	h.must(err)
	if cn.Lines[0].Amount+cn.Lines[1].Amount != 11150 || cn.Lines[0].Amount != 5250 {
		t.Errorf("shared out %+v", cn.Lines)
	}
	if _, err := h.svc.CreditNote(h.ctx, h.s, inv.ID, 22300-11150+1, "x", "key_1"); err == nil {
		t.Error("credited more than the invoice")
	}
}

// Outside India: one tax, at the foreign rate for buyers abroad; without a tax number, none.
func TestOtherCountries(t *testing.T) {
	h := newHarness(t, `{"automatic": true, "legal_name": "Blue Ltd", "address": {"line1": "1 High St", "country": "GB"}, "tax_id": "GB123456789",
		"tax_name": "VAT", "tax_rate": 2000, "foreign_tax_rate": 0}`)
	inv, err := h.svc.Make(h.ctx, h.s, h.paid(12000, &payments.Address{Country: "GB"}).ID, nil, false, "system")
	h.must(err)
	if inv.Title != "Tax invoice" || inv.Tax != 2000 || inv.Taxes[0].Name != "VAT" || inv.Number != "INV-2026-00001" {
		t.Fatalf("%+v", inv)
	}
	if inv, err = h.svc.Make(h.ctx, h.s, h.paid(12000, &payments.Address{Country: "FR"}).ID, nil, false, "system"); err != nil || inv.Tax != 0 {
		t.Fatalf("%+v %v", inv, err)
	}
	// Settings that cannot work are refused.
	for doc, ok := range map[string]bool{
		`{"legal_name": "X", "address": {"line1": "1", "country": "IN", "state": "KA"}, "tax_rate": 1800}`:                               false,
		`{"legal_name": "X", "address": {"line1": "1", "country": "IN", "state": "KA"}}`:                                                 true,
		`{"legal_name": "X", "address": {"line1": "1", "country": "IN"}, "tax_id": "29AAGCB7383J1Z4", "tax_rate": 1800, "code": "9983"}`: true,
		`{"legal_name": "X", "address": {"line1": "1", "country": "IN"}, "tax_id": "29AAGCB7383J1Z5", "tax_rate": 1800, "code": "9983"}`: false,
		`{"legal_name": "X", "address": {"line1": "1", "country": "IN"}, "tax_id": "29AAGCB7383J1Z4", "tax_rate": 1800}`:                 false,
		`{"legal_name": "X", "address": {"line1": "1", "country": "GB"}, "prefix": "INVOICE"}`:                                           false,
	} {
		var s tenant.Settings
		h.must(json.Unmarshal([]byte(`{"invoicing": `+doc+`}`), &s))
		if err := s.Check([]string{"invoicing"}); (err == nil) != ok {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

// A seller without GST registration issues plain invoices, without waiting for a state.
func TestUnregisteredSeller(t *testing.T) {
	h := newHarness(t, `{"automatic": true, "legal_name": "Small Shop", "address": {"line1": "2 Lane", "state": "Kerala", "country": "IN"}}`)
	inv, err := h.svc.Make(h.ctx, h.s, h.paid(5000, nil).ID, nil, false, "system")
	h.must(err)
	if inv.Status != StatusIssued || inv.Title != "Invoice" || inv.Tax != 0 || len(inv.Taxes) != 0 || inv.Place != "" || inv.Note != "" {
		t.Fatalf("%+v", inv)
	}
}

// A customer's tax number and address are on their invoices, and gone when they are erased.
func TestCustomerDetails(t *testing.T) {
	h := newHarness(t, indianSeller)
	name, gstin := "Kumar Exports", "27AAPFU0939F1ZV"
	var cust string
	h.must(h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		c, err := h.e.Customers.Create(h.ctx, tx, h.s, customers.Params{Name: &name, TaxID: &gstin, Address: &tax.Address{Line1: "9 Dock Rd", State: "Maharashtra", Country: "IN"}})
		cust = c.ID
		return err
	}))
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 23600, Currency: "INR", OrderID: "ord-c1", Confirm: true, Customer: &payments.CustomerParams{ID: cust},
		Method: &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "success@sandbox"}}})
	h.must(err)
	_, err = h.sbx.AdvanceClock(h.ctx, h.s.TenantID, 10*time.Second)
	h.must(err)
	_, err = h.e.Sync(h.ctx, h.s, p.ID)
	h.must(err)
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if inv.Buyer.TaxID != gstin || inv.Buyer.Name != name || inv.Place != "27" || inv.Taxes[0].Name != "IGST" {
		t.Fatalf("%+v", inv)
	}
	h.must(h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		_, err := h.e.Customers.Anonymise(h.ctx, tx, h.s, cust)
		return err
	}))
	h.must(h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		c, err := h.e.Customers.Get(h.ctx, tx, h.s, cust)
		if err == nil && (c.TaxID != "" || c.Address != nil) {
			t.Errorf("erased customer keeps %q %+v", c.TaxID, c.Address)
		}
		return err
	}))
}

// The parts of a subscription charge become lines; a credit is shared out over them.
func TestItemizedCharge(t *testing.T) {
	h := newHarness(t, indianSeller)
	p := h.paid(94565, &payments.Address{State: "KA", Country: "IN"})
	h.svc.Items = func(_ context.Context, _ db.Tx, _ db.Scope, id string) ([]Item, error) {
		if id != p.ID {
			return nil, nil
		}
		return []Item{{"Gold (11 Feb – 11 Mar 2027)", 80000}, {"Unused time on Silver", -24145}, {"Remaining time on Gold", 38710}}, nil
	}
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if len(inv.Lines) != 2 || inv.Lines[0].Amount != 63729 || inv.Lines[1].Amount != 30836 || inv.Lines[0].Description != "Gold (11 Feb – 11 Mar 2027)" ||
		!strings.Contains(inv.Note, "credits of INR 241.45") {
		t.Fatalf("%+v %q", inv.Lines, inv.Note)
	}
	// Parts that do not add up to the payment are not used.
	q := h.paid(1000, &payments.Address{State: "KA", Country: "IN"})
	h.svc.Items = func(context.Context, db.Tx, db.Scope, string) ([]Item, error) { return []Item{{"x", 999}}, nil }
	if inv, err = h.svc.Make(h.ctx, h.s, q.ID, nil, false, "system"); err != nil || len(inv.Lines) != 1 || inv.Lines[0].Description != "Consulting" {
		t.Fatalf("%+v %v", inv, err)
	}
}
