package payments

import (
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/registry"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Payment metrics (15 §15.1.2). State changes are counted where the state is saved, through
// db.AfterCommit: a rolled back or repeated transaction counts nothing, and a duplicate webhook
// changes no state. Labels are adapter codes and fixed words, never ids or provider text.
var (
	paymentsCreated = metrics.Default.NewCounterVec(metrics.PaymentsCreatedTotal, "Payments created, by method and environment.", "method", "environment")
	paymentTerminal = metrics.Default.NewCounterVec(metrics.PaymentTerminalTotal, "Payments that reached a final status, by method and status.", "method", "status")
	attemptsTotal   = metrics.Default.NewCounterVec(metrics.AttemptsTotal, "Attempts by provider, method and outcome.", "provider", "method", "outcome")
	unknownResolved = metrics.Default.NewHistogramVec(metrics.UnknownResolutionSeconds, "Seconds from an unknown outcome to its resolution, by provider and source.",
		[]float64{5, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 6 * 3600, 24 * 3600, 7 * 24 * 3600}, "provider", "source")
	failovers = metrics.Default.NewCounterVec(metrics.FailoversTotal, "Attempts started on another connection, by providers and reason.",
		"from_provider", "to_provider", "reason")
	failoverBlocked = metrics.Default.NewCounterVec(metrics.FailoverBlockedTotal, "Failovers refused, by provider and reason.", "provider", "reason")
	unmappedCodes   = metrics.Default.NewCounterVec(metrics.AdapterUnmappedCodeTotal, "Failures whose provider code is not in the adapter's mapping table (REQ-ERR-002).", "provider")
	refundsTotal    = metrics.Default.NewCounterVec(metrics.RefundsTotal, "Refunds that reached a final status, by provider and outcome.", "provider", "outcome")
	// Origin is merchant, duplicate_auto or provider_auto.
	refundsCreated = metrics.Default.NewCounterVec(metrics.RefundsCreatedTotal, "Refunds created, by environment and origin.", "environment", "origin")
)

// initMetrics starts the series of a rare event that an alert watches at 0: Prometheus sees no
// increase in a series that starts at 1.
func initMetrics(reg *registry.Registry) {
	if reg == nil {
		return
	}
	for _, a := range reg.Adapters() {
		unmappedCodes.With(a.Info.Code)
	}
}

// methodLabel is "none" while the customer has not chosen a method.
func methodLabel(m sdk.MethodType) string {
	switch {
	case m == "":
		return "none"
	case m.Valid():
		return string(m)
	}
	return "other"
}

func countPaymentCreated(tx db.Tx, p *Payment) {
	method, env := methodLabel(p.MethodType()), p.Environment
	db.AfterCommit(tx, func() { paymentsCreated.With(method, env).Inc() })
}

// countPaymentChange counts a payment that moved from prev to a final status. A late success (from
// failed, expired or cancelled) counts again, as succeeded.
func countPaymentChange(tx db.Tx, p *Payment, prev sm.PaymentStatus) {
	if p.Status == prev || !p.Status.Terminal() {
		return
	}
	method, status := methodLabel(p.MethodType()), string(p.Status)
	db.AfterCommit(tx, func() { paymentTerminal.With(method, status).Inc() })
}

// countAttemptChange counts an attempt that moved from prev (since unknownSince, when prev is
// unknown) to its present status.
func countAttemptChange(tx db.Tx, a *Attempt, prev sdk.AttemptState, unknownSince, now time.Time, source sdk.ObservationSource, f *sdk.Failure) {
	if a.Status == prev {
		return
	}
	provider, method, status := a.AdapterCode, methodLabel(a.MethodType), a.Status
	ended := status == sdk.AttemptUnknown || sm.AttemptTerminal(status)
	unmapped := ended && status != sdk.AttemptSucceeded && unmappedCode(f)
	db.AfterCommit(tx, func() {
		if ended {
			attemptsTotal.With(provider, method, string(status)).Inc()
		}
		if prev == sdk.AttemptUnknown {
			unknownResolved.With(provider, sourceLabel(source)).Observe(max(now.Sub(unknownSince).Seconds(), 0))
		}
		if unmapped {
			unmappedCodes.With(provider).Inc()
		}
	})
}

// sourceLabel bounds the source: out-of-process adapters set it on their webhook observations.
func sourceLabel(s sdk.ObservationSource) string {
	switch s {
	case sdk.SourceSyncResponse, sdk.SourceStatusInquiry, sdk.SourceWebhook, sdk.SourceReconciliation, sdk.SourceManual:
		return string(s)
	}
	return "other"
}

// unknownSince is when the attempt became unknown: the last observation that changed its state.
func (a *Attempt) unknownSince() time.Time {
	switch {
	case a.LastObservationAt != nil:
		return *a.LastObservationAt
	case a.RequestSentAt != nil:
		return *a.RequestSentAt
	}
	return a.CreatedAt
}

// unmappedCode reports a provider code that the adapter could not map (sdk.ErrorMap.Map). A
// provider that itself answers "unknown" gave no code to map.
func unmappedCode(f *sdk.Failure) bool {
	return f != nil && f.Code == sdk.FailUnknown && f.ProviderCode != "" && !strings.EqualFold(f.ProviderCode, "unknown")
}

func countFailover(tx db.Tx, from *Attempt, to *registry.Conn, d failover.Decision) {
	a, b, reason := from.AdapterCode, to.AdapterCode, d.Reason // one of failover's fixed reasons
	db.AfterCommit(tx, func() { failovers.With(a, b, reason).Inc() })
}

// blockedByUnknown is the failover_blocked reason of an attempt whose outcome is not known.
const blockedByUnknown = "attempt_unknown"

func countFailoverBlocked(tx db.Tx, a *Attempt, reason string) {
	if reason == "" {
		return
	}
	provider := a.AdapterCode
	db.AfterCommit(tx, func() { failoverBlocked.With(provider, reason).Inc() })
}

// blockedReason is the failover_blocked reason of a decision about a failed attempt, or "" when
// there was nothing to refuse. Declines, abandoned payments and the like are customer_failure:
// another provider would not help, so they are normal and the alert leaves them out.
func blockedReason(a *Attempt, d failover.Decision) string {
	switch d.Outcome {
	case failover.WaitAndResolve:
		return blockedByUnknown
	case failover.NoFailover:
	default:
		return ""
	}
	if d.Step == 1 {
		return "" // a mandate execution never fails over (REQ-MDT-001)
	}
	if a.Status != sdk.AttemptFailed { // expired or cancelled
		return "customer_failure"
	}
	if d.Failure != nil {
		switch d.Failure.Code.Category() {
		case sdk.CatDeclined, sdk.CatCustomerAbandoned, sdk.CatAuthenticationFailed, sdk.CatRiskRejected, sdk.CatExpired:
			return "customer_failure"
		}
	}
	switch d.Reason {
	case "failover_disabled_by_policy":
		return "failover_disabled"
	case "failure_code_not_failover_eligible":
		return "not_eligible_code"
	case "customer_action_shown_no_interactive_session", "policy_disallows_failover_after_customer_action":
		return "reached_customer"
	case "attempt_budget_exhausted":
		return "max_attempts"
	case "insufficient_time_before_expiry":
		return "time_remaining"
	case "no_alternate_eligible_connection":
		return "no_alternate"
	}
	return "other"
}

func countRefundCreated(tx db.Tx, r *Refund) {
	env, origin := r.Environment, r.Origin
	db.AfterCommit(tx, func() { refundsCreated.With(env, origin).Inc() })
}

// countRefundChange counts a refund that reached a final status. A refund the provider reverses
// after it succeeded counts again, as failed.
func countRefundChange(tx db.Tx, r *Refund, provider string, f *sdk.Failure) {
	if !sm.RefundTerminal(r.Status) {
		return
	}
	outcome := string(r.Status)
	unmapped := r.Status == sdk.RefundFailed && unmappedCode(f)
	db.AfterCommit(tx, func() {
		refundsTotal.With(provider, outcome).Inc()
		if unmapped {
			unmappedCodes.With(provider).Inc()
		}
	})
}
