package checkout

import (
	"context"
	"errors"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

// onPayment is the payments.SessionHook. The engine calls it inside the transaction that saves
// a payment linked to a checkout session (it holds the payment row lock; this takes the session
// row lock, always in that order). It
//
//   - completes the session when its payment succeeds or is authorized (checkout_session.completed),
//     and counts a use of the payment link the session came from;
//   - keeps payment_id pointing at the session's current payment (a new payment replaces a failed
//     one; a stale update of an older failed payment never takes it back);
//   - expires a session past its expiry once its in-flight payment has failed
//     (checkout_session.expired), which the expiry job deliberately leaves to this hook.
//
// A success of a payment whose session is no longer open (late success after expiry, or a
// second payment after completion) is logged; the payment events carry checkout_session_id.
func (s *Service) onPayment(ctx context.Context, tx db.Tx, p *payments.Payment) error {
	if p.CheckoutSessionID == "" {
		return nil
	}
	cs, err := loadSession(ctx, tx, p.Scope(), p.CheckoutSessionID, true)
	if errors.Is(err, db.ErrNotFound) {
		s.log.Warn("payment references an unknown checkout session", "payment_id", p.ID, "checkout_session_id", p.CheckoutSessionID)
		return nil
	}
	if err != nil {
		return err
	}
	status := string(p.Status)
	if cs.Status != StatusOpen {
		if paymentSuccess(status) && cs.PaymentID != p.ID {
			s.log.Warn("payment succeeded for a checkout session that is no longer open",
				"payment_id", p.ID, "checkout_session_id", cs.ID, "session_status", cs.Status, "session_payment_id", cs.PaymentID)
		}
		return nil
	}
	if paymentSuccess(status) {
		cs.PaymentID = p.ID
		if err := s.transition(ctx, tx, cs, StatusComplete); err != nil {
			return err
		}
		if cs.PaymentLinkID != "" {
			return countLinkUse(ctx, tx, cs.scope(), cs.PaymentLinkID)
		}
		return nil
	}
	current := cs.PaymentID == "" || cs.PaymentID == p.ID || !p.Status.Terminal()
	if !current {
		return nil
	}
	if terminalFailure(status) && cs.expiredAt(s.now()) {
		cs.PaymentID = p.ID
		return s.transition(ctx, tx, cs, StatusExpired)
	}
	if cs.PaymentID != p.ID {
		cs.PaymentID = p.ID
		return saveSession(ctx, tx, cs)
	}
	return nil
}

// countLinkUse records a completed payment of a payment link; the link completes when it
// reaches max_uses.
func countLinkUse(ctx context.Context, tx db.Tx, sc db.Scope, linkID string) error {
	_, err := tx.Exec(ctx, `UPDATE payment_links SET uses = uses + 1,
		status = CASE WHEN status = 'active' AND max_uses IS NOT NULL AND uses + 1 >= max_uses THEN 'completed' ELSE status END
		WHERE id = $1 AND tenant_id = $2 AND environment = $3`, linkID, sc.TenantID, sc.Environment)
	return err
}
