// Package invoices issues tax invoices for payments and credit notes for refunds (Indian GST and a
// single tax elsewhere). Prices include tax. An issued document never changes; numbers have no gaps.
package invoices

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tax"
)

// Kinds, statuses and the reasons why an invoice is still a draft.
const (
	KindInvoice    = "invoice"
	KindCreditNote = "credit_note"

	StatusDraft  = "draft"
	StatusIssued = "issued"

	ReasonState      = "buyer_state_unknown"
	ReasonBuyer      = "buyer_details_required"
	ReasonBuyerTaxID = "buyer_tax_id_invalid"
)

// Service issues invoices.
type Service struct {
	DB     *db.DB
	Engine *payments.Engine
	Mail   *notify.Mailer // may be nil
	Log    *slog.Logger
	Now    func() time.Time // tests
	// Items returns the parts of what a payment paid (a subscription charge), or none. Set by serve.
	Items func(ctx context.Context, tx db.Tx, sc db.Scope, paymentID string) ([]Item, error)
}

// Item is a part of a payment. A credit is negative.
type Item struct {
	Description string
	Amount      int64
}

// New returns the service.
func New(d *db.DB, e *payments.Engine, mail *notify.Mailer, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: d, Engine: e, Mail: mail, Log: log.With("component", "invoices")}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Line is one item. Amount includes its tax.
type Line struct {
	Description   string `json:"description"`
	Code          string `json:"code,omitempty"`
	Quantity      int64  `json:"quantity"`
	Unit          string `json:"unit,omitempty"`
	Amount        int64  `json:"amount"`
	TaxRate       int    `json:"tax_rate"`
	TaxableAmount int64  `json:"taxable_amount"`
	TaxAmount     int64  `json:"tax_amount"`
}

// Party is the seller or the buyer.
type Party struct {
	Name    string       `json:"name,omitempty"`
	TaxID   string       `json:"tax_id,omitempty"`
	Address *tax.Address `json:"address,omitempty"`
}

// Place is a place of supply.
type Place struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Invoice is an invoices row.
type Invoice struct {
	ID, TenantID, Environment      string
	Kind, Status, DraftReason      string
	Number, Title                  string
	IssuedAt                       *time.Time
	IssueDate                      string
	PaymentID, OrderID             string
	CustomerID, InvoiceID          string
	RefundID                       string
	Currency                       string
	Amount, Taxable, Tax, Credited int64
	Lines                          []Line
	Taxes                          []tax.Part
	Seller                         Party
	Place                          string
	Buyer                          Party
	Reason, Note, CreatedBy        string
	CreatedAt                      time.Time
	// OriginalNumber and OriginalDate are those of the invoice a credit note belongs to.
	OriginalNumber, OriginalDate string
}

func (i *Invoice) scope() db.Scope { return db.Scope{TenantID: i.TenantID, Environment: i.Environment} }

// Object is the API representation.
type Object struct {
	ID             string      `json:"id"`
	Object         string      `json:"object"`
	Kind           string      `json:"kind"`
	Status         string      `json:"status"`
	DraftReason    string      `json:"draft_reason,omitempty"`
	Number         string      `json:"number,omitempty"`
	Title          string      `json:"title,omitempty"`
	IssuedAt       *stamp.Time `json:"issued_at,omitempty"`
	IssueDate      string      `json:"issue_date,omitempty"`
	PaymentID      string      `json:"payment_id"`
	OrderID        string      `json:"order_id,omitempty"`
	CustomerID     string      `json:"customer_id,omitempty"`
	InvoiceID      string      `json:"invoice_id,omitempty"`
	RefundID       string      `json:"refund_id,omitempty"`
	Currency       string      `json:"currency"`
	Amount         int64       `json:"amount"`
	TaxableAmount  int64       `json:"taxable_amount"`
	TaxAmount      int64       `json:"tax_amount"`
	AmountCredited int64       `json:"amount_credited"`
	Lines          []Line      `json:"lines"`
	Taxes          []tax.Part  `json:"taxes"`
	Seller         Party       `json:"seller"`
	Buyer          *Party      `json:"buyer,omitempty"`
	PlaceOfSupply  *Place      `json:"place_of_supply,omitempty"`
	Reason         string      `json:"reason,omitempty"`
	Note           string      `json:"note,omitempty"`
	// URL is the page of the document. It shows the buyer, so only callers who may see them get it.
	URL       string     `json:"url,omitempty"`
	Livemode  bool       `json:"livemode"`
	CreatedAt stamp.Time `json:"created_at"`
}

