package invoices

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tax"
	"github.com/paymesh/paymesh/internal/tenant"
)

// buyerDetailsFrom is the value from which an Indian invoice to an unregistered buyer names them (rule 46).
const buyerDetailsFrom = 5_000_000 // INR 50,000.00

// Request is what the merchant (or, for a draft, the customer) adds to an invoice.
type Request struct {
	Buyer *BuyerInput `json:"buyer"`
	Lines []struct {
		Description string `json:"description"`
		Code        string `json:"code"`
		Quantity    int64  `json:"quantity"`
		Unit        string `json:"unit"`
		Amount      int64  `json:"amount"`
		TaxRate     *int   `json:"tax_rate"`
	} `json:"lines"`
	PlaceOfSupply string `json:"place_of_supply"`
	Note          string `json:"note"`
	// customer: sent by the customer on the invoice page. They only fill in what is not known, and
	// cannot make a sale an export.
	customer bool
}

// BuyerInput changes the buyer. A field that is sent replaces what PayMesh knows; an empty tax_id
// removes it. Address fields are taken one by one.
type BuyerInput struct {
	Name    *string      `json:"name"`
	TaxID   *string      `json:"tax_id"`
	Address *tax.Address `json:"address"`
}

func (q *Request) validate() error {
	if b := q.Buyer; b != nil {
		switch {
		case b.Name != nil && len(*b.Name) > 200:
			return apierr.Invalid("buyer.name", "name must be at most 200 characters")
		case b.TaxID != nil && len(*b.TaxID) > 30:
			return apierr.Invalid("buyer.tax_id", "tax_id must be at most 30 characters")
		case b.Address.Problem() != "":
			return apierr.Invalid("buyer.address", "%s", b.Address.Problem())
		}
		if b.Name != nil {
			*b.Name = strings.TrimSpace(*b.Name)
		}
		if b.TaxID != nil {
			*b.TaxID = strings.ToUpper(strings.TrimSpace(*b.TaxID))
		}
	}
	if len(q.Lines) > 100 {
		return apierr.Invalid("lines", "at most 100 lines")
	}
	for n, l := range q.Lines {
		p := fmt.Sprintf("lines[%d].", n)
		switch {
		case strings.TrimSpace(l.Description) == "" || len(l.Description) > 500:
			return apierr.Invalid(p+"description", "description must be 1 to 500 characters")
		case len(l.Code) > 20 || len(l.Unit) > 20:
			return apierr.Invalid(p+"code", "code and unit must be at most 20 characters")
		case l.Quantity < 0 || l.Quantity > 1_000_000_000:
			return apierr.Invalid(p+"quantity", "quantity must be 1 to 1000000000 (default 1)")
		case l.Amount <= 0 || sdk.ValidateAmount(l.Amount) != nil:
			return apierr.Invalid(p+"amount", "amount must be a positive integer in minor units, tax included")
		case l.TaxRate != nil && (*l.TaxRate < 0 || *l.TaxRate > tax.MaxRate):
			return apierr.Invalid(p+"tax_rate", "tax_rate is basis points from 0 to 10000")
		case sdk.ContainsPAN(l.Description):
			return apierr.Invalid(p+"description", "description must not contain card numbers")
		}
	}
	if q.PlaceOfSupply != "" && q.PlaceOfSupply != tax.Abroad && tax.State(q.PlaceOfSupply) == "" {
		return apierr.Invalid("place_of_supply", "place_of_supply must be an Indian state, or 96 for other countries")
	}
	if len(q.Note) > 500 {
		return apierr.Invalid("note", "note must be at most 500 characters")
	}
	return nil
}

// facts are what an invoice is made from.
type facts struct {
	t     *tenant.Tenant
	cfg   *tenant.Invoicing
	p     *payments.Payment
	d     *payments.Details
	cust  *customers.Customer
	email string
	items []Item
	// itemized: the lines are those of the items.
	itemized bool
}

