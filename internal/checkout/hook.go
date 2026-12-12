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
//     and counts a use of the payment link, or the order of the payment page, the session came from;
//   - keeps payment_id pointing at the session's current payment (a new payment replaces a failed
//     one; a stale update of an older failed payment never takes it back);
//   - tells the subscription charge the session pays about its payment;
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
	if cs.ChargeID != "" && s.Charges != nil {
		if err := s.Charges.OnChargePayment(ctx, tx, cs.ChargeID, p); err != nil {
			return err
		}
	}
	status := string(p.Status)
	if cs.Status != StatusOpen {
		if paymentSuccess(status) && cs.PaymentID != p.ID {
			s.log.Warn("payment succeeded for a checkout session that is no longer open",
				"payment_id", p.ID, "checkout_session_id", cs.ID, "session_status", cs.Status, "session_payment_id", cs.PaymentID)
		}
		switch { // the link or page received the money all the same
		case paymentSuccess(status) && cs.PaymentLinkID != "":
			return s.countLinkUse(ctx, tx, cs, p)
		case paymentSuccess(status) && cs.PaymentPageID != "":
			return s.countPageOrder(ctx, tx, cs, p)
		case terminalFailure(status) && cs.PaymentID == p.ID: // an authorization was voided or ran out
			return releasePageStock(ctx, tx, cs)
		}
		return nil
	}
	if paymentSuccess(status) {
		cs.PaymentID = p.ID
		if err := s.transition(ctx, tx, cs, StatusComplete); err != nil {
			return err
		}
		if err := releaseLinkAmount(ctx, tx, cs); err != nil {
			return err
		}
		if cs.PaymentLinkID != "" {
			return s.countLinkUse(ctx, tx, cs, p)
		}
		if cs.PaymentPageID != "" {
			return s.countPageOrder(ctx, tx, cs, p)
		}
		return nil
	}
	if terminalFailure(status) && (cs.PaymentID == "" || cs.PaymentID == p.ID) {
		if err := releaseLinkAmount(ctx, tx, cs); err != nil {
			return err
		}
		if err := releasePageStock(ctx, tx, cs); err != nil {
			return err
		}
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

// countLinkUse records the successful payment p of session cs on its payment link
// (countLinkPayment); the link completes when it reaches max_uses or is paid in full. The link's
// other open sessions are then expired unless a
// payment of theirs is in flight, so a single-use link cannot be paid again through sessions
// opened earlier (Pay also refuses them; a payment still `created` was never sent and is left
// to the payment expiry job). A payment already in flight may still succeed and count another
// use: that overshoot is bounded by the sessions paying at the same moment.
func (s *Service) countLinkUse(ctx context.Context, tx db.Tx, cs *session, p *payments.Payment) error {
	sc := cs.scope()
	completed, err := s.countLinkPayment(ctx, tx, sc, cs.PaymentLinkID, p)
	if err != nil || !completed {
		return err
	}
	// SKIP LOCKED: a session locked elsewhere is being paid right now (its payment hook holds
	// it); waiting for it could deadlock on the link row this transaction holds.
	rows, err := tx.Query(ctx, `SELECT `+sessionCols+` FROM checkout_sessions cs
		WHERE cs.tenant_id = $1 AND cs.environment = $2 AND cs.payment_link_id = $3 AND cs.status = 'open' AND cs.id <> $4
		AND (cs.payment_id IS NULL OR EXISTS (SELECT 1 FROM payments p WHERE p.id = cs.payment_id AND p.tenant_id = $1
			AND p.status IN ('created','failed','cancelled','expired')))
		ORDER BY cs.created_at LIMIT 1000 FOR UPDATE OF cs SKIP LOCKED`, sc.TenantID, sc.Environment, cs.PaymentLinkID, cs.ID)
	if err != nil {
		return err
	}
	var open []*session
	for rows.Next() {
		o, err := scanSession(rows)
		if err != nil {
			rows.Close()
			return err
		}
		open = append(open, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, o := range open {
		if err := s.transition(ctx, tx, o, StatusExpired); err != nil {
			return err
		}
	}
	return nil
}
