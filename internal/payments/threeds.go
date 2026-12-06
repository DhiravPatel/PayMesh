package payments

import (
	"context"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// reattemptAuthenticationRequired is payment_attempts.reattempt_reason of a 3DS re-attempt.
const reattemptAuthenticationRequired = "authentication_required"

// threeDSInput is what decides whether a card attempt soft-declined with authentication_required
// is re-attempted on the same connection with 3-D Secure (05 failure-code table "Retry same
// provider with 3DS"; 06 §6.9.5 "Retry on same provider with 3DS — not a failover"; 10 §10.3
// "Soft declines"; DT-CRT-007489).
type threeDSInput struct {
	Payment  *Payment
	Attempt  *Attempt   // the failed attempt (the payment's current attempt)
	Attempts []*Attempt // all attempts of the payment
	// Mode is applyInput.Mode: set when the result answers a cancel or the expiry job.
	Mode string
	// OtherUncertain: another attempt of the payment is still unknown (06 §6.9.3 step 2).
	OtherUncertain bool
	// ConnUsable: the attempt's connection exists, has its adapter and is not disabled.
	ConnUsable bool
	// CanRequestThreeDS: the connection honours CreatePaymentRequest.RequestThreeDS
	// (sdk.CanRequestThreeDS: Payment.ThreeDS on contract 2.1+).
	CanRequestThreeDS bool
	// Interactive: an interactive checkout session is open (only consulted when the failed
	// attempt had already shown the customer a next action).
	Interactive bool
	Now         time.Time
}

// threeDSReattemptBlocked returns why no 3DS re-attempt may be made, or "" when one may. It is
// pure; reattemptWithThreeDS gathers the inputs and performs it.
//
//   - Only a definitive authentication_required decline of a card attempt (card, or EMI on a
//     card) qualifies; the result must not answer a cancel or expiry, and the merchant must not
//     have asked to cancel meanwhile.
//   - At most one 3DS re-attempt per payment, and never on an attempt that already asked for 3DS.
//   - Off-session payments never get a customer challenge: mandate executions (merchant-
//     initiated, 10 §10.3 "Recurring") and saved-method payments (a stored card charged
//     server-to-server, never through checkout) are not re-attempted. The spec prose is silent
//     on 3DS for off-session payments (Appendix A lists card_saved_* and mandate_execute card
//     rows generically as "3DS on same provider"); providers document that off-session
//     payments do not support 3DS. Deliberate deviation, recorded in IMPLEMENTATION_NOTES.
//   - Nothing else may be uncertain (no parallel attempt), and the payment must have the same
//     time left a failover needs (06 §6.9.3 step 6, MinRemainingTime).
//   - If the failed attempt had already shown the customer a next action, the new challenge can
//     reach the customer only through an open interactive checkout session (as 06 §6.9.3
//     step 5 for failover: a server-to-server merchant would have to re-initiate).
//   - The connection must be usable and able to honour RequestThreeDS; otherwise the decline
//     goes through the normal failover procedure unchanged.
func threeDSReattemptBlocked(in threeDSInput) string {
	p, a := in.Payment, in.Attempt
	switch {
	case a.Status != sdk.AttemptFailed || sdk.FailureCode(a.FailureCode) != sdk.FailAuthenticationRequired:
		return "not_authentication_required"
	case !isCardPayment(p):
		return "not_a_card_payment"
	case in.Mode != "":
		return "modification_in_progress"
	case p.CancellationReason != "":
		return "cancellation_requested"
	case p.MandateRole == "execution":
		return "mandate_execution_off_session"
	case p.TokenID != "":
		return "saved_method_off_session"
	case a.ThreeDSRequested || hasThreeDSReattempt(in.Attempts):
		return "three_ds_already_requested"
	case in.OtherUncertain:
		return "other_attempt_uncertain"
	case !p.ExpiresAt.IsZero() && !in.Now.Before(p.ExpiresAt.Add(-failover.MinRemainingTime(p.MethodType()))):
		return "insufficient_time_before_expiry"
	case a.ReachedCustomer && !in.Interactive:
		return "customer_action_shown_no_interactive_session"
	case !in.ConnUsable:
		return "connection_not_usable"
	case !in.CanRequestThreeDS:
		return "connection_cannot_request_three_ds"
	}
	return ""
}

// isCardPayment: card, or EMI on a card (Appendix A emi_card).
func isCardPayment(p *Payment) bool {
	switch p.MethodType() {
	case sdk.MethodCard:
		return true
	case sdk.MethodEMI:
		return p.Method != nil && p.Method.Flow() == "card"
	}
	return false
}

func hasThreeDSReattempt(atts []*Attempt) bool {
	for _, x := range atts {
		if x.ThreeDSRequested || x.ReattemptReason != "" {
			return true
		}
	}
	return false
}

// failoverAttemptCount is the attempt count the failover budget sees (06 §6.9.3 step 6,
// max_attempts): a 3DS re-attempt on the same connection is not a failover and does not
// consume it.
func failoverAttemptCount(p *Payment, atts []*Attempt) int {
	n := p.AttemptCount
	for _, x := range atts {
		if x.ReattemptReason != "" {
			n--
		}
	}
	return n
}

// reattemptWithThreeDS creates the 3DS re-attempt for the payment's current attempt a when
// threeDSReattemptBlocked allows it, in the caller's transaction: a new attempt on the same
// connection under the same routing decision, with three_ds_requested and reattempt_reason set
// and failover_reason empty, plus its pending operation (the provider is called only after
// commit, REQ-OP-001; crash recovery redispatches it like any pending operation). It is not a
// failover: no payment.attempt_failed, no failover budget, no routing counter or velocity
// increment (the payment was already counted). A payment that was waiting for the customer goes
// back to processing (P7) until the re-attempt answers. Returns false (and changes nothing) when
// the decline must go through the normal failover procedure instead.
func (e *Engine) reattemptWithThreeDS(ctx context.Context, tx db.Tx, c *change, atts []*Attempt, a *Attempt, mode string,
	others bool, out *applyOutcome) (bool, error) {
	p := c.p
	if a.Status != sdk.AttemptFailed || sdk.FailureCode(a.FailureCode) != sdk.FailAuthenticationRequired {
		return false, nil // the common case: nothing to look up
	}
	in := threeDSInput{Payment: p, Attempt: a, Attempts: atts, Mode: mode, OtherUncertain: others, Now: e.now()}
	conn, err := e.Registry.Get(ctx, p.Scope(), a.ConnectionID)
	if err == nil && moneyMovementAllowed(conn) == nil {
		in.ConnUsable = true
		if caps, cerr := e.Registry.Capabilities(ctx, conn); cerr == nil {
			in.CanRequestThreeDS = sdk.CanRequestThreeDS(conn.Adapter.Info, caps)
		}
	}
	if a.ReachedCustomer {
		in.Interactive = e.interactive(ctx, tx, p)
	}
	if why := threeDSReattemptBlocked(in); why != "" {
		e.Log.Info("authentication_required: no 3DS re-attempt", "payment_id", p.ID, "attempt_id", a.ID, "reason", why)
		return false, nil
	}
	na, err := e.insertAttempt(ctx, tx, p, conn, Attempt{RoutingDecisionID: a.RoutingDecisionID, ThreeDSRequested: true,
		ReattemptReason: reattemptAuthenticationRequired})
	if err != nil {
		return false, err
	}
	out.NewAttempt = na.ID
	p.OutcomeUncertain, p.NextAction = false, nil
	if p.Status == sm.PaymentRequiresCustomerAction {
		if err := c.move(sm.PaymentProcessing, sm.PaymentGuard{}); err != nil {
			return false, err
		}
	}
	e.Log.Info("authentication_required: re-attempting on the same connection with 3DS (not a failover)",
		"payment_id", p.ID, "failed_attempt", a.ID, "attempt_id", na.ID, "connection_id", conn.ID)
	return true, nil
}
