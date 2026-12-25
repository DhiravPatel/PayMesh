package invoices

import (
	"context"
	"math/big"
	"strings"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
)

// Credit notes. Refunds get theirs automatically: together they never credit more than the
// payment's refunded amount, so a refund that was reversed and made again is credited once. The
// invoice row is locked while one is made.

// credit makes the credit notes of the payment's refunds that have none.
func (s *Service) credit(ctx context.Context, tx db.Tx, f *facts, inv *Invoice) error {
	sc := inv.scope()
	refunds, err := payments.SucceededRefunds(ctx, tx, sc, inv.PaymentID)
	if err != nil {
		return err
	}
	var byRefunds int64
	have := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT refund_id, amount FROM invoices WHERE invoice_id=$1 AND tenant_id=$2 AND refund_id IS NOT NULL`, inv.ID, sc.TenantID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var amount int64
		if err := rows.Scan(&id, &amount); err != nil {
			rows.Close()
			return err
		}
		have[id], byRefunds = true, byRefunds+amount
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range refunds {
		if have[r.ID] {
			continue
		}
		amount := min(r.Amount, f.p.AmountRefunded-byRefunds, inv.Amount-inv.Credited)
		if amount <= 0 {
			continue
		}
		if _, err := s.creditNote(ctx, tx, f, inv, amount, r.ID, "refund", "system"); err != nil {
			return err
		}
		byRefunds += amount
	}
	return nil
}

// creditNote issues a credit note of amount against the locked invoice.
func (s *Service) creditNote(ctx context.Context, tx db.Tx, f *facts, inv *Invoice, amount int64, refundID, reason, by string) (*Invoice, error) {
	sc := inv.scope()
	// What earlier credit notes took from each line.
	before := make([]int64, len(inv.Lines))
	rows, err := tx.Query(ctx, `SELECT lines FROM invoices WHERE invoice_id=$1 AND tenant_id=$2`, inv.ID, sc.TenantID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ls []Line
		if err := rows.Scan(&ls); err != nil {
			rows.Close()
			return nil, err
		}
		for n := range min(len(ls), len(before)) {
			before[n] += ls[n].Amount
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The amount is shared out in proportion to what is left of each line; the last credit note
	// takes exactly the rest.
	left := make([]int64, len(inv.Lines))
	var rest int64
	for n, l := range inv.Lines {
		left[n] = l.Amount - before[n]
		rest += left[n]
	}
	if amount > rest {
		return nil, apierr.Invalid("amount", "at most %d is left to credit", rest)
	}
	lines := make([]Line, len(inv.Lines))
	var given int64
	for n, l := range inv.Lines {
		lines[n] = Line{Description: l.Description, Code: l.Code, Quantity: l.Quantity, Unit: l.Unit, TaxRate: l.TaxRate}
		if rest > 0 {
			share := new(big.Int).Mul(big.NewInt(amount), big.NewInt(left[n]))
			lines[n].Amount = share.Div(share, big.NewInt(rest)).Int64()
		}
		given += lines[n].Amount
	}
	for n := 0; given < amount; n = (n + 1) % len(lines) {
		if lines[n].Amount < left[n] {
			lines[n].Amount++
			given++
		}
	}
	r := regimeOf(inv)
	taxable, total, parts := taxes(lines, before, r)
	_, prefix := f.cfg.Numbers()
	num, err := number(ctx, tx, sc, prefix, r.india, s.now().In(s.location(f.t)))
	if err != nil {
		return nil, err
	}
	at := s.now()
	date := at.In(s.location(f.t))
	id := ids.New(ids.Invoice)
	if _, err := tx.Exec(ctx, `INSERT INTO invoices (id, tenant_id, environment, kind, status, payment_id, order_id, customer_id, invoice_id, refund_id,
			currency, amount, reason, created_by)
		VALUES ($1,$2,$3,'credit_note','draft',$4,NULLIF($5,''),NULLIF($6,''),$7,NULLIF($8,''),$9,$10,NULLIF($11,''),NULLIF($12,''))`,
		id, sc.TenantID, sc.Environment, inv.PaymentID, inv.OrderID, inv.CustomerID, inv.ID, refundID, inv.Currency, amount, reason, by); err != nil {
		return nil, err
	}
	if err := s.issue(ctx, tx, sc, id, inv.Buyer, issued{number: num, title: "Credit note", at: at, date: date, lines: lines, parts: parts,
		taxable: taxable, tax: total, seller: inv.Seller, place: inv.Place}); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE invoices SET amount_credited = amount_credited + $3 WHERE id=$1 AND tenant_id=$2`, inv.ID, sc.TenantID, amount); err != nil {
		return nil, err
	}
	inv.Credited += amount
	cn, err := s.read(ctx, tx, sc, `i.id=$3`, id)
	if err != nil {
		return nil, err
	}
	if err := s.emit(ctx, tx, cn); err != nil {
		return nil, err
	}
	s.mail(ctx, tx, f, cn)
	return cn, nil
}

