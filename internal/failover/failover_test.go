package failover

import (
	"math/rand/v2"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

func in(res Result) Input {
	now := time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)
	return Input{Operation: OpCreatePayment, Result: res, Idempotency: sdk.IdempotencyWeak, FailoverEnabled: true,
		OnCodes: DefaultOnCodes(), Attempts: 1, MaxAttempts: 3, Now: now, ExpiresAt: now.Add(15 * time.Minute),
		MinRemaining: 120 * time.Second, Alternate: "conn_razorpay"}
}

// 06 §6.9.5 examples.
func TestSpecExamples(t *testing.T) {
	cases := []struct {
		name string
		res  Result
		mod  func(*Input)
		want Outcome
	}{
		{"503 documented not processed → failover", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachYes, NotProcessed: true}), nil, FailoverTo},
		{"connect refused → failover", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo}), nil, FailoverTo},
		{"timeout after write → wait and resolve", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe}), nil, WaitAndResolve},
		{"timeout + strong idempotency → retry same op", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe}), func(i *Input) { i.Idempotency = sdk.IdempotencyStrong }, RetrySameOperation},
		{"timeout + strong, retries exhausted → resolve", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe}), func(i *Input) { i.Idempotency = sdk.IdempotencyStrong; i.SameOpRetries = 2 }, WaitAndResolve},
		{"UPI customer declined → fail", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailUPICustomerDeclined, "", "")}, func(i *Input) { i.ReachedCustomer = true }, NoFailover},
		{"UPI bank unavailable, checkout open, policy on → failover", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailUPIBankUnavailable, "", "")}, func(i *Input) { i.ReachedCustomer, i.InteractiveSession, i.AfterCustomerAction = true, true, true }, FailoverTo},
		{"UPI bank unavailable, S2S → fail", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailUPIBankUnavailable, "", "")}, func(i *Input) { i.ReachedCustomer = true }, NoFailover},
		{"insufficient funds → fail", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailInsufficientFunds, "", "")}, nil, NoFailover},
		{"refund timeout → wait and resolve", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe}), func(i *Input) { i.Operation = OpRefundCreate }, WaitAndResolve},
		{"refund connect refused → retry same connection", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo}), func(i *Input) { i.Operation = OpRefundCreate }, RetrySameConnection},
		{"refund connect refused, retries exhausted → fail", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo}), func(i *Input) { i.Operation = OpRefundCreate; i.PreSendRetries = 3 }, NoFailover},
		{"other attempt unknown blocks failover", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailProviderUnavailable, "", "")}, func(i *Input) { i.OtherAttemptUncertain = true }, WaitAndResolve},
		{"mandate execution never fails over (TST-FOV-010)", Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachYes, NotProcessed: true}), func(i *Input) { i.Operation = OpMandateExecute; i.PreSendRetries = 3 }, NoFailover},
		{"max_attempts reached (TST-FOV-008)", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailProviderUnavailable, "", "")}, func(i *Input) { i.Attempts, i.MaxAttempts = 2, 2 }, NoFailover},
		{"not enough time before expiry (TST-FOV-013)", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailProviderUnavailable, "", "")}, func(i *Input) { i.ExpiresAt = i.Now.Add(30 * time.Second) }, NoFailover},
		{"no alternate", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailProviderUnavailable, "", "")}, func(i *Input) { i.Alternate = "" }, NoFailover},
		{"unmapped code never fails over (REQ-ERR-002)", Result{State: sdk.AttemptFailed, Failure: sdk.NewFailure(sdk.FailUnknown, "XYZ", "")}, nil, NoFailover},
		{"authorized → wait", Result{State: sdk.AttemptAuthorized}, nil, Wait},
	}
	for _, c := range cases {
		i := in(c.res)
		if c.mod != nil {
			c.mod(&i)
		}
		if got := Decide(i); got.Outcome != c.want {
			t.Errorf("%s: got %s (%s, step %d), want %s", c.name, got.Outcome, got.Reason, got.Step, c.want)
		}
	}
}

func TestNextInquirySchedule(t *testing.T) {
	want := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute,
		5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}
	for i, w := range want {
		if d, ok := NextInquiry(i); !ok || d != w {
			t.Fatalf("NextInquiry(%d)=%v want %v", i, d, w)
		}
	}
	last := time.Duration(0)
	n := 0
	for {
		d, ok := NextInquiry(n)
		if !ok {
			break
		}
		if d <= last {
			t.Fatalf("schedule not increasing at %d", n)
		}
		last = d
		n++
	}
	if last != 7*24*time.Hour {
		t.Fatalf("schedule must end at 7 days, ends at %v", last)
	}
}

func TestNotFoundTrusted(t *testing.T) {
	sent := time.Unix(1000, 0)
	vis := 120 * time.Second
	if NotFoundTrusted(sent, sent.Add(60*time.Second), vis, 2, sent.Add(10*time.Second)) {
		t.Fatal("inside visibility window")
	}
	if NotFoundTrusted(sent, sent.Add(200*time.Second), vis, 1, sent.Add(150*time.Second)) {
		t.Fatal("single not-found is not trusted")
	}
	if NotFoundTrusted(sent, sent.Add(200*time.Second), vis, 2, sent.Add(180*time.Second)) {
		t.Fatal("checks must be ≥ 30 s apart")
	}
	if !NotFoundTrusted(sent, sent.Add(200*time.Second), vis, 2, sent.Add(160*time.Second)) {
		t.Fatal("two not-founds 40 s apart after visibility must be trusted")
	}
}

