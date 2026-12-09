package invoices

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/tax"
)

func (h *harness) refundJobs(paymentID string) (n int) {
	h.t.Helper()
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind=$1 AND payload->>'payment_id'=$2 AND coalesce(payload->>'refund_id','')<>''`,
			payments.JobInvoice, paymentID).Scan(&n)
	}))
	return n
}

func (h *harness) post(u string, form url.Values) (int, string) {
	h.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	u = strings.Replace(u, "http://localhost:8080", h.srv.URL, 1)
	resp, err := c.Get(u)
	h.must(err)
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	token := strings.SplitN(strings.Split(string(b), `name="token" value="`)[1], `"`, 2)[0]
	form.Set("token", token)
	resp, err = c.PostForm(strings.Split(u, "?")[0]+"/details", form)
	h.must(err)
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(b)
}

// Found by the review of invoices, December 2026.

// A refund made while invoicing was off is credited too.
func TestFoundRefundWhileOff(t *testing.T) {
	h := newHarness(t, indianSeller)
	p := h.paid(118000, &payments.Address{State: "KA", Country: "IN"})
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	h.sql(`UPDATE tenants SET settings = settings - 'invoicing' WHERE id = $1`, h.s.TenantID)
	time.Sleep(5 * time.Millisecond) // tenant cache TTL
	h.refund(p.ID, 18000)
	if h.refundJobs(p.ID) == 0 {
		t.Fatal("no credit note job for a refund made while invoicing was off")
	}
	h.sql(`UPDATE tenants SET settings = settings || jsonb_build_object('invoicing', $2::jsonb) WHERE id = $1`, h.s.TenantID, indianSeller)
	time.Sleep(5 * time.Millisecond)
	h.refund(p.ID, 10000)
	h.must(h.svc.Credit(h.ctx, h.s, p.ID)) // what the job for r2 does
	cns := h.credits(inv.ID)
	var credited int64
	for _, c := range cns {
		credited += c.Amount
	}
	if credited != 28000 {
		t.Errorf("BUG: refunded 28000 but credited %d", credited)
	}
}

// A draft whose payment is refunded in full is removed.
func TestFoundDraftAfterFullRefund(t *testing.T) {
	h := newHarness(t, indianSeller)
	p := h.paid(59000, nil)
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if inv.Status != StatusDraft {
		t.Fatalf("%+v", inv)
	}
	h.refund(p.ID, 59000)
	h.must(h.svc.Credit(h.ctx, h.s, p.ID)) // what the refund's job does
	var n int
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM invoices WHERE id=$1`, inv.ID).Scan(&n)
	}))
	if n != 0 {
		t.Errorf("BUG: draft of a fully refunded payment not deleted")
	}
}

// On the page the customer cannot make a sale an export.
func TestFoundCustomerChoosesAbroad(t *testing.T) {
	h := newHarness(t, strings.Replace(indianSeller, `"tax_rate": 1800,`, `"tax_rate": 1800, "foreign_tax_rate": 0,`, 1))
	p := h.paid(6_000_000, &payments.Address{State: "Goa", Country: "IN"})
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if inv.DraftReason != ReasonBuyer {
		t.Fatalf("%+v", inv)
	}
	code, _ := h.post(h.svc.URL(inv.ID), url.Values{"state": {"96"}, "name": {"Ravi"}, "line1": {"1 Beach Rd"}})
	var got *Invoice
	h.must(h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		var err error
		got, err = h.svc.read(h.ctx, tx, h.s, `i.id=$3`, inv.ID)
		return err
	}))
	if code != 200 || got.Status != StatusIssued || got.Place != "30" || got.Tax == 0 {
		t.Errorf("%d: %+v", code, got)
	}
}

// Goods shipped to an address without a state: the customer's state counts.
func TestFoundGoodsShippingWithoutState(t *testing.T) {
	h := newHarness(t, strings.Replace(indianSeller, `"code": "998314"`, `"code": "4901"`, 1))
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 10500, Currency: "INR", OrderID: ids.New("ord_"), Description: "Book",
		Method: &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "success@sandbox"}}, Confirm: true,
		Customer: &payments.CustomerParams{Name: "Ravi Kumar", Email: "ravi@example.com"}, Shipping: &payments.Address{Line1: "4 Hill Rd", City: "Pune", Country: "IN"}})
	h.must(err)
	_, err = h.sbx.AdvanceClock(h.ctx, h.s.TenantID, 10*time.Second)
	h.must(err)
	_, err = h.e.Sync(h.ctx, h.s, p.ID)
	h.must(err)
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	code, _ := h.post(h.svc.URL(inv.ID), url.Values{"state": {"27"}, "name": {"Ravi"}})
	if code != 200 {
		t.Errorf("BUG: customer cannot complete the draft")
	}
}

// Outside India a tax may be called GST; credit notes keep its name.
func TestFoundGSTNamedTaxAbroad(t *testing.T) {
	h := newHarness(t, `{"automatic": true, "legal_name": "Roo Pty", "address": {"line1": "1 George St", "country": "AU"}, "tax_id": "51824753556",
		"tax_name": "GST", "tax_rate": 1000}`)
	inv, err := h.svc.Make(h.ctx, h.s, h.paid(11000, &payments.Address{Country: "AU"}).ID, nil, false, "system")
	h.must(err)
	cn, err := h.svc.CreditNote(h.ctx, h.s, inv.ID, 5500, "goodwill", "key_1")
	h.must(err)
	if cn.Taxes[0].Name != "GST" {
		t.Errorf("BUG: credit note tax name %q", cn.Taxes[0].Name)
	}
}

// An unregistered buyer can complete a draft held up by a wrong GSTIN on their customer record.
func TestFoundInvalidCustomerGSTIN(t *testing.T) {
	h := newHarness(t, indianSeller)
	name, gstin := "Ravi", "27ABCDE1234F1Z1"
	var cust string
	h.must(h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		c, err := h.e.Customers.Create(h.ctx, tx, h.s, customersParams(name, gstin))
		cust = c.ID
		return err
	}))
	p, err := h.e.Create(h.ctx, h.s, payments.CreateParams{Amount: 23600, Currency: "INR", OrderID: "ord-g1", Confirm: true, Customer: &payments.CustomerParams{ID: cust},
		Method: &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "collect", VPA: "success@sandbox"}}})
	h.must(err)
	_, err = h.sbx.AdvanceClock(h.ctx, h.s.TenantID, 10*time.Second)
	h.must(err)
	_, err = h.e.Sync(h.ctx, h.s, p.ID)
	h.must(err)
	inv, err := h.svc.Make(h.ctx, h.s, p.ID, nil, false, "system")
	h.must(err)
	if inv.Status != StatusDraft {
		t.Fatalf("not a draft: %s %s %s %s", inv.Status, inv.DraftReason, inv.Buyer.TaxID, inv.Place)
	}
	code, _ := h.post(h.svc.URL(inv.ID), url.Values{"state": {"27"}, "name": {"Ravi"}})
	if code != 200 {
		t.Errorf("BUG: unregistered buyer cannot complete")
	}
}

func customersParams(name, gstin string) customers.Params {
	return customers.Params{Name: &name, TaxID: &gstin, Address: &tax.Address{Line1: "9 Dock Rd", State: "Maharashtra"}} // no country: a GSTIN is checked for Indian addresses only
}