// facts reads what an invoice is made from. A credit note (credit) belongs to an invoice that exists, so
// it is made even after invoicing was switched off.
func (s *Service) facts(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string, credit bool) (*facts, error) {
	t, err := tenant.Get(ctx, tx, sc.TenantID)
	if err != nil {
		return nil, err
	}
	f := &facts{t: t, cfg: t.Settings.Invoicing}
	if f.cfg == nil && credit {
		f.cfg = &tenant.Invoicing{}
	}
	if f.cfg == nil {
		return nil, apierr.New("invoicing_not_set_up", "set up invoicing in the account settings first (invoicing)")
	}
	if f.p, f.d, err = s.Engine.ForInvoice(ctx, tx, sc, paymentID); errors.Is(err, payments.ErrNotFound) {
		return nil, apierr.Missing("payment", paymentID)
	} else if err != nil {
		return nil, err
	}
	if f.p.CustomerID != "" {
		if f.cust, err = s.Engine.Customers.Get(ctx, tx, sc, f.p.CustomerID); err != nil && !errors.Is(err, customers.ErrNotFound) {
			return nil, err
		}
	}
	if f.d.Customer != nil {
		f.email = f.d.Customer.Email
	}
	if s.Items != nil {
		if f.items, err = s.Items(ctx, tx, sc, paymentID); err != nil {
			return nil, err
		}
	}
	if f.email == "" && f.cust != nil {
		f.email = f.cust.Email
	}
	return f, nil
}

// buyer is who the invoice is for: what the request says, else the customer, else the payment.
func (f *facts) buyer(q *Request) Party {
	var b Party
	if c := f.cust; c != nil && !c.Anonymised {
		b = Party{Name: c.Name, TaxID: c.TaxID, Address: c.Address}
	}
	if d := f.d; d.Customer != nil && b.Name == "" {
		b.Name = d.Customer.Name
	}
	// The customer's address; where it has no state, that of the payment's billing address.
	if f.d.Billing != nil {
		bill := tax.Address(*f.d.Billing)
		switch a := b.Address; {
		case a == nil:
			b.Address = &bill
		case a.State == "" && (a.Country == "" || a.Country == bill.Country):
			c := *a
			c.State, c.Country = bill.State, cmp.Or(c.Country, bill.Country)
			b.Address = &c
		}
	}
	if q == nil || q.Buyer == nil {
		return b
	}
	in := q.Buyer
	// The customer fills in what is missing. A tax number they can replace only when it is not a valid GSTIN.
	if in.Name != nil && (!q.customer || b.Name == "") {
		b.Name = *in.Name
	}
	if in.TaxID != nil && (!q.customer || b.TaxID == "" || !tax.ValidGSTIN(b.TaxID)) {
		b.TaxID = *in.TaxID
	}
	if in.Address != nil {
		var a tax.Address
		if b.Address != nil {
			a = *b.Address
		}
		for _, f := range []struct {
			dst *string
			v   string
		}{{&a.Line1, in.Address.Line1}, {&a.Line2, in.Address.Line2}, {&a.City, in.Address.City},
			{&a.State, in.Address.State}, {&a.PostalCode, in.Address.PostalCode}, {&a.Country, in.Address.Country}} {
			if f.v != "" && (!q.customer || *f.dst == "") {
				*f.dst = f.v
			}
		}
		b.Address = &a
	}
	return b
}

// regime is how a document is taxed.
type regime struct {
	india, registered bool
	place             string // GST place of supply
	intra             bool   // CGST and SGST rather than IGST
	foreign           bool
	claimed           bool   // abroad as the customer says: taxed as at home
	name              string // outside India
	home              string // seller's state code
}

func (r regime) rate(cfg *tenant.Invoicing) int {
	if !r.registered {
		return 0
	}
	if r.foreign && !r.claimed && cfg.ForeignTaxRate != nil {
		return *cfg.ForeignTaxRate
	}
	return cfg.TaxRate
}

