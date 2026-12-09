package payments

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
)

// Found by the code review of one-time payments, December 2026.

// answers is the sandbox with answers a test can replace.
type answers struct {
	*all.Sandbox
	create  func() error // after the sandbox created the payment
	capture func(context.Context, sdk.Connection, sdk.CaptureRequest) (sdk.PaymentObservation, error)
	void    func() (sdk.PaymentObservation, error)
	cancel  func() (sdk.PaymentObservation, error)
	get     func() (sdk.PaymentObservation, error)
	refund  func() (sdk.RefundObservation, error)
	lookup  func() (sdk.RefundObservation, error)
	voids   int
}

func (p *answers) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	o, err := p.Sandbox.CreatePayment(ctx, c, r)
	if p.create != nil {
		if cerr := p.create(); cerr != nil {
			return sdk.PaymentObservation{}, cerr
		}
	}
	return o, err
}

func (p *answers) Capture(ctx context.Context, c sdk.Connection, r sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	if p.capture != nil {
		return p.capture(ctx, c, r)
	}
	return p.Sandbox.Capture(ctx, c, r)
}

func (p *answers) Void(ctx context.Context, c sdk.Connection, r sdk.VoidRequest) (sdk.PaymentObservation, error) {
	p.voids++
	if p.void != nil {
		return p.void()
	}
	return p.Sandbox.Void(ctx, c, r)
}

func (p *answers) CancelPending(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if p.cancel != nil {
		return p.cancel()
	}
	return p.Sandbox.CancelPending(ctx, c, r)
}

func (p *answers) GetPayment(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if p.get != nil {
		return p.get()
	}
	return p.Sandbox.GetPayment(ctx, c, r)
}

func (p *answers) CreateRefund(ctx context.Context, c sdk.Connection, r sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if p.refund != nil {
		return p.refund()
	}
	return p.Sandbox.CreateRefund(ctx, c, r)
}

func (p *answers) GetRefund(ctx context.Context, c sdk.Connection, r sdk.RefundRef) (sdk.RefundObservation, error) {
	if p.lookup != nil {
		return p.lookup()
	}
	return p.Sandbox.GetRefund(ctx, c, r)
}

var lostAnswer = &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("timeout")}

func answersHarness(t *testing.T) (*harness, *answers) {
	h := newHarness(t)
	p := &answers{Sandbox: h.sbx}
	h.useProvider(p)
	return h, p
}

func (h *harness) expectPayment(id, status string, event string) *Object {
	h.t.Helper()
	o := h.get(id)
	if o.Status != status || event != "" && !slices.Contains(h.events(id), event) {
		h.t.Fatalf("payment is %s with events %v, want %s and %s", o.Status, h.events(id), status, event)
	}
	return o
}

// The provider ends an authorization: the payment ends, too.
func TestAuthorizationEndsAtProvider(t *testing.T) {
	for st, want := range map[sdk.AttemptState]string{sdk.AttemptCancelled: "cancelled", sdk.AttemptExpired: "expired"} {
		h, _ := answersHarness(t)
		conn := h.addConn(0, nil)
		o := h.authorized(50000)
		h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: st})
		if got := h.expectPayment(o.ID, want, "payment."+want); got.AmountCapturable != 0 {
			t.Errorf("capturable %d", got.AmountCapturable)
		}
	}
	// A void that the provider confirms later (Adyen).
	h, p := answersHarness(t)
	conn := h.addConn(0, nil)
	o := h.authorized(50000)
	p.void = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptProcessing}, nil
	}
	if _, err := h.e.Cancel(h.ctx, h.s, o.ID, "requested_by_customer"); err != nil {
		t.Fatal(err)
	}
	h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptCancelled})
	h.expectPayment(o.ID, "cancelled", "payment.cancelled")
	// One that an earlier version left behind.
	o = h.authorized(50000)
	h.sql(`UPDATE payment_attempts SET status='cancelled' WHERE payment_id=$1`, o.ID)
	if err := h.e.ExpirePayment(h.ctx, h.s, o.ID); err != nil {
		t.Fatal(err)
	}
	h.expectPayment(o.ID, "cancelled", "payment.cancelled")
}

