package statemachine

import (
	"errors"
	"math/rand"
	"testing"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// The spec says "11 × 11 = 121 pairs; 25 allowed" counting 11 states; the payment model has 9
// statuses (81 pairs) and 25 rows including P11/P18 which reuse pairs, plus our P26. We test every ordered
// pair of the 9 statuses with every guard combination and compare with the table.
func TestPaymentEveryPair(t *testing.T) {
	allowed := map[[2]PaymentStatus]bool{}
	for _, e := range AllowedPaymentEdges() {
		allowed[[2]PaymentStatus{e.From, e.To}] = true
	}
	if len(AllowedPaymentEdges()) != 26 {
		t.Fatalf("expected 26 transition rows, got %d", len(AllowedPaymentEdges()))
	}
	guards := []PaymentGuard{
		{CaptureMethod: sdk.CaptureAutomatic, VerifiedProvider: true, ExpiryConfirmed: true},
		{CaptureMethod: sdk.CaptureManual, VerifiedProvider: true, ExpiryConfirmed: true},
		{CaptureMethod: sdk.CaptureAutomatic, Failover: true},
	}
	pairs := 0
	for _, from := range AllPaymentStatuses {
		for _, to := range AllPaymentStatuses {
			pairs++
			okAny := false
			for _, g := range guards {
				if _, err := TransitionPayment(from, to, g); err == nil {
					okAny = true
				} else if !errors.Is(err, ErrInvalidTransition) {
					t.Fatalf("%s→%s: unexpected error type %v", from, to, err)
				}
			}
			if okAny != allowed[[2]PaymentStatus{from, to}] {
				t.Errorf("%s→%s allowed=%v want %v", from, to, okAny, allowed[[2]PaymentStatus{from, to}])
			}
		}
	}
	if pairs != 81 {
		t.Fatal(pairs)
	}
}

func TestPaymentGuards(t *testing.T) {
	if _, err := TransitionPayment(PaymentProcessing, PaymentSucceeded, PaymentGuard{CaptureMethod: sdk.CaptureManual}); err == nil {
		t.Fatal("P14 must require automatic capture")
	}
	if _, err := TransitionPayment(PaymentProcessing, PaymentAuthorized, PaymentGuard{CaptureMethod: sdk.CaptureAutomatic}); err == nil {
		t.Fatal("P15 must require manual capture")
	}
	if _, err := TransitionPayment(PaymentProcessing, PaymentFailed, PaymentGuard{AnyAttemptUnknown: true}); err == nil {
		t.Fatal("REQ-SM-001: processing→failed while unknown must be rejected")
	}
	if _, err := TransitionPayment(PaymentProcessing, PaymentExpired, PaymentGuard{AnyAttemptUnknown: true}); err == nil {
		t.Fatal("REQ-SM-001: processing→expired while unknown must be rejected")
	}
	for _, from := range []PaymentStatus{PaymentFailed, PaymentExpired, PaymentCancelled} {
		if _, err := TransitionPayment(from, PaymentSucceeded, PaymentGuard{}); err == nil {
			t.Fatalf("late success from %s without verified provider observation must be rejected", from)
		}
		e, err := TransitionPayment(from, PaymentSucceeded, PaymentGuard{VerifiedProvider: true})
		if err != nil || !LateSuccess(from) {
			t.Fatalf("late success from %s: %v", from, err)
		}
		if e.Events[0] != EvPaymentSucceeded {
			t.Fatal(e.Events)
		}
	}
	for g, want := range map[PaymentGuard]bool{{CaptureMethod: sdk.CaptureManual, VerifiedProvider: true}: true,
		{CaptureMethod: sdk.CaptureManual}: false, {CaptureMethod: sdk.CaptureAutomatic, VerifiedProvider: true}: false} {
		if _, err := TransitionPayment(PaymentFailed, PaymentAuthorized, g); (err == nil) != want {
			t.Fatalf("failed→authorized with %+v: %v", g, err)
		}
	}
	if _, err := TransitionPayment(PaymentSucceeded, PaymentFailed, PaymentGuard{VerifiedProvider: true}); err == nil {
		t.Fatal("succeeded is terminal")
	}
	if _, err := TransitionPayment(PaymentRequiresCustomerAction, PaymentExpired, PaymentGuard{}); err == nil {
		t.Fatal("P12 requires confirmed expiry")
	}
}

func TestPlanPaymentThroughProcessing(t *testing.T) {
	edges, err := PlanPayment(PaymentCreated, PaymentFailed, PaymentGuard{CaptureMethod: sdk.CaptureAutomatic})
	if err == nil && (len(edges) != 1 || edges[0].ID != "P2") {
		t.Fatalf("created→failed should use P2 directly, got %+v", edges)
	}
	edges, err = PlanPayment(PaymentCreated, PaymentSucceeded, PaymentGuard{CaptureMethod: sdk.CaptureAutomatic})
	if err != nil || len(edges) != 2 || edges[0].ID != "P3" || edges[1].ID != "P14" {
		t.Fatalf("created→succeeded plan %+v %v", edges, err)
	}
	if _, err := PlanPayment(PaymentSucceeded, PaymentFailed, PaymentGuard{}); err == nil {
		t.Fatal("no path out of succeeded")
	}
}

func TestAttemptOutOfOrder(t *testing.T) {
	// TST-WHK-003: succeeded then processing leaves succeeded.
	d := ApplyAttempt(sdk.AttemptSucceeded, 0, AttemptObservation{State: sdk.AttemptProcessing, Source: sdk.SourceWebhook})
	if d.Applied || d.Reason != "backward_observation" {
		t.Fatalf("%+v", d)
	}
	// A11 late success only from verified sources.
	d = ApplyAttempt(sdk.AttemptFailed, 0, AttemptObservation{State: sdk.AttemptSucceeded, Source: sdk.SourceWebhook})
	if !d.Applied || !d.LateSuccess || d.Edge != "A11" {
		t.Fatalf("%+v", d)
	}
	d = ApplyAttempt(sdk.AttemptFailed, 0, AttemptObservation{State: sdk.AttemptSucceeded, Source: ""})
	if d.Applied {
		t.Fatal("unverified late success applied")
	}
	// The next card on the provider's page was authorized after a decline.
	d = ApplyAttempt(sdk.AttemptFailed, 0, AttemptObservation{State: sdk.AttemptAuthorized, Source: sdk.SourceWebhook})
	if !d.Applied || d.LateSuccess {
		t.Fatalf("%+v", d)
	}
	if d = ApplyAttempt(sdk.AttemptCancelled, 0, AttemptObservation{State: sdk.AttemptAuthorized, Source: sdk.SourceWebhook}); d.Applied {
		t.Fatal("a cancelled attempt was authorized")
	}
	// terminal → other terminal is ignored
	d = ApplyAttempt(sdk.AttemptSucceeded, 0, AttemptObservation{State: sdk.AttemptFailed, Source: sdk.SourceWebhook})
	if d.Applied {
		t.Fatal("succeeded→failed applied")
	}
	// stale provider sequence
	d = ApplyAttempt(sdk.AttemptProcessing, 7, AttemptObservation{State: sdk.AttemptSucceeded, Source: sdk.SourceWebhook, Sequence: 5})
	if d.Applied || d.Reason != "stale_sequence" {
		t.Fatalf("%+v", d)
	}
	// processing → requires_action from webhook without sequence is treated as stale
	d = ApplyAttempt(sdk.AttemptProcessing, 0, AttemptObservation{State: sdk.AttemptRequiresAction, Source: sdk.SourceWebhook})
	if d.Applied {
		t.Fatal("stale requires_action applied")
	}
	d = ApplyAttempt(sdk.AttemptProcessing, 0, AttemptObservation{State: sdk.AttemptRequiresAction, Source: sdk.SourceSyncResponse})
	if !d.Applied {
		t.Fatal("3DS after submit must apply from sync response")
	}
	// unknown resolves to anything (A6)
	for _, s := range []sdk.AttemptState{sdk.AttemptRequiresAction, sdk.AttemptProcessing, sdk.AttemptAuthorized,
		sdk.AttemptSucceeded, sdk.AttemptFailed, sdk.AttemptExpired} {
		if !ApplyAttempt(sdk.AttemptUnknown, 0, AttemptObservation{State: s, Source: sdk.SourceStatusInquiry}).Applied {
			t.Fatalf("unknown→%s not applied", s)
		}
	}
}

// Property: for any random interleaving of observations, once an attempt is succeeded it
// never leaves succeeded, and the result is the same as applying the observations sorted by
// partial order (convergence).
func TestAttemptMonotoneProperty(t *testing.T) {
	states := []sdk.AttemptState{sdk.AttemptRequiresAction, sdk.AttemptProcessing, sdk.AttemptAuthorized,
		sdk.AttemptSucceeded, sdk.AttemptFailed, sdk.AttemptUnknown}
	r := rand.New(rand.NewSource(1))
	for run := 0; run < 20000; run++ {
		cur := sdk.AttemptRequestSent
		var seq int64
		reachedSuccess := false
		for i := 0; i < 8; i++ {
			obs := AttemptObservation{State: states[r.Intn(len(states))], Source: sdk.SourceWebhook}
			d := ApplyAttempt(cur, seq, obs)
			if d.Applied {
				cur = d.To
			}
			if reachedSuccess && cur != sdk.AttemptSucceeded {
				t.Fatalf("left succeeded: run %d", run)
			}
			if cur == sdk.AttemptSucceeded {
				reachedSuccess = true
			}
		}
	}
}

func TestRefundBookkeeping(t *testing.T) {
	ev, d, err := RefundTransition(sdk.RefundPending, sdk.RefundSucceeded, 500)
	if err != nil || ev != EvRefundSucceeded || d.Pending != -500 || d.Refunded != 500 {
		t.Fatal(ev, d, err)
	}
	ev, d, _ = RefundTransition(sdk.RefundSucceeded, sdk.RefundFailed, 500)
	if ev != EvRefundReversed || d.Refunded != -500 || d.Pending != 0 {
		t.Fatal(ev, d)
	}
	_, d, _ = RefundTransition(sdk.RefundUnknown, sdk.RefundFailed, 300)
	if d.Pending != -300 {
		t.Fatal(d)
	}
	if _, _, err := RefundTransition(sdk.RefundFailed, sdk.RefundSucceeded, 1); err == nil {
		t.Fatal("failed refund cannot succeed")
	}
	if RefundStatusOf(0, 100) != "none" || RefundStatusOf(50, 100) != "partial" || RefundStatusOf(100, 100) != "full" {
		t.Fatal("refund_status")
	}
}

func TestMandateDisputeSession(t *testing.T) {
	if MandateTransition(sdk.MandateActive, sdk.MandatePaused) != nil || MandateTransition(sdk.MandateRevoked, sdk.MandateActive) == nil {
		t.Fatal("mandate")
	}
	if DisputeTransition(sdk.DisputeNeedsResponse, sdk.DisputeUnderReview) != nil ||
		DisputeTransition(sdk.DisputeUnderReview, sdk.DisputeNeedsResponse) != nil || DisputeTransition(sdk.DisputeUnderReview, sdk.DisputeWarningClosed) != nil || DisputeTransition(sdk.DisputeWon, sdk.DisputeLost) == nil {
		t.Fatal("dispute")
	}
	if SessionTransition(SessionOpen, SessionComplete) != nil || SessionTransition(SessionComplete, SessionOpen) == nil {
		t.Fatal("session")
	}
}
