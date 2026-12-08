// Package failover implements state-aware failover (06 §6.9). Decide is the normative
// decision procedure of 06 §6.9.3; Classify turns an adapter result into an attempt outcome.
// Both are pure functions so they can be checked against the Appendix A oracle.
package failover

import (
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Operation is the side-effecting operation that just produced a result.
type Operation string

// Operations (Appendix A).
const (
	OpCreatePayment  Operation = "create_payment"
	OpMandateCreate  Operation = "mandate_create"
	OpMandateExecute Operation = "mandate_execute"
	OpCapture        Operation = "capture"
	OpVoid           Operation = "void"
	OpCancelPending  Operation = "cancel_pending"
	OpRefundCreate   Operation = "refund_create"
	OpMandateRevoke  Operation = "mandate_revoke"
)

// NeverFailsOver reports operations that never fail over to another connection (step 1).
func (o Operation) NeverFailsOver() bool {
	switch o {
	case OpCapture, OpVoid, OpRefundCreate, OpMandateExecute, OpMandateRevoke, OpCancelPending:
		return true
	}
	return false
}

// OperationKind maps to the operations journal kind (03 §3.9) and IdempotencyCaps.For.
func (o Operation) OperationKind() string {
	switch o {
	case OpCreatePayment:
		return "payment_create"
	case OpRefundCreate:
		return "refund_create"
	case OpCancelPending:
		return "cancel_pending"
	default:
		return string(o)
	}
}

// Outcome of the decision procedure.
type Outcome string

// Outcomes (06 §6.9.3 table) plus RetrySameConnection (08 REQ-RFD-010).
const (
	NoFailover         Outcome = "NO_FAILOVER"
	Wait               Outcome = "WAIT"
	WaitAndResolve     Outcome = "WAIT_AND_RESOLVE"
	RetrySameOperation Outcome = "RETRY_SAME_OPERATION"
	FailoverTo         Outcome = "FAILOVER_TO"
	// RetrySameConnection: an operation that never fails over failed provably before
	// processing; the worker retries it on the same connection with the same reference and
	// key, up to 3 times over 10 minutes (REQ-RFD-010).
	RetrySameConnection Outcome = "RETRY_SAME_CONNECTION"
	// Succeeded: no failure to decide on.
	Succeeded Outcome = "SUCCEEDED"
)

// Result is the classified outcome of one adapter call (05 §5.3.2).
type Result struct {
	State   sdk.AttemptState
	Failure *sdk.Failure
	Reach   sdk.Reach
	Err     *sdk.AdapterError
}

// Classify converts an adapter observation/error into an attempt state. Transport errors
// that provably did not reach the provider (or that the provider documents as not processed)
// become definitive failures with a normalized provider-side code; anything that may have
// reached the provider becomes unknown (never guessed, principle 1).
func Classify(obs sdk.PaymentObservation, err error) Result {
	if err == nil {
		r := Result{State: obs.State, Failure: obs.Failure, Reach: sdk.ReachYes}
		if r.State == sdk.AttemptFailed && r.Failure == nil {
			r.Failure = sdk.NewFailure(sdk.FailUnknown, obs.ProviderStatusRaw, "provider reported failure without a code")
		}
		if r.Failure != nil && r.Failure.Category == "" {
			r.Failure.Category = r.Failure.Code.Category()
		}
		return r
	}
	ae := sdk.AsAdapterError(err)
	if ae.Definitive() {
		return Result{State: sdk.AttemptFailed, Failure: definitiveFailure(ae), Reach: ae.ReachedProvider, Err: ae}
	}
	return Result{State: sdk.AttemptUnknown, Reach: sdk.ReachMaybe, Err: ae}
}

// AfterUncertainSend corrects the result of a resend whose earlier send may have reached the
// provider. An error proves at most that the resend was not processed; the earlier send may have
// moved money, so the outcome stays unknown until the provider tells. Without this, a timeout
// followed by a refused connection would fail over and charge the customer twice.
func AfterUncertainSend(r Result) Result {
	if r.Err == nil || r.State != sdk.AttemptFailed {
		return r
	}
	return Result{State: sdk.AttemptUnknown, Reach: sdk.ReachMaybe, Err: r.Err}
}

func definitiveFailure(ae *sdk.AdapterError) *sdk.Failure {
	var code sdk.FailureCode
	switch ae.Class {
	case sdk.ErrRateLimited:
		code = sdk.FailProviderRateLimited
	case sdk.ErrAuthentication, sdk.ErrBadRequest, sdk.ErrUnsupported, sdk.ErrNotFound:
		code = sdk.FailProviderConfiguration
	default: // connect, provider unavailable (documented not processed), canceled before write
		code = sdk.FailProviderUnavailable
	}
	return sdk.NewFailure(code, ae.ProviderCode, "provider did not process the request")
}

// Input is everything Decide needs. The caller computes Alternate by re-running eligibility
// and health filters over the original routing decision's remaining candidates, excluding
// connections of failed attempts (06 §6.9.3 step 7).
type Input struct {
	Operation          Operation
	IsMandateExecution bool
	// OtherAttemptUncertain: some OTHER attempt of the payment is unknown/request_sent.
	OtherAttemptUncertain bool
	Result                Result
	Idempotency           sdk.IdempotencyStrength // provider idempotency for this operation
	SameOpRetries         int                     // same-operation resends already made
	// ReachedCustomer: a next_action was shown for this attempt.
	ReachedCustomer bool
	// InteractiveSession: a PayMesh checkout session is open for the payment.
	InteractiveSession  bool
	AfterCustomerAction bool // policy.failover.after_customer_action
	FailoverEnabled     bool // policy.failover.enabled
	OnCodes             map[sdk.FailureCode]bool
	Attempts            int // attempts of the payment so far, including this one
	MaxAttempts         int
	Now                 time.Time
	ExpiresAt           time.Time
	MinRemaining        time.Duration
	Alternate           string // next eligible healthy candidate, "" if none
	PreSendRetries      int    // RetrySameConnection attempts already made (REQ-RFD-010)
	// AllowParallelOnUnknown: policy.failover.allow_parallel_on_unknown, and duplicates are
	// safe for this payment (manual capture, or the tenant's auto_refund_duplicates) (06
	// §6.9.4). Off in Appendix A.
	AllowParallelOnUnknown bool
}

// Decision is the result of Decide, with a machine-readable reason (principle 5).
type Decision struct {
	Outcome    Outcome
	Connection string // for FailoverTo
	Failure    *sdk.Failure
	Reason     string
	Step       int
	Backoff    time.Duration
}

// Same-operation retry backoffs (06 §6.9.3 step 3) and pre-send retry schedule (REQ-RFD-010).
var (
	SameOpBackoff      = []time.Duration{time.Second, 3 * time.Second}
	PreSendRetryDelays = []time.Duration{time.Minute, 3 * time.Minute, 6 * time.Minute}
)

// DefaultOnCodes are the default failover codes of the example policy (06 §6.3).
func DefaultOnCodes() map[sdk.FailureCode]bool {
	return map[sdk.FailureCode]bool{
		sdk.FailProviderUnavailable: true, sdk.FailProviderRateLimited: true, sdk.FailUPIBankUnavailable: true,
		sdk.FailNetbankingBankUnavailable: true, sdk.FailAmountLimitExceeded: true,
		sdk.FailNotFoundAtProvider: true, sdk.FailProviderConfiguration: true,
	}
}

// MinRemainingTime returns the default minimum remaining time per method (06 §6.9.3).
func MinRemainingTime(m sdk.MethodType) time.Duration {
	switch m {
	case sdk.MethodUPI, sdk.MethodWallet:
		return 120 * time.Second
	case sdk.MethodCard, sdk.MethodEMI:
		return 60 * time.Second
	case sdk.MethodNetbanking:
		return 180 * time.Second
	}
	return 120 * time.Second
}

// Decide implements the normative procedure of 06 §6.9.3.
func Decide(in Input) Decision {
	r := in.Result
	noFailover := in.Operation.NeverFailsOver() || in.IsMandateExecution // step 1

	// Step 2: uncertainty blocks everything.
	if in.OtherAttemptUncertain {
		return Decision{Outcome: WaitAndResolve, Reason: "other_attempt_outcome_unknown", Step: 2}
	}
	if r.State == sdk.AttemptCancelled && (in.Operation == OpVoid || in.Operation == OpCancelPending) {
		return Decision{Outcome: Succeeded, Step: 2} // the requested cancellation happened
	}
	switch r.State {
	case sdk.AttemptSucceeded:
		return Decision{Outcome: Succeeded, Step: 2}
	case sdk.AttemptRequiresAction, sdk.AttemptProcessing, sdk.AttemptAuthorized:
		return Decision{Outcome: Wait, Reason: "attempt_in_progress", Step: 2}
	case sdk.AttemptUnknown, sdk.AttemptRequestSent:
		// Step 3: transport error that may have reached the provider.
		if r.Err != nil && in.Idempotency == sdk.IdempotencyStrong && in.SameOpRetries < len(SameOpBackoff) &&
			(r.Err.RetryableSameOp || retryableClass(r.Err.Class)) {
			return Decision{Outcome: RetrySameOperation, Reason: "reach_maybe_strong_idempotency", Step: 3,
				Backoff: SameOpBackoff[in.SameOpRetries]}
		}
		if in.AllowParallelOnUnknown && !noFailover && in.FailoverEnabled {
			if d, ok := parallelOnUnknown(in); ok {
				return d
			}
		}
		return Decision{Outcome: WaitAndResolve, Reason: "attempt_outcome_unknown", Step: 3}
	}

	// From here the attempt is a definitive non-success (failed/expired/cancelled).
	f := r.Failure
	if f == nil {
		f = sdk.NewFailure(sdk.FailUnknown, "", "")
	}
	if noFailover {
		if provablyNotProcessed(r.Err) && in.PreSendRetries < len(PreSendRetryDelays) {
			return Decision{Outcome: RetrySameConnection, Failure: f, Reason: "not_processed_retry_same_connection",
				Step: 1, Backoff: PreSendRetryDelays[in.PreSendRetries]}
		}
		return Decision{Outcome: NoFailover, Failure: f, Reason: "operation_never_fails_over", Step: 1}
	}

	// Step 4: is the failure eligible?
	if !in.FailoverEnabled {
		return Decision{Outcome: NoFailover, Failure: f, Reason: "failover_disabled_by_policy", Step: 4}
	}
	if !in.OnCodes[f.Code] {
		return Decision{Outcome: NoFailover, Failure: f, Reason: "failure_code_not_failover_eligible", Step: 4}
	}

	// Step 5: customer-facing constraints.
	if in.ReachedCustomer {
		if !in.InteractiveSession {
			return Decision{Outcome: NoFailover, Failure: f, Reason: "customer_action_shown_no_interactive_session", Step: 5}
		}
		if !in.AfterCustomerAction {
			return Decision{Outcome: NoFailover, Failure: f, Reason: "policy_disallows_failover_after_customer_action", Step: 5}
		}
	}

	// Step 6: budget and time.
	if in.MaxAttempts > 0 && in.Attempts >= in.MaxAttempts {
		return Decision{Outcome: NoFailover, Failure: f, Reason: "attempt_budget_exhausted", Step: 6}
	}
	if !in.ExpiresAt.IsZero() && !in.Now.Before(in.ExpiresAt.Add(-in.MinRemaining)) {
		return Decision{Outcome: NoFailover, Failure: f, Reason: "insufficient_time_before_expiry", Step: 6}
	}

	// Step 7: alternate.
	if in.Alternate == "" {
		return Decision{Outcome: NoFailover, Failure: f, Reason: "no_alternate_eligible_connection", Step: 7}
	}
	return Decision{Outcome: FailoverTo, Connection: in.Alternate, Failure: f, Reason: failoverReason(r), Step: 7}
}

// parallelOnUnknown starts a parallel attempt while this one resolves (06 §6.9.4). The
// unknown attempt keeps its inquiry schedule; if both succeed, the later success is a
// duplicate capture (REQ-SM-003). Customer-facing constraints, budget, time and the alternate
// (steps 5–7) still apply; only one attempt may be uncertain (step 2 ran before).
func parallelOnUnknown(in Input) (Decision, bool) {
	if in.ReachedCustomer && (!in.InteractiveSession || !in.AfterCustomerAction) {
		return Decision{}, false
	}
	if in.MaxAttempts > 0 && in.Attempts >= in.MaxAttempts {
		return Decision{}, false
	}
	if !in.ExpiresAt.IsZero() && !in.Now.Before(in.ExpiresAt.Add(-in.MinRemaining)) {
		return Decision{}, false
	}
	if in.Alternate == "" {
		return Decision{}, false
	}
	return Decision{Outcome: FailoverTo, Connection: in.Alternate, Reason: "parallel_on_unknown", Step: 3}, true
}

// provablyNotProcessed: reached_provider = no, HTTP 429, or a 5xx the provider documents as
// not processed (REQ-RFD-010). Authentication/validation rejections are not retried.
func provablyNotProcessed(ae *sdk.AdapterError) bool {
	if ae == nil {
		return false
	}
	if ae.ReachedProvider == sdk.ReachNo {
		return true
	}
	return ae.NotProcessed && (ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable)
}

func retryableClass(c sdk.ErrorClass) bool {
	return c == sdk.ErrTimeout || c == sdk.ErrProviderUnavailable || c == sdk.ErrProtocol
}

func failoverReason(r Result) string {
	if r.Reach == sdk.ReachNo || (r.Err != nil && r.Err.Definitive()) {
		return "previous_attempt_definitive_failure_before_processing"
	}
	return "previous_attempt_definitive_failure"
}

// UnknownSchedule is the status inquiry schedule for unknown outcomes (06 §6.9.4): +5 s,
// +15 s, +30 s, +1 m, +2 m, +5 m, +10 m, +30 m, +1 h, then hourly until 24 h, then daily until
// 7 days. NextInquiry returns the delay after the n-th check (n starts at 0) measured from
// the attempt's request time, and false when the 7-day schedule is exhausted
// (manual_review_required).
func NextInquiry(n int) (time.Duration, bool) {
	fixed := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute,
		2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}
	if n < len(fixed) {
		return fixed[n], true
	}
	k := n - len(fixed) // hourly from 2 h to 24 h
	if h := 2 + k; h <= 24 {
		return time.Duration(h) * time.Hour, true
	}
	k -= 23 // daily from day 2 to day 7
	if d := 2 + k; d <= 7 {
		return time.Duration(d) * 24 * time.Hour, true
	}
	return 0, false
}

// NotFoundTrusted reports whether a not-found inquiry answer may be trusted (06 §6.9.4):
// after the visibility delay, and as the second consecutive not-found at least 30 s after the
// first.
func NotFoundTrusted(sentAt, now time.Time, visibility time.Duration, consecutive int, firstNotFoundAt time.Time) bool {
	if now.Before(sentAt.Add(visibility)) {
		return false
	}
	return consecutive >= 2 && !firstNotFoundAt.IsZero() && now.Sub(firstNotFoundAt) >= 30*time.Second
}