// regime works out the place of supply. reason says what is missing for it.
func (f *facts) regime(q *Request, b Party, goods bool) (r regime, reason string) {
	cfg := f.cfg
	r.registered, r.india = cfg.TaxID != "", cfg.Address.Country == "IN"
	r.name = cfg.TaxName
	if r.name == "" {
		r.name = "Tax"
	}
	if !r.india {
		country := ""
		if b.Address != nil {
			country = b.Address.Country
		}
		r.foreign = country != "" && country != cfg.Address.Country
		return r, ""
	}
	r.home = tax.State(cfg.Address.State)
	if !r.registered {
		return r, "" // no tax, so no place of supply
	}
	r.home = cfg.TaxID[:2]
	switch {
	case b.TaxID != "" && tax.ValidGSTIN(b.TaxID):
		r.place = b.TaxID[:2] // a registered buyer: their place of business
	case b.TaxID != "" && (b.Address == nil || b.Address.Country == "" || b.Address.Country == "IN"):
		return r, ReasonBuyerTaxID
	default:
		addr := b.Address
		if s := f.d.Shipping; goods && s != nil && (tax.State(s.State) != "" || s.Country != "" && s.Country != "IN") {
			a := tax.Address(*f.d.Shipping) // goods: where they are delivered
			addr = &a
		}
		switch {
		case addr != nil && addr.Country != "" && addr.Country != "IN":
			r.place = tax.Abroad
		case addr != nil && tax.State(addr.State) != "":
			r.place = tax.State(addr.State)
		}
	}
	if q != nil && q.PlaceOfSupply != "" && (!q.customer || r.place == "") {
		if r.place = tax.Abroad; q.PlaceOfSupply != tax.Abroad {
			r.place = tax.State(q.PlaceOfSupply)
		}
		r.claimed = q.customer
	}
	if r.place == "" {
		if !cfg.AssumeHomeState {
			return r, ReasonState
		}
		r.place = r.home
	}
	r.foreign, r.intra = r.place == tax.Abroad, r.place == r.home
	return r, ""
}

// lines are those of the request, or one for the whole payment.
func (f *facts) lines(q *Request, r regime) ([]Line, error) {
	if q == nil || len(q.Lines) == 0 {
		if lines := f.itemLines(r); lines != nil {
			return lines, nil
		}
		desc := f.p.Description
		if desc == "" {
			desc = "Order " + f.p.OrderID
		}
		return []Line{{Description: desc, Code: f.cfg.Code, Quantity: 1, Amount: f.p.AmountCaptured, TaxRate: r.rate(f.cfg)}}, nil
	}
	var out []Line
	var sum int64
	for _, l := range q.Lines {
		x := Line{Description: strings.TrimSpace(l.Description), Code: l.Code, Quantity: max(l.Quantity, 1), Unit: l.Unit, Amount: l.Amount, TaxRate: r.rate(f.cfg)}
		if x.Code == "" {
			x.Code = f.cfg.Code
		}
		if l.TaxRate != nil {
			if *l.TaxRate > 0 && !r.registered {
				return nil, apierr.Invalid("lines", "without a tax_id in the invoicing settings no tax can be charged")
			}
			x.TaxRate = *l.TaxRate
		}
		sum += l.Amount
		out = append(out, x)
	}
	if sum != f.p.AmountCaptured {
		return nil, apierr.Invalid("lines", "the lines add up to %d, the payment to %d", sum, f.p.AmountCaptured)
	}
	return out, nil
}

// itemLines are the lines of the parts of the payment, when it has some that add up to it. An invoice
// has no negative lines: credits are shared out over the others, in proportion.
func (f *facts) itemLines(r regime) []Line {
	var pos, credit int64
	for _, it := range f.items {
		if it.Amount > 0 {
			pos += it.Amount
		} else {
			credit -= it.Amount
		}
	}
	if pos == 0 || pos-credit != f.p.AmountCaptured {
		return nil
	}
	var lines []Line
	var given int64
	for _, it := range f.items {
		if it.Amount <= 0 {
			continue
		}
		n := new(big.Int).Mul(big.NewInt(it.Amount), big.NewInt(f.p.AmountCaptured))
		lines = append(lines, Line{Description: it.Description, Code: f.cfg.Code, Quantity: 1, Amount: n.Div(n, big.NewInt(pos)).Int64(), TaxRate: r.rate(f.cfg)})
		given += lines[len(lines)-1].Amount
	}
	lines[0].Amount += f.p.AmountCaptured - given
	for n := range lines {
		if lines[n].Amount <= 0 {
			return nil // a line taken up by the credit: one line for the whole payment
		}
	}
	f.itemized = true
	return lines
}

