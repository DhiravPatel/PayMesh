package payments

import (
	"context"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// JobInvoice makes the invoice of a payment, or the credit note of a refund (internal/invoices).
// Payload: payment_id and, for a credit note, refund_id.
const JobInvoice = "invoice.make"

// queueInvoice queues it in the transaction that records the money.
func (e *Engine) queueInvoice(ctx context.Context, tx db.Tx, p *Payment, refundID string) error {
	if e.Tenants == nil || p.MandateRole == "setup" {
		return nil
	}
	t, err := e.Tenants.Get(ctx, p.TenantID)
	if err != nil {
		return err
	}
	// A refund's job always runs: it does nothing for a payment without an invoice.
	if refundID == "" && (t.Settings.Invoicing == nil || !t.Settings.Invoicing.Automatic) {
		return nil
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobInvoice, TenantID: p.TenantID, Environment: p.Environment, RunAt: e.now(),
		Payload: map[string]string{"payment_id": p.ID, "refund_id": refundID}, UniqueKey: JobInvoice + ":" + p.ID + ":" + refundID})
}

// ForInvoice loads a payment with its customer and addresses.
func (e *Engine) ForInvoice(ctx context.Context, tx db.Tx, s db.Scope, id string) (*Payment, *Details, error) {
	p, err := loadPayment(ctx, tx, s, id, false)
	if err != nil {
		return nil, nil, err
	}
	d, err := e.details(ctx, tx, p)
	return p, d, err
}

// RefundPart is a refund of the payment itself (not of a duplicate).
type RefundPart struct {
	ID     string
	Amount int64
}

// SucceededRefunds lists the refunds of the payment that went through, oldest first.
func SucceededRefunds(ctx context.Context, tx db.Tx, s db.Scope, paymentID string) ([]RefundPart, error) {
	rows, err := tx.Query(ctx, `SELECT r.id, r.amount FROM refunds r JOIN payment_attempts a ON a.id = r.attempt_id
		WHERE r.payment_id=$1 AND r.tenant_id=$2 AND r.environment=$3 AND r.status='succeeded' AND r.provider_payment_id IS NULL AND NOT a.duplicate_capture
		ORDER BY r.completed_at, r.id`, paymentID, s.TenantID, s.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RefundPart
	for rows.Next() {
		var r RefundPart
		if err := rows.Scan(&r.ID, &r.Amount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