// Render renders an invoice; full shows the buyer's details unmasked.
func (s *Service) Render(i *Invoice, full bool) Object {
	o := Object{ID: i.ID, Object: "invoice", Kind: i.Kind, Status: i.Status, DraftReason: i.DraftReason, Number: i.Number, Title: i.Title,
		IssuedAt: stamp.Ptr(i.IssuedAt), IssueDate: i.IssueDate, PaymentID: i.PaymentID, OrderID: i.OrderID, CustomerID: i.CustomerID,
		InvoiceID: i.InvoiceID, RefundID: i.RefundID, Currency: i.Currency, Amount: i.Amount, TaxableAmount: i.Taxable, TaxAmount: i.Tax,
		AmountCredited: i.Credited, Lines: i.Lines, Taxes: i.Taxes, Seller: i.Seller, Reason: i.Reason, Note: i.Note,
		Livemode: i.Environment == "live", CreatedAt: stamp.At(i.CreatedAt)}
	if o.Lines == nil {
		o.Lines = []Line{}
	}
	if o.Taxes == nil {
		o.Taxes = []tax.Part{}
	}
	if i.Place != "" {
		o.PlaceOfSupply = &Place{Code: i.Place, Name: tax.StateName(i.Place)}
	}
	if full { // the page shows the buyer unmasked
		o.URL = s.URL(i.ID)
	}
	if b := i.Buyer; b != (Party{}) {
		if !full {
			b = Party{Name: customers.MaskName(b.Name), TaxID: customers.MaskPhone(b.TaxID), Address: customers.MaskAddress(b.Address)}
		}
		o.Buyer = &b
	}
	return o
}

// Token opens the page of a document, and nothing else.
func (s *Service) Token(id string) string { return s.Engine.PageToken("invoice:" + id) }

// CheckToken verifies such a token.
func (s *Service) CheckToken(id, token string) bool {
	return s.Engine.CheckPageToken("invoice:"+id, token)
}

// URL is the page of a document.
func (s *Service) URL(id string) string {
	if s.Engine.BaseURL == "" {
		return ""
	}
	return s.Engine.BaseURL + "/checkout/invoice/" + id + "?token=" + url.QueryEscape(s.Token(id))
}

const cols = `i.id, i.tenant_id, i.environment, i.kind, i.status, coalesce(i.draft_reason,''), coalesce(i.number,''), coalesce(i.title,''),
	i.issued_at, coalesce(to_char(i.issue_date, 'YYYY-MM-DD'),''), i.payment_id, coalesce(i.order_id,''), coalesce(i.customer_id,''),
	coalesce(i.invoice_id,''), coalesce(i.refund_id,''), i.currency, i.amount, i.taxable_amount, i.tax_amount, i.amount_credited, i.lines, i.taxes,
	i.seller, coalesce(i.place_of_supply,''), i.buyer_name_enc, i.buyer_tax_id_enc, i.buyer_address_enc, coalesce(i.reason,''), coalesce(i.note,''),
	coalesce(i.created_by,''), i.created_at, coalesce(o.number,''), coalesce(to_char(o.issue_date, 'YYYY-MM-DD'),'')`

const from = ` FROM invoices i LEFT JOIN invoices o ON o.id = i.invoice_id `

func (s *Service) scan(ctx context.Context, tx db.Tx, row pgx.Row) (*Invoice, error) {
	var i Invoice
	var lines, taxes, seller, name, taxID, addr []byte
	if err := row.Scan(&i.ID, &i.TenantID, &i.Environment, &i.Kind, &i.Status, &i.DraftReason, &i.Number, &i.Title, &i.IssuedAt, &i.IssueDate,
		&i.PaymentID, &i.OrderID, &i.CustomerID, &i.InvoiceID, &i.RefundID, &i.Currency, &i.Amount, &i.Taxable, &i.Tax, &i.Credited, &lines, &taxes,
		&seller, &i.Place, &name, &taxID, &addr, &i.Reason, &i.Note, &i.CreatedBy, &i.CreatedAt, &i.OriginalNumber, &i.OriginalDate); err != nil {
		return nil, db.NotFound(err)
	}
	if err := errors.Join(json.Unmarshal(lines, &i.Lines), json.Unmarshal(taxes, &i.Taxes), json.Unmarshal(seller, &i.Seller)); err != nil {
		return nil, err
	}
	dec := func(col string, b []byte) (string, error) {
		if b == nil {
			return "", nil
		}
		v, err := s.Engine.Vault.DecryptField(ctx, tx, i.scope(), "invoices", i.ID, col, b)
		return string(v), err
	}
	var err error
	if i.Buyer.Name, err = dec("buyer_name_enc", name); err != nil {
		return nil, err
	}
	if i.Buyer.TaxID, err = dec("buyer_tax_id_enc", taxID); err != nil {
		return nil, err
	}
	a, err := dec("buyer_address_enc", addr)
	if err != nil {
		return nil, err
	}
	if a != "" {
		i.Buyer.Address = &tax.Address{}
		if err := json.Unmarshal([]byte(a), i.Buyer.Address); err != nil {
			return nil, err
		}
	}
	return &i, nil
}

func (s *Service) read(ctx context.Context, tx db.Tx, sc db.Scope, where string, args ...any) (*Invoice, error) {
	return s.scan(ctx, tx, tx.QueryRow(ctx, `SELECT `+cols+from+`WHERE i.tenant_id=$1 AND i.environment=$2 AND `+where,
		append([]any{sc.TenantID, sc.Environment}, args...)...))
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func isMissing(err error) bool { return errors.Is(err, db.ErrNotFound) }