// regimeOf is how an issued invoice was taxed.
func regimeOf(inv *Invoice) regime {
	r := regime{registered: inv.Seller.TaxID != "", place: inv.Place}
	if a := inv.Seller.Address; a != nil {
		r.india = a.Country == "IN"
	}
	if !r.india && len(inv.Taxes) > 0 {
		r.name = inv.Taxes[0].Name
	}
	if r.india && r.registered {
		r.home = inv.Seller.TaxID[:2]
		r.intra = r.place == r.home
	}
	return r
}

// Credit makes the credit notes of a payment's refunds (job), and removes a draft of a payment refunded in full.
func (s *Service) Credit(ctx context.Context, sc db.Scope, paymentID string) error {
	return s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		inv, err := s.read(ctx, tx, sc, `i.payment_id=$3 AND i.kind='invoice' FOR UPDATE OF i`, paymentID)
		if err != nil {
			if isMissing(err) {
				return nil // no invoice: nothing to credit
			}
			return err
		}
		f, err := s.facts(ctx, tx, sc, paymentID, true)
		if err != nil {
			return err
		}
		if inv.Status != StatusIssued {
			if f.p.AmountRefunded >= f.p.AmountCaptured { // nothing is left to invoice
				_, err := tx.Exec(ctx, `DELETE FROM invoices WHERE id=$1 AND tenant_id=$2 AND status='draft'`, inv.ID, sc.TenantID)
				return err
			}
			return nil // issuing it credits the refunds made so far
		}
		return s.credit(ctx, tx, f, inv)
	})
}

// CreditNote issues a credit note for money returned outside PayMesh.
func (s *Service) CreditNote(ctx context.Context, sc db.Scope, invoiceID string, amount int64, reason, by string) (*Invoice, error) {
	if amount <= 0 {
		return nil, apierr.Invalid("amount", "amount must be a positive integer in minor units")
	}
	if len(reason) > 200 || strings.TrimSpace(reason) == "" {
		return nil, apierr.Invalid("reason", "reason must be 1 to 200 characters")
	}
	var out *Invoice
	err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		inv, err := s.read(ctx, tx, sc, `i.id=$3 FOR UPDATE OF i`, invoiceID)
		if err != nil {
			if isMissing(err) {
				return apierr.Missing("invoice", invoiceID)
			}
			return err
		}
		if inv.Kind != KindInvoice || inv.Status != StatusIssued {
			return apierr.Transition("only an issued invoice can be credited")
		}
		f, err := s.facts(ctx, tx, sc, inv.PaymentID, true)
		if err != nil {
			return err
		}
		if out, err = s.creditNote(ctx, tx, f, inv, amount, "", strings.TrimSpace(reason), by); err != nil {
			return err
		}
		// In the same transaction: a retry of the request finds the note instead of issuing another.
		return idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), out.ID)
	})
	return out, err
}
