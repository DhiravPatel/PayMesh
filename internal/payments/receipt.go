package payments

import (
	"context"
	"errors"
	"net/url"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/messages"
	"github.com/paymesh/paymesh/internal/notify"
)

// Receipts of succeeded payments: a page (internal/checkout/receipt.go) and, with the account setting
// email_receipts, an e-mail in live mode.

// ReceiptToken authorises the receipt page of a payment, and nothing else.
func (e *Engine) ReceiptToken(paymentID string) string { return e.PageToken("receipt:" + paymentID) }

// CheckReceiptToken verifies a receipt token.
func (e *Engine) CheckReceiptToken(paymentID, token string) bool {
	return e.CheckPageToken("receipt:"+paymentID, token)
}

// ReceiptURL is the receipt page of a payment.
func (e *Engine) ReceiptURL(paymentID string) string {
	if e.BaseURL == "" {
		return ""
	}
	return e.BaseURL + "/checkout/receipt/" + paymentID + "?token=" + url.QueryEscape(e.ReceiptToken(paymentID))
}

// PaidAt is when the payment's successful attempt completed (zero if there is none).
func (e *Engine) PaidAt(ctx context.Context, s db.Scope, paymentID string) (time.Time, error) {
	var at *time.Time
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT min(completed_at) FROM payment_attempts WHERE payment_id=$1 AND tenant_id=$2 AND status=$3`,
			paymentID, s.TenantID, string(sdk.AttemptSucceeded)).Scan(&at)
	})
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// mailReceipt queues the receipt e-mail, and the receipt message when the merchant's message endpoint
// asks for receipts. A payment is recorded whether or not that works.
func (e *Engine) mailReceipt(ctx context.Context, tx db.Tx, p *Payment) {
	e.messageReceipt(ctx, tx, p)
	if p.Environment != "live" || p.MandateRole == "setup" || !e.Mail.Enabled() || e.Tenants == nil {
		return
	}
	t, err := e.Tenants.Get(ctx, p.TenantID)
	if err != nil || !t.Settings.EmailReceipts {
		return
	}
	d, err := e.details(ctx, tx, p)
	if err != nil || d.Customer == nil || d.Customer.Email == "" {
		return
	}
	err = e.Mail.Receipt(ctx, tx, notify.Receipt{To: d.Customer.Email, Tenant: t.Name, Amount: p.AmountCaptured, Currency: p.Currency,
		OrderID: p.OrderID, Description: p.Description, URL: e.ReceiptURL(p.ID)})
	if err != nil && !errors.Is(err, notify.ErrRecipient) {
		e.Log.Warn("receipt e-mail not queued", "payment_id", p.ID, "error", err)
	}
}

// messageReceipt queues a receipt by SMS or WhatsApp to the customer's phone number. Whether
// receipts go by message is the endpoint's choice (its kinds), not the e-mail setting.
func (e *Engine) messageReceipt(ctx context.Context, tx db.Tx, p *Payment) {
	if p.MandateRole == "setup" || !e.Messages.Enabled() || e.Tenants == nil {
		return
	}
	d, err := e.details(ctx, tx, p)
	if err != nil || d.Customer == nil || d.Customer.Phone == "" {
		return
	}
	t, err := e.Tenants.Get(ctx, p.TenantID)
	if err != nil {
		return
	}
	amount, err := sdk.FormatDecimal(p.AmountCaptured, p.Currency)
	if err != nil {
		return
	}
	amount = p.Currency + " " + amount
	url := e.ReceiptURL(p.ID)
	text := t.Name + " received your payment of " + amount + ". Receipt: " + url
	// A savepoint: a message that cannot be queued must not undo the payment's change.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return
	}
	if _, err := e.Messages.Send(ctx, sp, p.Scope(), messages.Message{Kind: messages.KindReceipt, To: d.Customer.Phone, ObjectType: "payment",
		ObjectID: p.ID, Text: text, Variables: map[string]string{"merchant": t.Name, "amount": amount, "order_id": p.OrderID,
			"description": p.Description, "url": url}}); err != nil {
		e.Log.Warn("receipt message not queued", "payment_id", p.ID, "error", err)
		_ = sp.Rollback(ctx)
		return
	}
	_ = sp.Commit(ctx)
}