// itemsNote says that the lines are after a credit.
func (f *facts) itemsNote() string {
	var credit int64
	for _, it := range f.items {
		credit -= min(it.Amount, 0)
	}
	if credit == 0 || !f.itemized {
		return ""
	}
	amount, err := sdk.FormatDecimal(credit, f.p.Currency)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("The amounts are after discounts and credits of %s %s, shared out over the lines.", f.p.Currency, amount)
}

// goods: one of the lines is not a service (SAC codes start with 99).
func goods(lines []Line) bool {
	for _, l := range lines {
		if l.Code != "" && !strings.HasPrefix(l.Code, "99") {
			return true
		}
	}
	return false
}

// taxes fills in the tax of every line, from what was counted before (before[i], for credit notes)
// so that all parts add up to the whole.
func taxes(lines []Line, before []int64, r regime) (taxable, total int64, parts []tax.Part) {
	type key struct {
		name string
		rate int
	}
	sums, order := map[key]int64{}, []key{}
	add := func(k key, v int64) {
		if _, ok := sums[k]; !ok {
			order = append(order, k)
		}
		sums[k] += v
	}
	for n := range lines {
		l := &lines[n]
		var b int64
		if before != nil {
			b = before[n]
		}
		halves := r.india && r.intra
		l.TaxAmount = tax.Included(b+l.Amount, l.TaxRate, halves) - tax.Included(b, l.TaxRate, halves)
		l.TaxableAmount = l.Amount - l.TaxAmount
		taxable, total = taxable+l.TaxableAmount, total+l.TaxAmount
		switch {
		case !r.registered:
		case r.india && r.intra:
			add(key{"CGST", l.TaxRate}, l.TaxAmount/2)
			add(key{tax.StateTax(r.place), l.TaxRate}, l.TaxAmount/2)
		case r.india:
			add(key{"IGST", l.TaxRate}, l.TaxAmount)
		default:
			add(key{r.name, l.TaxRate}, l.TaxAmount)
		}
	}
	for _, k := range order {
		n := 1
		if k.name == "CGST" || k.name == "SGST" || k.name == "UTGST" {
			n = 2
		}
		parts = append(parts, tax.Part{Name: k.name, Rate: tax.Percent(k.rate, n), Amount: sums[k]})
	}
	return taxable, total, parts
}

func (r regime) title(kind string, taxAmount int64) string {
	switch {
	case kind == KindCreditNote:
		return "Credit note"
	case !r.registered:
		return "Invoice"
	case r.india && taxAmount == 0 && !r.foreign:
		return "Bill of supply"
	}
	return "Tax invoice"
}

// notes are the statements the law asks for.
func (r regime) notes(taxAmount int64) []string {
	if !r.india || !r.registered {
		return nil
	}
	out := []string{"Tax is not payable on reverse charge basis."}
	if r.foreign && taxAmount == 0 {
		out = append(out, "Supply meant for export under bond or letter of undertaking without payment of integrated tax.")
	}
	return out
}

// number takes the next number of the series, in the transaction.
func number(ctx context.Context, tx db.Tx, sc db.Scope, prefix string, india bool, date time.Time) (string, error) {
	year := date.Format("2006")
	if india { // financial year from April: 2627 for 2026-27
		y := date.Year()
		if date.Month() < time.April {
			y--
		}
		year = fmt.Sprintf("%02d%02d", y%100, (y+1)%100)
	}
	series := prefix + "-" + year + "-"
	var n int64
	err := tx.QueryRow(ctx, `INSERT INTO invoice_counters (tenant_id, environment, series, last) VALUES ($1,$2,$3,1)
		ON CONFLICT (tenant_id, environment, series) DO UPDATE SET last = invoice_counters.last + 1 RETURNING last`,
		sc.TenantID, sc.Environment, series).Scan(&n)
	return fmt.Sprintf("%s%05d", series, n), err
}

func (s *Service) location(t *tenant.Tenant) *time.Location {
	if l, err := time.LoadLocation(t.Timezone); err == nil {
		return l
	}
	return time.UTC
}

