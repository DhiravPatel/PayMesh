package subscriptions

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// A customer whose debit failed can pay the charge on the hosted checkout, with any method. The
// charge is never debited and paid by the customer at the same time: both start under the
// subscription's row lock, and each looks for the other first (startDebit, ClaimCharge).

const (
	payTokenLen = 32
	// customerWait is how long a retry waits for a payment the customer has started.
	customerWait = 10 * time.Minute
)

// payable reports whether the customer may pay the charge. After a debit with an unknown result
// they might pay twice.
func payable(x *sub, c *Charge) bool {
	return !x.ended() && c.payToken != "" && (c.Status == ChargeRetrying || c.Status == ChargeUnpaid) && c.FailureCode != codeUncertain
}

// show fills in pay_url.
func (s *Service) show(x *sub, c *Charge) *Charge {
	c.PayURL = ""
	if payable(x, c) {
		c.PayURL = s.Engine.BaseURL + "/pay/" + c.payToken
	}
	return c
}

// customerPayment finds the customer's own payment of a charge that is under way, or ended
// without a known result ("" if there is none).
func customerPayment(ctx context.Context, tx db.Tx, sc db.Scope, chargeID string) (id string, uncertain bool, err error) {
	err = tx.QueryRow(ctx, `SELECT p.id, p.status IN ('failed','cancelled','expired') FROM checkout_sessions cs
		JOIN payments p ON p.id = cs.payment_id AND p.tenant_id = cs.tenant_id
		WHERE cs.subscription_charge_id = $1 AND cs.tenant_id = $2 AND cs.environment = $3
		AND p.status <> 'succeeded'
		AND (p.status NOT IN ('failed','cancelled','expired') OR p.outcome_uncertain OR p.expired_unconfirmed)
		ORDER BY 2, p.created_at DESC LIMIT 1`, chargeID, sc.TenantID, sc.Environment).Scan(&id, &uncertain)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, uncertain, err
}

// closeCustomerPages closes provider pages of declined customer payments before the charges are
// debited again: many providers let the customer try again on the same page.
func (s *Service) closeCustomerPages(ctx context.Context, sc db.Scope, subID, chargeID string, due time.Time) error {
	var list []string
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT cs.payment_id FROM subscription_charges c
			JOIN checkout_sessions cs ON cs.subscription_charge_id = c.id AND cs.tenant_id = c.tenant_id
			JOIN payments p ON p.id = cs.payment_id AND p.tenant_id = cs.tenant_id
			WHERE c.subscription_id = $1 AND c.tenant_id = $2 AND c.environment = $3 AND p.status IN ('failed','cancelled','expired')
			AND c.status IN ('retrying','unpaid') AND (c.id = $4 OR ($4 = '' AND c.next_attempt_at <= $5))`,
			subID, sc.TenantID, sc.Environment, chargeID, due)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return err
	}
	for _, id := range list {
		if err := s.Engine.CloseDeclined(ctx, sc, id); err != nil {
			s.Log.Warn("declined payment not closed at the provider", "payment_id", id, "error", err)
		}
	}
	return nil
}

// ChargeByToken implements checkout.Charges.
func (s *Service) ChargeByToken(ctx context.Context, token string) (*checkout.Charge, error) {
	var out *checkout.Charge
	err := s.DB.System(ctx, func(tx db.Tx) error {
		var sc db.Scope
		var id, subID string
		if err := tx.QueryRow(ctx, `SELECT id, tenant_id, environment, subscription_id FROM subscription_charges WHERE pay_token = $1`, token).
			Scan(&id, &sc.TenantID, &sc.Environment, &subID); err != nil {
			return db.NotFound(err)
		}
		x, err := readSub(ctx, tx, sc, subID)
		if err != nil {
			return err
		}
		c, err := readCharge(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		out = &checkout.Charge{ID: id, Scope: sc, CustomerID: x.CustomerID, Amount: c.Amount, Currency: c.Currency, Description: shorten(x.PlanName),
			Metadata: map[string]string{"subscription_id": x.ID, "subscription_charge_id": c.ID}, Transfers: x.TransferPlan}
		pending, uncertain, err := customerPayment(ctx, tx, sc, id)
		switch {
		case err != nil:
			return err
		case c.Status == ChargePaid:
			out.State = checkout.ChargePaid
		case uncertain || c.Status == ChargeProcessing || (c.FailureCode == codeUncertain && c.Status != ChargeVoid):
			out.State = checkout.ChargeBusy
		case !payable(x, c) && (pending == "" || c.Status == ChargeVoid || x.ended()):
			out.State = checkout.ChargeClosed
		default:
			out.State, out.PaymentID = checkout.ChargeOpen, pending
		}
		return nil
	})
	return out, err
}

// ChargeOpen implements checkout.Charges.
func (s *Service) ChargeOpen(ctx context.Context, tx db.Tx, sc db.Scope, id string) (bool, error) {
	return s.chargeOpen(ctx, tx, sc, id, readSub)
}

// ClaimCharge implements checkout.Charges.
func (s *Service) ClaimCharge(ctx context.Context, tx db.Tx, sc db.Scope, id string) (bool, error) {
	return s.chargeOpen(ctx, tx, sc, id, lockSub)
}

func (s *Service) chargeOpen(ctx context.Context, tx db.Tx, sc db.Scope, id string,
	load func(context.Context, db.Tx, db.Scope, string) (*sub, error)) (bool, error) {
	c, err := readCharge(ctx, tx, sc, id)
	if err != nil {
		return false, err
	}
	x, err := load(ctx, tx, sc, c.SubscriptionID)
	if err != nil {
		return false, err
	}
	if c, err = readCharge(ctx, tx, sc, id); err != nil { // as it is under the lock
		return false, err
	}
	return payable(x, c), nil
}

// OnChargePayment implements checkout.Charges. It is safe to call again with the same state.
func (s *Service) OnChargePayment(ctx context.Context, tx db.Tx, id string, p *payments.Payment) error {
	uncertain := p.Status.Terminal() && (p.ExpiredWithoutConfirmation || p.OutcomeUncertain)
	if p.Status != sm.PaymentSucceeded && !uncertain {
		return nil
	}
	sc := p.Scope()
	c, err := readCharge(ctx, tx, sc, id)
	if err != nil {
		return err
	}
	x, err := lockSub(ctx, tx, sc, c.SubscriptionID)
	if err != nil {
		return err
	}
	if c, err = readCharge(ctx, tx, sc, id); err != nil {
		return err
	}
	if p.Status == sm.PaymentSucceeded {
		return s.paid(ctx, tx, x, c, p.ID)
	}
	if c.Status != ChargeRetrying && c.Status != ChargeUnpaid || c.FailureCode == codeUncertain {
		return nil
	}
	c.PaymentID = p.ID
	return s.fail(ctx, tx, x, c, codeUncertain, "the provider did not report the result of the customer's payment", true)
}

// errCustomerPaying refuses to touch a charge the customer is paying.
func errCustomerPaying(chargeID, paymentID string, uncertain bool) error {
	if uncertain {
		return apierr.Transition("the result of payment %s is not known, so a new debit could charge the customer twice; "+
			"check it at the provider, and void this charge if you settle it another way", paymentID)
	}
	return apierr.Transition("the customer is paying charge %s with payment %s; wait until it ends", chargeID, paymentID)
}