// TST-FOV-012 (decision): allow_parallel_on_unknown starts a parallel attempt for an unknown
// outcome only when nothing else is uncertain and steps 5–7 allow it; off, unknown waits.
func TestParallelOnUnknown(t *testing.T) {
	unknown := Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe})
	cases := []struct {
		name string
		mod  func(*Input)
		want Outcome
	}{
		{"off (default) → wait and resolve", nil, WaitAndResolve},
		{"on → parallel attempt", func(i *Input) { i.AllowParallelOnUnknown = true }, FailoverTo},
		{"on, strong idempotency with resends left → resend first", func(i *Input) { i.AllowParallelOnUnknown, i.Idempotency = true, sdk.IdempotencyStrong }, RetrySameOperation},
		{"on, another attempt uncertain → wait", func(i *Input) { i.AllowParallelOnUnknown, i.OtherAttemptUncertain = true, true }, WaitAndResolve},
		{"on, budget exhausted → wait", func(i *Input) { i.AllowParallelOnUnknown, i.Attempts, i.MaxAttempts = true, 2, 2 }, WaitAndResolve},
		{"on, no time → wait", func(i *Input) { i.AllowParallelOnUnknown = true; i.ExpiresAt = i.Now.Add(time.Minute) }, WaitAndResolve},
		{"on, no alternate → wait", func(i *Input) { i.AllowParallelOnUnknown, i.Alternate = true, "" }, WaitAndResolve},
		{"on, failover disabled → wait", func(i *Input) { i.AllowParallelOnUnknown, i.FailoverEnabled = true, false }, WaitAndResolve},
		{"on, customer saw it, S2S → wait", func(i *Input) { i.AllowParallelOnUnknown, i.ReachedCustomer = true, true }, WaitAndResolve},
		{"on, mandate execution → wait", func(i *Input) { i.AllowParallelOnUnknown, i.Operation = true, OpMandateExecute }, WaitAndResolve},
		{"on, refund → wait", func(i *Input) { i.AllowParallelOnUnknown, i.Operation = true, OpRefundCreate }, WaitAndResolve},
	}
	for _, c := range cases {
		i := in(unknown)
		if c.mod != nil {
			c.mod(&i)
		}
		got := Decide(i)
		if got.Outcome != c.want {
			t.Errorf("%s: got %s (%s, step %d), want %s", c.name, got.Outcome, got.Reason, got.Step, c.want)
		}
		if got.Outcome == FailoverTo && (got.Reason != "parallel_on_unknown" || got.Connection != i.Alternate) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// TST-RTE-009 (decision procedure): over random inputs, Decide never fails over while the
// attempt itself or any other attempt of the payment is uncertain (parallel-on-unknown off).
// The engine-level property with random event interleavings is
// payments.TestFOV014RTE009FailoverInterleavings.
func TestNoFailoverWhileUnknownProperty(t *testing.T) {
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	states := []sdk.AttemptState{sdk.AttemptUnknown, sdk.AttemptRequestSent, sdk.AttemptFailed, sdk.AttemptSucceeded,
		sdk.AttemptProcessing, sdk.AttemptRequiresAction, sdk.AttemptExpired, sdk.AttemptCancelled, sdk.AttemptAuthorized}
	classes := []sdk.ErrorClass{sdk.ErrTimeout, sdk.ErrConnect, sdk.ErrProviderUnavailable, sdk.ErrRateLimited, sdk.ErrProtocol, sdk.ErrAuthentication}
	reaches := []sdk.Reach{sdk.ReachNo, sdk.ReachMaybe, sdk.ReachYes}
	ops := []Operation{OpCreatePayment, OpCreatePayment, OpMandateCreate, OpMandateExecute, OpCapture, OpVoid, OpCancelPending, OpRefundCreate}
	idem := []sdk.IdempotencyStrength{sdk.IdempotencyNone, sdk.IdempotencyWeak, sdk.IdempotencyStrong}
	codes := []sdk.FailureCode{sdk.FailProviderUnavailable, sdk.FailUPIBankUnavailable, sdk.FailNotFoundAtProvider, sdk.FailCardDeclined}
	for n := 0; n < 200_000; n++ {
		var res Result
		if r.IntN(2) == 0 {
			res = Classify(sdk.PaymentObservation{}, &sdk.AdapterError{Class: classes[r.IntN(len(classes))],
				ReachedProvider: reaches[r.IntN(3)], NotProcessed: r.IntN(2) == 0, RetryableSameOp: r.IntN(2) == 0})
		} else {
			res = Result{State: states[r.IntN(len(states))], Failure: sdk.NewFailure(codes[r.IntN(len(codes))], "", "")}
		}
		i := in(res)
		i.Operation, i.Idempotency = ops[r.IntN(len(ops))], idem[r.IntN(3)]
		i.OtherAttemptUncertain = r.IntN(2) == 0
		i.SameOpRetries, i.Attempts = r.IntN(3), 1+r.IntN(3)
		i.ReachedCustomer, i.InteractiveSession, i.AfterCustomerAction = r.IntN(2) == 0, r.IntN(2) == 0, r.IntN(2) == 0
		d := Decide(i)
		uncertain := i.OtherAttemptUncertain || res.State == sdk.AttemptUnknown || res.State == sdk.AttemptRequestSent
		if uncertain && d.Outcome == FailoverTo {
			t.Fatalf("case %d: failover while uncertain: input %+v → %+v", n, i, d)
		}
	}
}
