// Package statemachine implements the payment, attempt, refund, mandate, dispute and checkout
// session state machines of spec chapter 03. It is pure: current state + observation → new
// state + events, or rejection. Every transition not in a table is rejected with
// ErrInvalidTransition (state_transition_invalid).
package statemachine

import (
	"errors"
	"fmt"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ErrInvalidTransition is returned for transitions not in the tables.
var ErrInvalidTransition = errors.New("state_transition_invalid")

// PaymentStatus is the payment state (03 §3.6).
type PaymentStatus string

// Payment states.
const (
	PaymentCreated                PaymentStatus = "created"
	PaymentRequiresReview         PaymentStatus = "requires_review"
	PaymentRequiresCustomerAction PaymentStatus = "requires_customer_action"
	PaymentProcessing             PaymentStatus = "processing"
	PaymentAuthorized             PaymentStatus = "authorized"
	PaymentSucceeded              PaymentStatus = "succeeded"
	PaymentFailed                 PaymentStatus = "failed"
	PaymentCancelled              PaymentStatus = "cancelled"
	PaymentExpired                PaymentStatus = "expired"
)

// AllPaymentStatuses lists the nine payment states.
var AllPaymentStatuses = []PaymentStatus{PaymentCreated, PaymentRequiresReview, PaymentRequiresCustomerAction,
	PaymentProcessing, PaymentAuthorized, PaymentSucceeded, PaymentFailed, PaymentCancelled, PaymentExpired}

// Terminal reports whether s is terminal (late success is the only exit, 03 §3.6).
func (s PaymentStatus) Terminal() bool {
	switch s {
	case PaymentSucceeded, PaymentFailed, PaymentCancelled, PaymentExpired:
		return true
	}
	return false
}

// PaymentEdge is one row of the payment transition table (03 §3.6.1).
type PaymentEdge struct {
	ID     string
	From   PaymentStatus
	To     PaymentStatus
	Events []string
}

// Event type names.
const (
	EvPaymentCreated        = "payment.created"
	EvPaymentRequiresReview = "payment.requires_review"
	EvPaymentRequiresAction = "payment.requires_action"
	EvPaymentProcessing     = "payment.processing"
	EvPaymentAuthorized     = "payment.authorized"
	EvPaymentSucceeded      = "payment.succeeded"
	EvPaymentFailed         = "payment.failed"
	EvPaymentAttemptFailed  = "payment.attempt_failed"
	EvPaymentCancelled      = "payment.cancelled"
	EvPaymentExpired        = "payment.expired"
	EvPaymentCaptureFailed  = "payment.capture_failed"
	EvPaymentDuplicate      = "payment.duplicate_detected"
)

var paymentEdges = []PaymentEdge{
	{"P1", PaymentCreated, PaymentRequiresReview, []string{EvPaymentRequiresReview}},
	{"P2", PaymentCreated, PaymentFailed, []string{EvPaymentFailed}},
	{"P3", PaymentCreated, PaymentProcessing, []string{EvPaymentProcessing}},
	{"P4", PaymentCreated, PaymentRequiresCustomerAction, []string{EvPaymentRequiresAction}},
	{"P5", PaymentRequiresReview, PaymentProcessing, []string{EvPaymentProcessing}},
	{"P6", PaymentRequiresReview, PaymentFailed, []string{EvPaymentFailed}},
	{"P7", PaymentRequiresCustomerAction, PaymentProcessing, []string{EvPaymentProcessing}},
	{"P8", PaymentRequiresCustomerAction, PaymentSucceeded, []string{EvPaymentSucceeded}},
	{"P9", PaymentRequiresCustomerAction, PaymentAuthorized, []string{EvPaymentAuthorized}},
	{"P10", PaymentRequiresCustomerAction, PaymentFailed, []string{EvPaymentFailed}},
	// P11 shares (from,to) with P7; it is selected with Guard.Failover.
	{"P12", PaymentRequiresCustomerAction, PaymentExpired, []string{EvPaymentExpired}},
	{"P13", PaymentRequiresCustomerAction, PaymentCancelled, []string{EvPaymentCancelled}},
	{"P14", PaymentProcessing, PaymentSucceeded, []string{EvPaymentSucceeded}},
	{"P15", PaymentProcessing, PaymentAuthorized, []string{EvPaymentAuthorized}},
	{"P16", PaymentProcessing, PaymentRequiresCustomerAction, []string{EvPaymentRequiresAction}},
	{"P17", PaymentProcessing, PaymentFailed, []string{EvPaymentFailed}},
	{"P18", PaymentProcessing, PaymentProcessing, []string{EvPaymentAttemptFailed}},
	{"P19", PaymentProcessing, PaymentExpired, []string{EvPaymentExpired}},
	{"P20", PaymentAuthorized, PaymentSucceeded, []string{EvPaymentSucceeded}},
	{"P21", PaymentAuthorized, PaymentCancelled, []string{EvPaymentCancelled}},
	{"P22", PaymentAuthorized, PaymentExpired, []string{EvPaymentExpired}},
	{"P23", PaymentFailed, PaymentSucceeded, []string{EvPaymentSucceeded}},
	{"P24", PaymentExpired, PaymentSucceeded, []string{EvPaymentSucceeded}},
	{"P25", PaymentCancelled, PaymentSucceeded, []string{EvPaymentSucceeded}},
	// Not in the spec's table: a manual-capture payment whose first card was declined on the
	// provider's page and whose next card was authorized.
	{"P26", PaymentFailed, PaymentAuthorized, []string{EvPaymentAuthorized}},
}

var p11 = PaymentEdge{"P11", PaymentRequiresCustomerAction, PaymentProcessing, []string{EvPaymentAttemptFailed, EvPaymentProcessing}}

// AllowedPaymentEdges returns the transition table (for exhaustive tests).
func AllowedPaymentEdges() []PaymentEdge {
	return append(append([]PaymentEdge(nil), paymentEdges...), p11)
}

// PaymentGuard carries the facts needed to evaluate transition guards.
type PaymentGuard struct {
	CaptureMethod sdk.CaptureMethod
	// VerifiedProvider is true when the trigger is a verified provider observation (webhook,
	// status inquiry, reconciliation or manual resolution) — required for late success.
	VerifiedProvider bool
	// AnyAttemptUnknown is true while any attempt of the payment is unknown/request_sent
	// (REQ-SM-001).
	AnyAttemptUnknown bool
	// Failover selects P11/P18 (attempt failed and a new attempt is created).
	Failover bool
	// ExpiryConfirmed: provider confirmed not paid, or grace passed (P12 guard, 03 §3.10).
	ExpiryConfirmed bool
}

// TransitionPayment validates one transition and returns the matching edge.
func TransitionPayment(from, to PaymentStatus, g PaymentGuard) (PaymentEdge, error) {
	if g.Failover {
		switch {
		case from == PaymentRequiresCustomerAction && to == PaymentProcessing:
			return p11, nil
		case from == PaymentProcessing && to == PaymentProcessing:
			return edgeByID("P18"), nil
		case from == PaymentCreated && to == PaymentProcessing:
			// Failover after a pre-send failure of the first attempt in the same request.
			return PaymentEdge{"P3", from, to, []string{EvPaymentAttemptFailed, EvPaymentProcessing}}, nil
		}
		return PaymentEdge{}, fmt.Errorf("%w: failover %s→%s", ErrInvalidTransition, from, to)
	}
	var edge *PaymentEdge
	for i := range paymentEdges {
		e := &paymentEdges[i]
		if e.From == from && e.To == to && e.ID != "P18" {
			edge = e
			break
		}
	}
	if edge == nil {
		return PaymentEdge{}, fmt.Errorf("%w: %s→%s", ErrInvalidTransition, from, to)
	}
	switch edge.ID {
	case "P8", "P14":
		if g.CaptureMethod == sdk.CaptureManual {
			return PaymentEdge{}, fmt.Errorf("%w: %s→succeeded requires automatic capture", ErrInvalidTransition, from)
		}
	case "P9", "P15":
		if g.CaptureMethod != sdk.CaptureManual {
			return PaymentEdge{}, fmt.Errorf("%w: %s→authorized requires manual capture", ErrInvalidTransition, from)
		}
	case "P26":
		if g.CaptureMethod != sdk.CaptureManual || !g.VerifiedProvider {
			return PaymentEdge{}, fmt.Errorf("%w: late authorization requires manual capture and a verified provider observation", ErrInvalidTransition)
		}
	case "P17", "P19":
		if g.AnyAttemptUnknown {
			return PaymentEdge{}, fmt.Errorf("%w: %s while an attempt is unknown (REQ-SM-001)", ErrInvalidTransition, edge.ID)
		}
	case "P12":
		if !g.ExpiryConfirmed {
			return PaymentEdge{}, fmt.Errorf("%w: expiry not confirmed", ErrInvalidTransition)
		}
	case "P23", "P24", "P25":
		if !g.VerifiedProvider {
			return PaymentEdge{}, fmt.Errorf("%w: late success requires a verified provider observation", ErrInvalidTransition)
		}
	}
	return *edge, nil
}

// PlanPayment finds a legal path from → to of length ≤ 2 (through processing) and returns the
// edges. Within one engine step intermediate states are not externally observable, so the
// caller emits only the events of the last edge (plus attempt_failed on failover).
func PlanPayment(from, to PaymentStatus, g PaymentGuard) ([]PaymentEdge, error) {
	if from == to && !g.Failover {
		return nil, nil
	}
	if e, err := TransitionPayment(from, to, g); err == nil {
		return []PaymentEdge{e}, nil
	} else if from == PaymentProcessing || to == PaymentProcessing {
		return nil, err
	}
	g1 := g
	g1.Failover = false
	first, err := TransitionPayment(from, PaymentProcessing, g1)
	if err != nil {
		return nil, fmt.Errorf("%w: %s→%s", ErrInvalidTransition, from, to)
	}
	second, err := TransitionPayment(PaymentProcessing, to, g1)
	if err != nil {
		return nil, err
	}
	return []PaymentEdge{first, second}, nil
}

// LateSuccess reports whether a transition to succeeded is a late success (P23–P25).
func LateSuccess(from PaymentStatus) bool {
	return from == PaymentFailed || from == PaymentExpired || from == PaymentCancelled
}

// PaymentStatusForAttempt maps an attempt state to the payment state it implies.
// Returns ok=false for attempt states that do not by themselves determine the payment state
// (initialized, failed — failure goes through the failover procedure).
func PaymentStatusForAttempt(a sdk.AttemptState) (PaymentStatus, bool) {
	switch a {
	case sdk.AttemptRequestSent, sdk.AttemptProcessing, sdk.AttemptUnknown:
		return PaymentProcessing, true
	case sdk.AttemptRequiresAction:
		return PaymentRequiresCustomerAction, true
	case sdk.AttemptAuthorized:
		return PaymentAuthorized, true
	case sdk.AttemptSucceeded:
		return PaymentSucceeded, true
	case sdk.AttemptCancelled:
		return PaymentCancelled, true
	case sdk.AttemptExpired:
		return PaymentExpired, true
	}
	return "", false
}

func edgeByID(id string) PaymentEdge {
	for _, e := range paymentEdges {
		if e.ID == id {
			return e
		}
	}
	panic("statemachine: unknown edge " + id)
}