// The answer to a capture is lost, and the provider never got the request: the merchant can capture again.
func TestLostCaptureCanBeRepeated(t *testing.T) {
	h, p := answersHarness(t)
	h.addConn(0, map[string]any{"idempotency": "weak"})
	o := h.authorized(50000)
	p.capture = func(context.Context, sdk.Connection, sdk.CaptureRequest) (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{}, lostAnswer
	}
	if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	p.capture = nil
	for i := range 8 {
		h.later(time.Duration(i+1) * time.Minute)
		h.restart()
	}
	h.expectPayment(o.ID, "authorized", "payment.capture_failed")
	if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	h.expectPayment(o.ID, "succeeded", "payment.succeeded")
}

// The provider captured, but the answer, the first lookup and the webhook are lost.
func TestLostCaptureIsFound(t *testing.T) {
	h, p := answersHarness(t)
	h.addConn(0, map[string]any{"idempotency": "weak"})
	h.deliverOff.Store(true)
	o := h.authorized(50000)
	p.capture = func(ctx context.Context, c sdk.Connection, r sdk.CaptureRequest) (sdk.PaymentObservation, error) {
		if _, err := p.Sandbox.Capture(ctx, c, r); err != nil {
			t.Error(err)
		}
		return sdk.PaymentObservation{}, lostAnswer
	}
	if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	p.get = func() (sdk.PaymentObservation, error) { return sdk.PaymentObservation{}, lostAnswer }
	h.later(10 * time.Second)
	h.restart()
	p.get = nil
	for i := range 4 {
		h.later(time.Duration(i+1) * time.Hour)
		h.restart()
	}
	h.expectPayment(o.ID, "succeeded", "payment.succeeded")
}

