package invoices

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/tax"
)

// The page of a document (internal/checkout/invoice.go). Whoever has its link sees the buyer's
// details, as on a paper invoice.

func (s *Service) scopeOf(ctx context.Context, id string) (sc db.Scope, err error) {
	err = s.DB.System(ctx, func(tx db.Tx) error {
		return db.NotFound(tx.QueryRow(ctx, `SELECT tenant_id, environment FROM invoices WHERE id=$1`, id).Scan(&sc.TenantID, &sc.Environment))
	})
	return sc, err
}

func (s *Service) load(ctx context.Context, id string) (*Invoice, error) {
	sc, err := s.scopeOf(ctx, id)
	if err != nil {
		return nil, err
	}
	var i *Invoice
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		i, err = s.read(ctx, tx, sc, `i.id=$3`, id)
		return err
	})
	return i, err
}

func lines(a *tax.Address, india bool) []string {
	if a == nil {
		return nil
	}
	var out []string
	for _, l := range []string{a.Line1, a.Line2, strings.TrimSpace(a.City + " " + a.PostalCode)} {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	state := a.State
	if india && tax.State(state) != "" {
		state = tax.StateName(tax.State(state)) + " (" + tax.State(state) + ")"
	}
	if s := strings.TrimSpace(strings.Trim(state+", "+a.Country, ", ")); s != "" {
		out = append(out, s)
	}
	return out
}

func date(d string) string {
	t, err := time.Parse(time.DateOnly, d)
	if err != nil {
		return d
	}
	return t.Format("2 January 2006")
}

// InvoicePage implements checkout.Invoices.
func (s *Service) InvoicePage(ctx context.Context, id string) (*checkout.InvoicePage, error) {
	i, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	india := i.Seller.Address != nil && i.Seller.Address.Country == "IN"
	out := &checkout.InvoicePage{Scope: i.scope(), Draft: i.Status == StatusDraft, DraftReason: i.DraftReason, Title: i.Title, Number: i.Number,
		Date: date(i.IssueDate), OrderID: i.OrderID, Currency: i.Currency, OriginalNumber: i.OriginalNumber, OriginalDate: date(i.OriginalDate),
		Amount: i.Amount, Taxable: i.Taxable, Tax: i.Tax, India: india,
		Seller: checkout.InvoiceParty{Name: i.Seller.Name, TaxID: i.Seller.TaxID, Address: lines(i.Seller.Address, india)},
		Buyer:  checkout.InvoiceParty{Name: i.Buyer.Name, TaxID: i.Buyer.TaxID, Address: lines(i.Buyer.Address, india)}}
	if i.Place != "" {
		out.Place = tax.StateName(i.Place) + " (" + i.Place + ")"
	}
	for _, l := range i.Lines {
		out.Lines = append(out.Lines, checkout.InvoiceLine{Description: l.Description, Code: l.Code, Quantity: strings.TrimSpace(strconv.FormatInt(l.Quantity, 10) + " " + l.Unit),
			Rate: tax.Percent(l.TaxRate, 1) + "%", Taxable: l.TaxableAmount, Tax: l.TaxAmount, Amount: l.Amount})
	}
	for _, p := range i.Taxes {
		out.Taxes = append(out.Taxes, checkout.InvoiceTax{Label: p.Name + " " + p.Rate + "%", Amount: p.Amount})
	}
	if i.Note != "" {
		out.Notes = strings.Split(i.Note, "\n")
	}
	if out.Draft {
		out.States = tax.States()
		out.NeedsBuyer = i.DraftReason == ReasonBuyer || india && i.Currency == "INR" && i.Amount >= buyerDetailsFrom
	}
	return out, nil
}

// CompleteInvoice implements checkout.Invoices: the customer's details issue a draft.
func (s *Service) CompleteInvoice(ctx context.Context, id string, d checkout.InvoiceDetails) error {
	i, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if i.Status != StatusDraft {
		return nil // issued meanwhile: the page shows it
	}
	name, taxID := d.Name, d.TaxID
	q := &Request{Buyer: &BuyerInput{Name: &name, TaxID: &taxID, Address: &tax.Address{Line1: d.Line1, City: d.City, PostalCode: d.PostalCode}}, customer: true}
	if d.State == tax.Abroad {
		q.PlaceOfSupply = tax.Abroad // taxed as at home: the customer's word does not make an export
	} else {
		q.Buyer.Address.State, q.Buyer.Address.Country = d.State, "IN"
	}
	_, err = s.Make(ctx, i.scope(), i.PaymentID, q, true, "customer")
	var ae *apierr.Error
	switch {
	case errors.As(err, &ae) && ae.Code == "state_transition_invalid":
		return nil // issued meanwhile: the page shows it
	case errors.As(err, &ae) && ae.Code == "invoice_details_missing":
		return apierr.Invalid("details", "%s", customerText[fmt.Sprint(ae.Details["draft_reason"])])
	}
	return err
}

// customerText says on the invoice page what is missing.
var customerText = map[string]string{
	ReasonState:      "Please choose your state.",
	ReasonBuyer:      "Please enter your name and address: an invoice of INR 50,000 or more needs them.",
	ReasonBuyerTaxID: "This GSTIN is not valid. Leave it empty if your business is not registered for GST.",
}

// PaymentInvoice implements checkout.Invoices.
func (s *Service) PaymentInvoice(ctx context.Context, sc db.Scope, paymentID string) string {
	var id string
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM invoices WHERE tenant_id=$1 AND environment=$2 AND payment_id=$3 AND kind='invoice'`,
			sc.TenantID, sc.Environment, paymentID).Scan(&id)
	})
	if err != nil {
		if !errors.Is(db.NotFound(err), db.ErrNotFound) {
			s.Log.Warn("invoice lookup failed", "payment_id", paymentID, "error", err)
		}
		return ""
	}
	return s.URL(id)
}
