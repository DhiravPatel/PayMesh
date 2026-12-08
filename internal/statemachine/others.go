package statemachine

import (
	"fmt"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---------------- Refunds (03 §3.11) ----------------

// Refund event names.
const (
	EvRefundCreated    = "refund.created"
	EvRefundProcessing = "refund.processing"
	EvRefundSucceeded  = "refund.succeeded"
	EvRefundFailed     = "refund.failed"
	EvRefundReversed   = "refund.reversed"
)

var refundEdges = map[sdk.RefundState]map[sdk.RefundState]string{
	sdk.RefundPending: {
		sdk.RefundProcessing: EvRefundProcessing, sdk.RefundSucceeded: EvRefundSucceeded,
		sdk.RefundFailed: EvRefundFailed, sdk.RefundUnknown: "", sdk.RefundCancelled: "",
	},
	sdk.RefundProcessing: {sdk.RefundSucceeded: EvRefundSucceeded, sdk.RefundFailed: EvRefundFailed},
	sdk.RefundUnknown: {
		sdk.RefundProcessing: EvRefundProcessing, sdk.RefundSucceeded: EvRefundSucceeded, sdk.RefundFailed: EvRefundFailed,
	},
	sdk.RefundSucceeded: {sdk.RefundFailed: EvRefundReversed},
}

// RefundAmountDelta is the bookkeeping effect of a refund transition (08 §8.1.2).
type RefundAmountDelta struct {
	Pending  int64 // change to amount_refund_pending
	Refunded int64 // change to amount_refunded
}

// RefundTransition validates a refund transition and returns the event to emit ("" for
// none) and the amount bookkeeping delta for a refund of amount.
func RefundTransition(from, to sdk.RefundState, amount int64) (string, RefundAmountDelta, error) {
	ev, ok := refundEdges[from][to]
	if !ok {
		return "", RefundAmountDelta{}, fmt.Errorf("%w: refund %s→%s", ErrInvalidTransition, from, to)
	}
	var d RefundAmountDelta
	switch {
	case from == sdk.RefundSucceeded && to == sdk.RefundFailed: // reversal
		d.Refunded = -amount
	case to == sdk.RefundSucceeded:
		d.Pending, d.Refunded = -amount, amount
	case to == sdk.RefundFailed || to == sdk.RefundCancelled:
		d.Pending = -amount
	}
	return ev, d, nil
}

// RefundTerminal reports whether a refund state is terminal (reversal aside).
func RefundTerminal(s sdk.RefundState) bool {
	return s == sdk.RefundSucceeded || s == sdk.RefundFailed || s == sdk.RefundCancelled
}

// RefundStatusOf derives payment.refund_status (08 §8.1.2).
func RefundStatusOf(refunded, captured int64) string {
	switch {
	case refunded <= 0:
		return "none"
	case refunded >= captured:
		return "full"
	default:
		return "partial"
	}
}

// ---------------- Mandates (03 §3.12) ----------------

var mandateEdges = map[sdk.MandateState][]sdk.MandateState{
	// Paused from a waiting state: the customer approved, and paused before PayMesh heard of it.
	sdk.MandateCreated:                {sdk.MandateRequiresCustomerAction, sdk.MandatePendingConfirmation, sdk.MandateActive, sdk.MandatePaused, sdk.MandateFailed},
	sdk.MandateRequiresCustomerAction: {sdk.MandatePendingConfirmation, sdk.MandateActive, sdk.MandatePaused, sdk.MandateFailed, sdk.MandateExpired},
	sdk.MandatePendingConfirmation:    {sdk.MandateActive, sdk.MandatePaused, sdk.MandateFailed},
	sdk.MandateActive:                 {sdk.MandatePaused, sdk.MandateRevoked, sdk.MandateExpired},
	sdk.MandatePaused:                 {sdk.MandateActive, sdk.MandateRevoked, sdk.MandateExpired},
}

// MandateEvent maps a mandate state to its event (07 §7.2.4).
func MandateEvent(s sdk.MandateState) string {
	switch s {
	case sdk.MandateRequiresCustomerAction:
		return "mandate.requires_action"
	case sdk.MandateActive:
		return "mandate.active"
	case sdk.MandatePaused:
		return "mandate.paused"
	case sdk.MandateRevoked:
		return "mandate.revoked"
	case sdk.MandateExpired:
		return "mandate.expired"
	case sdk.MandateFailed:
		return "mandate.failed"
	}
	return ""
}

// MandateTransition validates a mandate transition.
func MandateTransition(from, to sdk.MandateState) error {
	for _, s := range mandateEdges[from] {
		if s == to {
			return nil
		}
	}
	return fmt.Errorf("%w: mandate %s→%s", ErrInvalidTransition, from, to)
}

// ---------------- Disputes (03 §3.13) ----------------

var disputeEdges = map[sdk.DisputeStatus][]sdk.DisputeStatus{
	sdk.DisputeWarningNeedsResponse: {sdk.DisputeWarningClosed, sdk.DisputeNeedsResponse, sdk.DisputeUnderReview, sdk.DisputeWon, sdk.DisputeLost},
	sdk.DisputeNeedsResponse:        {sdk.DisputeUnderReview, sdk.DisputeAccepted, sdk.DisputeWon, sdk.DisputeLost},
	// Back to needing a response: the evidence was not enough, or an inquiry became a chargeback.
	// The caller makes sure that the report is newer than the review.
	sdk.DisputeUnderReview: {sdk.DisputeWon, sdk.DisputeLost, sdk.DisputeAccepted, sdk.DisputeWarningClosed,
		sdk.DisputeNeedsResponse, sdk.DisputeWarningNeedsResponse},
}

// DisputeTransition validates a dispute transition. PayMesh never adjudicates; it only
// normalizes provider-reported moves, so the same status is a no-op.
func DisputeTransition(from, to sdk.DisputeStatus) error {
	for _, s := range disputeEdges[from] {
		if s == to {
			return nil
		}
	}
	return fmt.Errorf("%w: dispute %s→%s", ErrInvalidTransition, from, to)
}

// DisputeClosed reports whether a dispute status is final.
func DisputeClosed(s sdk.DisputeStatus) bool {
	switch s {
	case sdk.DisputeWon, sdk.DisputeLost, sdk.DisputeAccepted, sdk.DisputeWarningClosed:
		return true
	}
	return false
}

// ---------------- Checkout sessions (03 §3.14) ----------------

// Checkout session states.
const (
	SessionOpen      = "open"
	SessionComplete  = "complete"
	SessionExpired   = "expired"
	SessionCancelled = "cancelled"
)

// SessionTransition validates a checkout session transition.
func SessionTransition(from, to string) error {
	if from == SessionOpen && (to == SessionComplete || to == SessionExpired || to == SessionCancelled) {
		return nil
	}
	return fmt.Errorf("%w: checkout_session %s→%s", ErrInvalidTransition, from, to)
}