// The second charge is recorded although it cannot be refunded automatically.
func TestDuplicateOnDisabledConnection(t *testing.T) {
	h, fp := newFOVHarness(t)
	a, b := h.addConn(0, map[string]any{"idempotency": "weak"}), h.addConn(1, nil)
	fp.force(b, "instant_success")
	h.fovPolicy(fovPriorityPolicy(map[string]any{"allow_parallel_on_unknown": true}, 3, a, b))
	h.fovTenantSetting(`{"auto_refund_duplicates": true}`)
	h.deliverOff.Store(true)
	o := h.create(250006, upi("collect", "someone@okbank"))
	h.sql(`UPDATE provider_connections SET status='disabled' WHERE id=$1`, a)
	h.reg.Invalidate(h.ctx, a)
	h.advance(10 * time.Second)
	if err := h.e.Inquire(h.ctx, h.s, h.attempts(o.ID)[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := h.expectPayment(o.ID, "succeeded", "payment.duplicate_detected"); !got.DuplicateDetected {
		t.Fatalf("%+v", got)
	}
}

// A refund given up as unknown to the provider goes through after all: it counts.
func TestRefundFoundLater(t *testing.T) {
	h, p := answersHarness(t)
	conn := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.succeededCard(50000)
	p.refund = func() (sdk.RefundObservation, error) { return sdk.RefundObservation{}, lostAnswer }
	p.lookup = func() (sdk.RefundObservation, error) { return sdk.RefundObservation{NotFound: true}, nil }
	r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		h.later(time.Duration(i+1) * 2 * time.Minute)
		_ = h.e.inquireRefund(h.ctx, h.s, r.ID)
	}
	if got := h.get(o.ID); got.Refunds[0].Status != "failed" || got.AmountRefundPending != 0 {
		t.Fatalf("%+v", got.Refunds[0])
	}
	c, err := h.reg.GetAny(h.ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsRefund, RefundRef: &sdk.RefundRef{RefundID: r.ID}, Refund: &sdk.RefundObservation{
		State: sdk.RefundSucceeded, ProviderRefundID: "rf_1", Amount: sdk.Money{Amount: 50000, Currency: "INR"}, ObservedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if got := h.get(o.ID); got.Refunds[0].Status != "succeeded" || got.AmountRefunded != 50000 {
		t.Fatalf("refunded %d: %+v", got.AmountRefunded, got.Refunds[0])
	}
	if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID}); err == nil {
		t.Fatal("refunded twice")
	}
	if n := h.incidents(actionRefundedTwice, o.ID); n != 0 {
		t.Fatalf("%d incidents for a refund made once", n)
	}
}

func (h *harness) incidents(action, paymentID string) (n int) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = $2 AND object_id = $3`, h.s.TenantID, action, paymentID).Scan(&n)
	}); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// The same, but the merchant had made the refund again: they are told. Also when part was refunded,
// which the amounts of the payment do not give away.
func TestRefundFoundAfterRepeat(t *testing.T) {
	for _, amount := range []int64{50000, 10000} {
		h, p := answersHarness(t)
		conn := h.addConn(0, nil)
		h.deliverOff.Store(true)
		o := h.succeededCard(50000)
		p.refund = func() (sdk.RefundObservation, error) { return sdk.RefundObservation{}, lostAnswer }
		p.lookup = func() (sdk.RefundObservation, error) { return sdk.RefundObservation{NotFound: true}, nil }
		r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amount})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			h.later(time.Duration(i+1) * 2 * time.Minute)
			_ = h.e.inquireRefund(h.ctx, h.s, r.ID)
		}
		p.refund = func() (sdk.RefundObservation, error) {
			return sdk.RefundObservation{State: sdk.RefundSucceeded, ProviderRefundID: "rf_2"}, nil
		}
		if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amount}); err != nil {
			t.Fatal(err)
		}
		c, err := h.reg.GetAny(h.ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // webhooks repeat
			if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsRefund, RefundRef: &sdk.RefundRef{RefundID: r.ID}, Refund: &sdk.RefundObservation{
				State: sdk.RefundSucceeded, ProviderRefundID: "rf_1", Amount: sdk.Money{Amount: amount, Currency: "INR"}, ObservedAt: time.Now()}}); err != nil {
				t.Fatal(err)
			}
		}
		if got, n := h.get(o.ID), h.incidents(actionRefundedTwice, o.ID); n != 1 || got.AmountRefunded != min(2*amount, 50000) {
			t.Fatalf("%d incidents, refunded %d", n, got.AmountRefunded)
		}
	}
}

// The provider refuses to release an authorization that nobody wants: the merchant is told.
func TestLateAuthorizationNotVoided(t *testing.T) {
	h, p := answersHarness(t)
	conn := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(50016, card(), func(p *CreateParams) { p.CaptureMethod = "manual" })
	p.cancel = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptRequiresAction}, nil
	}
	if _, err := h.e.Cancel(h.ctx, h.s, o.ID, "requested_by_customer"); err != nil {
		t.Fatal(err)
	}
	p.void = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptFailed}, nil
	}
	h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptAuthorized, AmountAuthorized: 50016})
	h.drainJobs()
	if n := h.incidents(actionMoneyHeld, o.ID); p.voids == 0 || n != 1 {
		t.Fatalf("%d voids, %d incidents", p.voids, n)
	}
}

// The customer authorizes on the provider's page after the payment was cancelled: the hold is released.
func TestLateAuthorizationIsVoided(t *testing.T) {
	h, p := answersHarness(t)
	conn := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(50016, card(), func(p *CreateParams) { p.CaptureMethod = "manual" })
	p.cancel = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptRequiresAction}, nil
	}
	if _, err := h.e.Cancel(h.ctx, h.s, o.ID, "requested_by_customer"); err != nil {
		t.Fatal(err)
	}
	h.expectPayment(o.ID, "cancelled", "payment.cancelled")
	p.void = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptCancelled}, nil
	}
	h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptAuthorized, AmountAuthorized: 50016})
	h.drainJobs()
	if got := h.expectPayment(o.ID, "cancelled", ""); p.voids != 1 || got.Attempts[0].Status != "cancelled" {
		t.Fatalf("%d voids, attempt %s", p.voids, got.Attempts[0].Status)
	}
}

// A bank debit takes days: the payment does not expire while the provider says it is under way.
func TestSlowMethodDoesNotExpire(t *testing.T) {
	h, p := answersHarness(t)
	conn := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(50000, card())
	h.sql(`UPDATE payments SET method_type='international_apm', method_options='{"type":"international_apm","apm":{"type":"sepa_debit"}}' WHERE id=$1`, o.ID)
	under := sdk.PaymentObservation{State: sdk.AttemptProcessing}
	p.get = func() (sdk.PaymentObservation, error) { return under, nil }
	p.cancel = func() (sdk.PaymentObservation, error) { return under, nil }
	h.webhook(conn, h.attempts(o.ID)[0].ID, under)
	for i := range 12 {
		h.later(time.Duration(i+1) * 8 * time.Hour)
		h.restart()
		h.sql(`UPDATE payments SET next_expiry_check_at = now() - interval '1 second' WHERE id=$1`, o.ID)
		if err := h.e.ExpirePayment(h.ctx, h.s, o.ID); err != nil {
			t.Fatal(err)
		}
	}
	h.expectPayment(o.ID, "processing", "")
	h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptSucceeded, AmountCaptured: 50000})
	if got := h.expectPayment(o.ID, "succeeded", "payment.succeeded"); got.LateSuccess {
		t.Error("counted as a late success")
	}
}

// Confirming again while the first request is at the provider does not rewrite the method.
func TestConfirmWhileSending(t *testing.T) {
	h, p := answersHarness(t)
	h.addConn(0, nil)
	o := h.create(50000, card(), func(p *CreateParams) { p.Confirm = false })
	p.create = func() error {
		if _, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{Method: upi("collect", "someone@okbank")}); code(err) != "state_transition_invalid" {
			t.Errorf("confirm during the send: %v", err)
		}
		return nil
	}
	if _, err := h.e.Confirm(h.ctx, h.s, o.ID, ConfirmParams{}); err != nil {
		t.Fatal(err)
	}
	if got := h.get(o.ID); got.PaymentMethod.Type != sdk.MethodCard {
		t.Fatalf("method %s", got.PaymentMethod.Type)
	}
}

// The customer begins to pay while the merchant cancels.
func TestCancelWhileCustomerPays(t *testing.T) {
	for _, st := range []sdk.AttemptState{sdk.AttemptCancelled, sdk.AttemptRequiresAction} {
		h, p := answersHarness(t)
		conn := h.addConn(0, nil)
		h.deliverOff.Store(true)
		o := h.create(50016, card())
		p.cancel = func() (sdk.PaymentObservation, error) {
			h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptProcessing})
			return sdk.PaymentObservation{State: st}, nil
		}
		_, err := h.e.Cancel(h.ctx, h.s, o.ID, "requested_by_customer")
		if st == sdk.AttemptCancelled { // the provider did it
			if err != nil {
				t.Fatal(err)
			}
			h.expectPayment(o.ID, "cancelled", "payment.cancelled")
		} else if code(err) != "state_transition_invalid" {
			t.Fatalf("%v", err)
		} else {
			h.expectPayment(o.ID, "processing", "")
		}
	}
}

// The provider refuses a void (Adyen says so by webhook): the payment can be captured.
func TestRefusedVoidUnblocksCapture(t *testing.T) {
	h, p := answersHarness(t)
	conn := h.addConn(0, nil)
	o := h.authorized(50000)
	p.void = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptProcessing}, nil
	}
	if _, err := h.e.Cancel(h.ctx, h.s, o.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err == nil {
		t.Fatal("captured during a void")
	}
	h.webhook(conn, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptAuthorized, Failure: sdk.NewFailure(sdk.FailProcessingError, "", "refused")})
	if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	h.expectPayment(o.ID, "succeeded", "")
}

// The network refuses the first close at expiry: the payment still ends as expired.
func TestRetriedCloseAtExpiry(t *testing.T) {
	h, p := answersHarness(t)
	h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(50016, card())
	p.cancel = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo, Err: errors.New("refused")}
	}
	h.later(31 * time.Minute)
	if err := h.e.ExpireDue(h.ctx); err != nil {
		t.Fatal(err)
	}
	p.cancel = func() (sdk.PaymentObservation, error) {
		return sdk.PaymentObservation{State: sdk.AttemptCancelled}, nil
	}
	h.later(33 * time.Minute)
	h.drainJobs()
	h.expectPayment(o.ID, "expired", "payment.expired")
}