// Make issues the invoice of a payment. manual: asked for through the API or the customer's page,
// so a missing detail is an error instead of a draft. by: who asked.
func (s *Service) Make(ctx context.Context, sc db.Scope, paymentID string, q *Request, manual bool, by string) (*Invoice, error) {
	if q != nil {
		if err := q.validate(); err != nil {
			return nil, err
		}
	}
	var out *Invoice
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := s.make(ctx, tx, sc, paymentID, q, manual, by, &out); err != nil || out == nil {
			return err
		}
		// In the same transaction: a retry of the request finds the invoice instead of issuing another.
		return idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), out.ID)
	})
	return out, err
}

func (s *Service) make(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string, q *Request, manual bool, by string, result **Invoice) error {
	var out *Invoice
	defer func() { *result = out }()
	{
		f, err := s.facts(ctx, tx, sc, paymentID, false)
		if err != nil {
			return err
		}
		p := f.p
		if p.Status != sm.PaymentSucceeded || p.AmountCaptured <= 0 || p.MandateRole == "setup" {
			if !manual {
				return nil
			}
			return apierr.Transition("payment %s has not succeeded, or only set up recurring payments", paymentID)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO invoices (id, tenant_id, environment, kind, status, payment_id, order_id, customer_id, currency, amount, created_by)
			VALUES ($1,$2,$3,'invoice','draft',$4,NULLIF($5,''),NULLIF($6,''),$7,$8,NULLIF($9,'')) ON CONFLICT (payment_id) WHERE kind = 'invoice' DO NOTHING`,
			ids.New(ids.Invoice), sc.TenantID, sc.Environment, p.ID, p.OrderID, p.CustomerID, p.Currency, p.AmountCaptured, by); err != nil {
			return err
		}
		inv, err := s.read(ctx, tx, sc, `i.payment_id=$3 AND i.kind='invoice' FOR UPDATE OF i`, p.ID)
		if err != nil {
			return err
		}
		out = inv
		if inv.Status == StatusIssued {
			if manual {
				return apierr.Transition("payment %s already has invoice %s", paymentID, inv.Number)
			}
			return s.credit(ctx, tx, f, inv)
		}
		if p.AmountRefunded >= p.AmountCaptured {
			if manual {
				return apierr.Transition("payment %s was refunded in full", paymentID)
			}
			out = nil
			_, err := tx.Exec(ctx, `DELETE FROM invoices WHERE id=$1 AND tenant_id=$2`, inv.ID, sc.TenantID)
			return err
		}
		b := f.buyer(q)
		first, err := f.lines(q, regime{registered: f.cfg.TaxID != ""})
		if err != nil {
			return err
		}
		r, reason := f.regime(q, b, goods(first))
		lines, err := f.lines(q, r) // the rate can depend on the place of supply
		if err != nil {
			return err
		}
		taxable, total, parts := taxes(lines, nil, r)
		if reason == "" && r.india && r.registered && !registeredBuyer(b) && p.Currency == "INR" && taxable >= buyerDetailsFrom &&
			(b.Name == "" || b.Address == nil || b.Address.Line1 == "") {
			reason = ReasonBuyer
		}
		if reason != "" {
			if manual {
				return apierr.Param("invoice_details_missing", reasonField[reason], "%s", reasonText[reason]).WithDetails(map[string]any{"draft_reason": reason})
			}
			newDraft := inv.DraftReason == ""
			if _, err := tx.Exec(ctx, `UPDATE invoices SET draft_reason=$3 WHERE id=$1 AND tenant_id=$2`, inv.ID, sc.TenantID, reason); err != nil {
				return err
			}
			inv.DraftReason = reason
			if newDraft {
				s.mail(ctx, tx, f, inv)
			}
			return nil
		}
		prefix, _ := f.cfg.Numbers()
		num, err := number(ctx, tx, sc, prefix, r.india, s.now().In(s.location(f.t)))
		if err != nil {
			return err
		}
		at := s.now() // after the number: a later number never has an earlier date
		date := at.In(s.location(f.t))
		note := strings.Join(slices.DeleteFunc(append(r.notes(total), f.itemsNote(), f.cfg.Note, noteOf(q)), func(s string) bool { return s == "" }), "\n")
		if err := s.issue(ctx, tx, sc, inv.ID, b, issued{number: num, title: r.title(KindInvoice, total), at: at, date: date, lines: lines,
			parts: parts, taxable: taxable, tax: total, seller: seller(f.cfg, r), place: r.place, note: strings.TrimSpace(note)}); err != nil {
			return err
		}
		if out, err = s.read(ctx, tx, sc, `i.id=$3`, inv.ID); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, out); err != nil {
			return err
		}
		s.mail(ctx, tx, f, out)
		return s.credit(ctx, tx, f, out)
	}
}

func registeredBuyer(b Party) bool { return b.TaxID != "" && tax.ValidGSTIN(b.TaxID) }

// reasonField is the request field that supplies what is missing.
var reasonField = map[string]string{ReasonState: "buyer.address.state", ReasonBuyer: "buyer.name", ReasonBuyerTaxID: "buyer.tax_id"}

var reasonText = map[string]string{
	ReasonState:      "the customer's state is not known: send buyer.address.state or place_of_supply",
	ReasonBuyer:      "an invoice of INR 50,000 or more to a buyer without a GSTIN needs their name and address",
	ReasonBuyerTaxID: "the buyer's tax_id is not a valid GSTIN",
}

func noteOf(q *Request) string {
	if q == nil {
		return ""
	}
	return q.Note
}

func seller(cfg *tenant.Invoicing, r regime) Party {
	a := cfg.Address
	if r.india && r.home != "" {
		a.State = tax.StateName(r.home)
	}
	return Party{Name: strings.TrimSpace(cfg.LegalName), TaxID: cfg.TaxID, Address: &a}
}

type issued struct {
	number, title, place, note string
	at, date                   time.Time
	lines                      []Line
	parts                      []tax.Part
	taxable, tax               int64
	seller                     Party
}

// issue turns a draft into an issued document, with the buyer's details encrypted.
func (s *Service) issue(ctx context.Context, tx db.Tx, sc db.Scope, id string, b Party, x issued) error {
	enc := func(col, v string) ([]byte, error) {
		if v == "" {
			return nil, nil
		}
		return s.Engine.Vault.EncryptField(ctx, tx, sc, "invoices", id, col, []byte(v))
	}
	name, err := enc("buyer_name_enc", b.Name)
	if err != nil {
		return err
	}
	taxID, err := enc("buyer_tax_id_enc", b.TaxID)
	if err != nil {
		return err
	}
	var addr []byte
	if b.Address != nil {
		if addr, err = enc("buyer_address_enc", string(mustJSON(b.Address))); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE invoices SET status='issued', draft_reason=NULL, number=$3, title=$4, issued_at=$5, issue_date=$6::date, lines=$7,
		taxes=$8, taxable_amount=$9, tax_amount=$10, seller=$11, place_of_supply=NULLIF($12,''), buyer_name_enc=$13, buyer_tax_id_enc=$14,
		buyer_address_enc=$15, note=NULLIF($16,'') WHERE id=$1 AND tenant_id=$2`, id, sc.TenantID, x.number, x.title, x.at, x.date.Format(time.DateOnly),
		mustJSON(x.lines), mustJSON(x.parts), x.taxable, x.tax, mustJSON(x.seller), x.place, name, taxID, addr, x.note)
	return err
}

func (s *Service) emit(ctx context.Context, tx db.Tx, i *Invoice) error {
	typ := "invoice.issued"
	if i.Kind == KindCreditNote {
		typ = "credit_note.issued"
	}
	_, err := outbox.Emit(ctx, tx, i.scope(), outbox.Event{Type: typ, ObjectType: "invoice", ObjectID: i.ID, Sequence: 1, Object: s.Render(i, false)})
	return err
}

// mail sends a live document to the customer, or asks them for what a draft needs.
func (s *Service) mail(ctx context.Context, tx db.Tx, f *facts, i *Invoice) {
	if i.Environment != "live" || !f.cfg.Email || f.email == "" || !s.Mail.Enabled() {
		return
	}
	err := s.Mail.Invoice(ctx, tx, notify.Invoice{To: f.email, Tenant: f.t.Name, Title: i.Title, Number: i.Number, Amount: i.Amount,
		Currency: i.Currency, Draft: i.Status == StatusDraft, URL: s.URL(i.ID)})
	if err != nil && !errors.Is(err, notify.ErrRecipient) {
		s.Log.Warn("invoice e-mail not queued", "invoice_id", i.ID, "error", err)
	}
}
