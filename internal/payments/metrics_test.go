package payments

import (
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/metrics/metricstest"
)

// stateMetrics are the metrics of payment, attempt and refund states. Every test below states all
// changes to them, so a double count fails it.
var stateMetrics = []string{metrics.PaymentsCreatedTotal, metrics.PaymentTerminalTotal, metrics.AttemptsTotal, metrics.UnknownResolutionSeconds,
	metrics.FailoversTotal, metrics.FailoverBlockedTotal, metrics.AdapterUnmappedCodeTotal, metrics.RefundsTotal, metrics.RefundsCreatedTotal}

const (
	mCreated     = `paymesh_payments_created_total{method="upi",environment="test"}`
	mSucceeded   = `paymesh_payment_terminal_total{method="upi",status="succeeded"}`
	mFailed      = `paymesh_payment_terminal_total{method="upi",status="failed"}`
	mAttemptOK   = `paymesh_attempts_total{provider="sandbox",method="upi",outcome="succeeded"}`
	mAttemptFail = `paymesh_attempts_total{provider="sandbox",method="upi",outcome="failed"}`
	mAttemptUnkn = `paymesh_attempts_total{provider="sandbox",method="upi",outcome="unknown"}`
	mResolved    = `paymesh_unknown_resolution_seconds_count{provider="sandbox",source="status_inquiry"}`
	mBlocked     = `paymesh_failover_blocked_total{provider="sandbox",reason=`
)

type counts = map[string]float64

// A decline, then the provider captures late, sends its webhook twice and answers an inquiry.
func TestMetricsLateSuccessAndReplays(t *testing.T) {
	h := newHarness(t)
	conn := h.addConn(0, nil)
	var o *Object
	metricstest.Want(t, stateMetrics, counts{mCreated: 1, mFailed: 1, mAttemptFail: 1, mBlocked + `"customer_failure"}`: 1}, func() {
		o = h.create(10012, upi("collect", "someone@okbank"))
	})
	metricstest.Want(t, stateMetrics, counts{mSucceeded: 1, mAttemptOK: 1}, func() {
		h.advance(6 * time.Minute)
		h.redeliverWebhooks(conn)
		h.inquireAll(o.ID)
	})
	wantStatus(t, h.get(o.ID), "succeeded")
}

func TestMetricsFailover(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, map[string]any{"error_rate_5xx": 1})
	h.addConn(1, nil)
	names := append([]string{metrics.ProviderRequestDurationSeconds, metrics.ProviderErrorsTotal}, stateMetrics...)
	metricstest.Want(t, names, counts{mCreated: 1, mAttemptFail: 1,
		`paymesh_failovers_total{from_provider="sandbox",to_provider="sandbox",reason="previous_attempt_definitive_failure_before_processing"}`: 1,
		`paymesh_provider_request_duration_seconds_count{provider="sandbox",operation="create_payment"}`:                                        2,
		`paymesh_provider_errors_total{provider="sandbox",operation="create_payment",class="provider_unavailable"}`:                             1,
	}, func() { h.create(10000, upi("intent", "")) })

	// Nothing is reachable: the second failure has no other connection left.
	metricstest.Want(t, stateMetrics, counts{mCreated: 1, mAttemptFail: 2, mFailed: 1, mBlocked + `"no_alternate"}`: 1,
		`paymesh_failovers_total{from_provider="sandbox",to_provider="sandbox",reason="previous_attempt_definitive_failure_before_processing"}`: 1,
	}, func() { wantStatus(t, h.create(10005, upi("intent", "")), "failed") })
}

// An unknown outcome blocks failover, is counted as unknown, and again with its real outcome.
func TestMetricsUnknownOutcome(t *testing.T) {
	h, _ := newFOVHarness(t)
	h.addConn(0, map[string]any{"idempotency": "weak"})
	h.addConn(1, nil)
	h.deliverOff.Store(true)
	var o *Object
	metricstest.Want(t, stateMetrics, counts{mCreated: 1, mAttemptUnkn: 1, mBlocked + `"attempt_unknown"}`: 1}, func() {
		o = h.create(250006, upi("collect", "someone@okbank"))
	})
	metricstest.Want(t, stateMetrics, counts{mAttemptOK: 1, mSucceeded: 1, mResolved: 1}, func() {
		h.advance(10 * time.Second)
		h.inquireAll(o.ID)
		h.inquireAll(o.ID)
	})
}

