package statemachine

import (
	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// attemptRank is the partial order of 03 §3.7:
// initialized < request_sent < {requires_action, unknown} < processing < authorized <
// {succeeded, failed, cancelled, expired}.
var attemptRank = map[sdk.AttemptState]int{
	sdk.AttemptInitialized: 0, sdk.AttemptRequestSent: 1,
	sdk.AttemptRequiresAction: 2, sdk.AttemptUnknown: 2,
	sdk.AttemptProcessing: 3, sdk.AttemptAuthorized: 4,
	sdk.AttemptSucceeded: 5, sdk.AttemptFailed: 5, sdk.AttemptCancelled: 5, sdk.AttemptExpired: 5,
}

// AttemptTerminal reports whether an attempt state is terminal.
func AttemptTerminal(s sdk.AttemptState) bool { return attemptRank[s] == 5 }

// attemptEdges is the transition table A1–A11.
var attemptEdges = map[sdk.AttemptState]map[sdk.AttemptState]string{
	sdk.AttemptInitialized: {sdk.AttemptRequestSent: "A1", sdk.AttemptFailed: "A2"},
	sdk.AttemptRequestSent: {
		sdk.AttemptRequiresAction: "A3", sdk.AttemptProcessing: "A3", sdk.AttemptAuthorized: "A3",
		sdk.AttemptSucceeded: "A3", sdk.AttemptFailed: "A3", sdk.AttemptUnknown: "A4",
		// A provider may report expired/cancelled synchronously for an already-closed order.
		sdk.AttemptExpired: "A3", sdk.AttemptCancelled: "A3",
	},
	sdk.AttemptUnknown: {
		sdk.AttemptRequiresAction: "A6", sdk.AttemptProcessing: "A6", sdk.AttemptAuthorized: "A6",
		sdk.AttemptSucceeded: "A6", sdk.AttemptFailed: "A6", sdk.AttemptExpired: "A6", sdk.AttemptCancelled: "A6",
	},
	sdk.AttemptRequiresAction: {
		sdk.AttemptProcessing: "A8", sdk.AttemptSucceeded: "A8", sdk.AttemptAuthorized: "A8",
		sdk.AttemptFailed: "A8", sdk.AttemptExpired: "A8", sdk.AttemptCancelled: "A8",
	},
	sdk.AttemptProcessing: {
		sdk.AttemptSucceeded: "A9", sdk.AttemptAuthorized: "A9", sdk.AttemptFailed: "A9",
		sdk.AttemptRequiresAction: "A9", sdk.AttemptExpired: "A9", sdk.AttemptCancelled: "A9",
	},
	sdk.AttemptAuthorized: {sdk.AttemptSucceeded: "A10", sdk.AttemptCancelled: "A10", sdk.AttemptExpired: "A10"},
	// failed → authorized: the customer's first card was declined on the provider's page and the
	// next one was authorized (manual capture).
	sdk.AttemptFailed:    {sdk.AttemptSucceeded: "A11", sdk.AttemptAuthorized: "A11"},
	sdk.AttemptExpired:   {sdk.AttemptSucceeded: "A11"},
	sdk.AttemptCancelled: {sdk.AttemptSucceeded: "A11"},
}

// AttemptObservation is the input to ApplyAttempt.
type AttemptObservation struct {
	State    sdk.AttemptState
	Source   sdk.ObservationSource
	Sequence int64 // provider sequence if available, else 0
}

// AttemptDecision is the result of applying an observation.
type AttemptDecision struct {
	Applied     bool
	From, To    sdk.AttemptState
	Edge        string // A1..A11 when applied
	LateSuccess bool
	Reason      string // why an observation was ignored
}

// ApplyAttempt decides whether an observation moves the attempt (03 §3.7 out-of-order rule).
// lastSeq is the highest provider sequence applied so far.
func ApplyAttempt(current sdk.AttemptState, lastSeq int64, obs AttemptObservation) AttemptDecision {
	d := AttemptDecision{From: current, To: current}
	if obs.State == current {
		d.Reason = "same_state"
		return d
	}
	if obs.Sequence > 0 && lastSeq > 0 && obs.Sequence <= lastSeq {
		d.Reason = "stale_sequence"
		return d
	}
	edge, ok := attemptEdges[current][obs.State]
	if !ok {
		if attemptRank[obs.State] < attemptRank[current] {
			d.Reason = "backward_observation"
		} else {
			d.Reason = "transition_not_allowed"
		}
		return d
	}
	if AttemptTerminal(current) { // A11 late success or authorization
		if !obs.Source.IsVerifiedProviderSource() {
			d.Reason = "late_success_requires_verified_source"
			return d
		}
		d.LateSuccess = obs.State == sdk.AttemptSucceeded
	}
	// processing → requires_action is backward in the partial order; accept it only from a
	// fresh read (sync response or status inquiry) or a higher provider sequence, never from
	// a possibly stale webhook (03 §3.7, A9).
	if current == sdk.AttemptProcessing && obs.State == sdk.AttemptRequiresAction {
		fresh := obs.Source == sdk.SourceSyncResponse || obs.Source == sdk.SourceStatusInquiry ||
			(obs.Sequence > 0 && obs.Sequence > lastSeq)
		if !fresh {
			d.Reason = "backward_observation"
			return d
		}
	}
	d.Applied, d.To, d.Edge = true, obs.State, edge
	return d
}
