package checkout

import (
	"context"
	"net/http"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// The page of an invoice or credit note (internal/invoices), to print or keep. A draft asks the
// customer for what it needs, such as their state.
//
//	GET  /checkout/invoice/{invoice_id}?token=
//	POST /checkout/invoice/{invoice_id}/details   the customer's details for a draft

// InvoicePage is what the page shows. Amounts are minor units of Currency.
type InvoicePage struct {
	Scope                        db.Scope
	Draft                        bool
	DraftReason                  string // see internal/invoices
	NeedsBuyer                   bool   // the draft needs the buyer's name and address
	Title, Number, Date          string
	OrderID, Currency            string
	OriginalNumber, OriginalDate string // of the invoice a credit note belongs to
	Amount, Taxable, Tax         int64
	Seller, Buyer                InvoiceParty
	Place                        string
	India                        bool
	Lines                        []InvoiceLine
	Taxes                        []InvoiceTax
	Notes                        []string
	States                       [][2]string // for the draft form: code and name
}

// InvoiceParty is the seller or the buyer.
type InvoiceParty struct {
	Name, TaxID string
	Address     []string
}

// InvoiceLine is one item.
type InvoiceLine struct {
	Description, Code, Quantity, Rate string
	Taxable, Tax, Amount              int64
}

// InvoiceTax is one tax in the totals.
type InvoiceTax struct {
	Label  string
	Amount int64
}

// InvoiceDetails are what the customer gives for a draft.
type InvoiceDetails struct{ Name, TaxID, Line1, City, State, PostalCode string }

// Invoices is implemented by the invoices package.
type Invoices interface {
	InvoicePage(ctx context.Context, id string) (*InvoicePage, error)
	CompleteInvoice(ctx context.Context, id string, d InvoiceDetails) error
	// PaymentInvoice is the page of a payment's invoice, or "".
	PaymentInvoice(ctx context.Context, sc db.Scope, paymentID string) string
	CheckToken(id, token string) bool
	Token(id string) string
}

type invoiceView struct {
	*InvoicePage
	Amount, Taxable, Tax string
	Lines                []invoiceLineView
	Taxes                []invoiceTaxView
}

type invoiceLineView struct{ Description, Code, Quantity, Rate, Taxable, Tax, Amount string }

type invoiceTaxView struct{ Label, Amount string }

func (s *Service) invoicePage(id string) hostedPage {
	return hostedPage{id: id, path: s.basePath() + "/checkout/invoice/" + id, param: "token"}
}

func (s *Service) handleInvoicePage(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("invoice_id")
	if s.Invoices == nil || !ids.Valid(id, ids.Invoice) {
		return notFoundPage()
	}
	page := s.invoicePage(id)
	_, done, err := s.openPage(w, r, page, func(token string) error { return s.invoiceToken(id, token) })
	if err != nil || done {
		return err
	}
	x, err := s.Invoices.InvoicePage(r.Context(), id)
	if err != nil {
		return err
	}
	t, err := s.tenants.Get(r.Context(), x.Scope.TenantID)
	if err != nil {
		return err
	}
	v := s.newView(t, "", x.Scope.Environment)
	v.State, v.Title, v.Heading, v.Wide = "invoice", x.Title, x.Title, true
	v.Amount, v.AmountLabel = formatAmount(x.Amount, x.Currency), "Total"
	v.FormAction, v.ClientSecret = page.path+"/details", s.Invoices.Token(id)
	v.Root = rootData{Kind: "payment", PaymentID: id, ClientSecret: v.ClientSecret, Done: true}
	iv := &invoiceView{InvoicePage: x, Amount: v.Amount, Taxable: formatAmount(x.Taxable, x.Currency), Tax: formatAmount(x.Tax, x.Currency)}
	for _, l := range x.Lines {
		iv.Lines = append(iv.Lines, invoiceLineView{Description: l.Description, Code: l.Code, Quantity: l.Quantity, Rate: l.Rate,
			Taxable: formatAmount(l.Taxable, x.Currency), Tax: formatAmount(l.Tax, x.Currency), Amount: formatAmount(l.Amount, x.Currency)})
	}
	for _, p := range x.Taxes {
		iv.Taxes = append(iv.Taxes, invoiceTaxView{Label: p.Label, Amount: formatAmount(p.Amount, x.Currency)})
	}
	if x.Draft {
		v.Title, v.Heading = "Your invoice", "Your invoice"
		v.Message = "Please add your details so that " + v.MerchantOr + " can make your invoice."
	}
	v.Invoice = iv
	s.setPageCookie(w, page, v.ClientSecret, confirmingPageCookie)
	s.renderPage(w, v)
	return nil
}

func (s *Service) invoiceToken(id, token string) error {
	if !s.Invoices.CheckToken(id, token) {
		return payments.ErrNotFound
	}
	return nil
}

// handleInvoiceDetails takes the customer's details for a draft. The token in the form proves that
// our page sent it.
func (s *Service) handleInvoiceDetails(w http.ResponseWriter, r *http.Request) error {
	id, token := r.PathValue("invoice_id"), r.PostFormValue("token")
	if s.Invoices == nil || !ids.Valid(id, ids.Invoice) {
		return notFoundPage()
	}
	if err := s.invoiceToken(id, token); err != nil {
		countWrongSecret(token, err)
		return err
	}
	err := s.Invoices.CompleteInvoice(r.Context(), id, InvoiceDetails{Name: r.PostFormValue("name"), TaxID: r.PostFormValue("tax_id"),
		Line1: r.PostFormValue("line1"), City: r.PostFormValue("city"), State: r.PostFormValue("state"), PostalCode: r.PostFormValue("postal_code")})
	if ae, ok := apierr.As(err); ok && ae.Status() < http.StatusInternalServerError && !isNotFound(err) {
		return &pageError{status: http.StatusBadRequest, heading: "Please check your details", message: ae.Message}
	}
	if err != nil {
		return err
	}
	page := s.invoicePage(id)
	redirectPage(w, r, page.url(token, s.hasPageCookie(r, page, token)))
	return nil
}