// A transaction that does not commit counts nothing.
func TestMetricsRollback(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	var fixed func()
	p := h.createParams(10000, upi("intent", ""))
	metricstest.Want(t, stateMetrics, nil, func() {
		fixed = h.failCommitWhen("outbox_events", "TRUE")
		if _, err := h.e.Create(h.ctx, h.s, p); err == nil {
			t.Error("the payment was created")
		}
	})
	fixed()
	metricstest.Want(t, stateMetrics, counts{mCreated: 1}, func() {
		if _, err := h.e.Create(h.ctx, h.s, p); err != nil {
			t.Error(err)
		}
	})
}

// One refund succeeds, one is refused, and one succeeds and is reversed later.
func TestMetricsRefunds(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.succeededCard(60000)
	const refunds = `paymesh_refunds_total{provider="sandbox",outcome=`
	var ids []string
	metricstest.Want(t, stateMetrics, counts{`paymesh_refunds_created_total{environment="test",origin="merchant"}`: 3,
		refunds + `"succeeded"}`: 2, refunds + `"failed"}`: 1}, func() {
		for _, amt := range []int64{10012, 5000, 3001} {
			r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, r.ID)
		}
		h.settleRefunds(o.ID)
	})
	metricstest.Want(t, stateMetrics, counts{refunds + `"failed"}`: 1}, func() {
		h.advance(2 * time.Minute)
		for range 2 {
			if _, err := h.e.SyncRefund(h.ctx, h.s, ids[0]); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// REQ-ERR-002: a failure with a provider code the adapter cannot map.
func TestMetricsUnmappedCode(t *testing.T) {
	h := newHarness(t)
	connID := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(10000, upi("intent", ""))
	a := h.onlyAttempt(o.ID)
	c, err := h.reg.Get(h.ctx, h.s, connID)
	if err != nil {
		t.Fatal(err)
	}
	metricstest.Want(t, stateMetrics, counts{mAttemptFail: 1, mFailed: 1, mBlocked + `"not_eligible_code"}`: 1,
		`paymesh_adapter_unmapped_code_total{provider="sandbox"}`: 1}, func() {
		for range 2 {
			if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment, PaymentRef: &sdk.PaymentRef{AttemptID: a.ID, ProviderReference: a.ProviderReference},
				Payment: &sdk.PaymentObservation{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailUnknown, "E9999", "new code"), ObservedAt: time.Now()}}); err != nil {
				t.Fatal(err)
			}
		}
	})
	for code, want := range map[string]bool{"E1": true, "": false, "unknown": false} {
		if got := unmappedCode(sdk.NewFailure(sdk.FailUnknown, code, "")); got != want {
			t.Errorf("unmapped %q: %v", code, got)
		}
	}
}

// Every decision of failover.Decide has a label, and labels do not carry free text.
func TestFailoverBlockedReasons(t *testing.T) {
	now := time.Now()
	base := failover.Input{Operation: failover.OpCreatePayment, FailoverEnabled: true, OnCodes: failover.DefaultOnCodes(), Now: now, Alternate: "conn_b",
		Result: failover.Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailProviderUnavailable, "", "")}}
	for want, mut := range map[string]func(*failover.Input){
		"":                  func(*failover.Input) {},
		"attempt_unknown":   func(in *failover.Input) { in.OtherAttemptUncertain = true },
		"failover_disabled": func(in *failover.Input) { in.FailoverEnabled = false },
		"not_eligible_code": func(in *failover.Input) { in.OnCodes = nil },
		"reached_customer":  func(in *failover.Input) { in.ReachedCustomer = true },
		"max_attempts":      func(in *failover.Input) { in.Attempts, in.MaxAttempts = 2, 2 },
		"time_remaining":    func(in *failover.Input) { in.ExpiresAt = now },
		"no_alternate":      func(in *failover.Input) { in.Alternate = "" },
		"customer_failure": func(in *failover.Input) {
			in.Result.Failure = sdk.NewFailure(sdk.FailInsufficientFunds, "", "")
			in.FailoverEnabled = false
		},
	} {
		in := base
		mut(&in)
		if got := blockedReason(&Attempt{Status: in.Result.State}, failover.Decide(in)); got != want {
			t.Errorf("reason %q, want %q", got, want)
		}
	}
	base.IsMandateExecution = true
	if got := blockedReason(&Attempt{Status: sdk.AttemptFailed}, failover.Decide(base)); got != "" {
		t.Errorf("a mandate execution never fails over, got %q", got)
	}
}
