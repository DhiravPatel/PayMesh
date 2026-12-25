package payments

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/ids"
)

// outcomeProvider plays a provider whose captures finish by webhook and that can refuse to close
// a page.
type outcomeProvider struct {
	*all.Sandbox
	mu           sync.Mutex
	asyncCapture bool
	onCapture    func()
	orderOnly    bool
	log          []string
	closing      func() (sdk.PaymentObservation, error)
	refunds      []sdk.PaymentRef
}

func (p *outcomeProvider) note(s string) {
	p.mu.Lock()
	p.log = append(p.log, s)
	p.mu.Unlock()
}

func (p *outcomeProvider) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log)
}

func (p *outcomeProvider) Capabilities(ctx context.Context, c sdk.Connection) (sdk.Capabilities, error) {
	caps, err := p.Sandbox.Capabilities(ctx, c)
	caps.Refund.ByPayment = !p.orderOnly
	return caps, err
}

func (p *outcomeProvider) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	p.note("create " + c.ID)
	return p.Sandbox.CreatePayment(ctx, c, r)
}

func (p *outcomeProvider) Capture(ctx context.Context, c sdk.Connection, r sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	if !p.asyncCapture {
		return p.Sandbox.Capture(ctx, c, r)
	}
	if p.onCapture != nil {
		p.onCapture()
	}
	return sdk.PaymentObservation{State: sdk.AttemptProcessing}, nil
}

func (p *outcomeProvider) CancelPending(ctx context.Context, c sdk.Connection, r sdk.PaymentRef) (sdk.PaymentObservation, error) {
	p.note("close " + c.ID)
	if p.closing != nil {
		return p.closing()
	}
	return sdk.PaymentObservation{State: sdk.AttemptCancelled}, nil
}

func (p *outcomeProvider) CreateRefund(ctx context.Context, c sdk.Connection, r sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	p.mu.Lock()
	p.refunds = append(p.refunds, r.Payment)
	p.mu.Unlock()
	return p.Sandbox.CreateRefund(ctx, c, r)
}

func newOutcomeHarness(t *testing.T) (*harness, *outcomeProvider) {
	h := newHarness(t)
	p := &outcomeProvider{Sandbox: h.sbx}
	h.useProvider(p)
	return h, p
}

// webhook applies a provider webhook about an attempt.
func (h *harness) webhook(conn, attemptID string, obs sdk.PaymentObservation) {
	h.t.Helper()
	c, err := h.reg.GetAny(h.ctx, conn)
	if err != nil {
		h.t.Fatal(err)
	}
	obs.Source = sdk.SourceWebhook
	if obs.ObservedAt.IsZero() {
		obs.ObservedAt = time.Now()
	}
	if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment, Payment: &obs, PaymentRef: &sdk.PaymentRef{AttemptID: attemptID}}); err != nil {
		h.t.Fatal(err)
	}
}

func failedCapture(after bool, at time.Time) sdk.PaymentObservation {
	return sdk.PaymentObservation{State: sdk.AttemptAuthorized, ObservedAt: at, CaptureFailed: after,
		Failure: sdk.NewFailure(sdk.FailProcessingError, "CAPTURE", "Insufficient balance on payment")}
}

func (h *harness) authorized(amount int64) *Object {
	h.t.Helper()
	o := h.create(amount, card(), func(p *CreateParams) { p.CaptureMethod, p.Scenario = "manual", "instant_success" })
	wantStatus(h.t, o, "authorized")
	return o
}

// A capture the provider refuses by webhook ends the operation: the merchant is told and can
// capture again. Before, it stayed "in progress" for good.
func TestAsyncCaptureRefused(t *testing.T) {
	for _, early := range []bool{false, true} { // early: the webhook beats the capture response
		h, p := newOutcomeHarness(t)
		conn := h.addConn(0, nil)
		o := h.authorized(50000)
		att := h.attempts(o.ID)[0].ID
		p.asyncCapture = true
		if early {
			p.onCapture = func() { h.webhook(conn, att, failedCapture(false, time.Now())) }
		}
		if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil {
			t.Fatal(err)
		}
		if !early {
			if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err == nil {
				t.Fatal("a second capture started while the first was open")
			}
			h.webhook(conn, att, failedCapture(false, time.Now().Add(-time.Hour))) // about an older capture
			if contains2(h.events(o.ID), "payment.capture_failed") {
				t.Fatal("an older event ended the running capture")
			}
			h.webhook(conn, att, failedCapture(false, time.Now()))
		}
		if n := fovCount(h.events(o.ID), "payment.capture_failed"); n != 1 {
			t.Fatalf("early %v: %d capture_failed events", early, n)
		}
		got := h.get(o.ID)
		wantStatus(t, got, "authorized")
		p.asyncCapture = false
		if got, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil || got.Status != "succeeded" || got.CaptureFailed {
			t.Fatalf("early %v: capture again: %+v %v", early, got, err)
		}
	}
}

// The provider takes back a capture it had confirmed.
func TestCaptureTakenBack(t *testing.T) {
	h, _ := newOutcomeHarness(t)
	conn := h.addConn(0, nil)
	o := h.create(50000, card(), func(p *CreateParams) { p.Scenario = "instant_success" })
	wantStatus(t, o, "succeeded")
	att := h.attempts(o.ID)[0].ID
	at := time.Now().Truncate(time.Second).Add(time.Hour)
	// A refused second capture says nothing about the first.
	h.webhook(conn, att, failedCapture(false, at))
	if got := h.get(o.ID); got.CaptureFailed {
		t.Fatal("a refused second capture flagged the payment")
	}
	for range 2 { // redelivered
		h.webhook(conn, att, failedCapture(true, at))
	}
	got := h.get(o.ID)
	wantStatus(t, got, "succeeded")
	if !got.CaptureFailed || fovCount(h.events(o.ID), "payment.capture_failed") != 1 {
		t.Fatalf("capture_failed %v, events %v", got.CaptureFailed, h.events(o.ID))
	}
	ok := sdk.PaymentObservation{State: sdk.AttemptSucceeded, AmountCaptured: 50000, ObservedAt: at.Add(-time.Minute)}
	h.webhook(conn, att, ok) // the first capture's confirmation, delivered late
	if !h.get(o.ID).CaptureFailed {
		t.Fatal("an older success cleared the flag")
	}
	ok.ObservedAt = at.Add(24 * time.Hour)
	h.webhook(conn, att, ok)
	if h.get(o.ID).CaptureFailed || fovCount(h.events(o.ID), "payment.succeeded") != 2 {
		t.Fatalf("the new capture is not reported: %v", h.events(o.ID))
	}
}

// The customer pays the same provider order twice; the second payment shows up after the first.
func TestProviderDuplicateRefund(t *testing.T) {
	setup := func(t *testing.T, auto bool) (*harness, *outcomeProvider, *Object, string, string) {
		h, p := newOutcomeHarness(t)
		if auto {
			h.fovTenantSetting(`{"auto_refund_duplicates": true}`)
		}
		h.addConn(0, nil)
		other := h.create(50000, card(), func(p *CreateParams) { p.Scenario = "instant_success" }) // a real second charge to refund
		o := h.create(50000, card(), func(p *CreateParams) { p.Scenario = "instant_success" })
		own, dup := h.attempts(o.ID)[0].ProviderPaymentID, h.attempts(other.ID)[0].ProviderPaymentID
		h.sql(`UPDATE payment_attempts SET provider_payment_id = NULL WHERE payment_id = $1`, other.ID) // not a PayMesh charge
		// The provider lists the newest payment first.
		obs := sdk.PaymentObservation{State: sdk.AttemptSucceeded, ProviderPaymentID: dup, DuplicateProviderPayments: []string{own}}
		for range 2 {
			h.webhook(o.ConnectionID, h.attempts(o.ID)[0].ID, obs)
		}
		a := h.attempts(o.ID)[0]
		if a.ProviderPaymentID != own || !slices.Equal(a.DuplicateIDs, []string{dup}) {
			t.Fatalf("own %s duplicates %v, want %s and %s", a.ProviderPaymentID, a.DuplicateIDs, own, dup)
		}
		if got := h.get(o.ID); !got.DuplicateDetected || fovCount(h.events(o.ID), "payment.duplicate_detected") != 1 {
			t.Fatalf("not flagged once: %v", h.events(o.ID))
		}
		return h, p, o, own, dup
	}
	check := func(t *testing.T, h *harness, p *outcomeProvider, o *Object, dup string) {
		t.Helper()
		if len(p.refunds) != 1 || p.refunds[0].ProviderPaymentID != dup || p.refunds[0].ProviderReference != "" {
			t.Fatalf("provider refunds %+v", p.refunds)
		}
		h.settleRefunds(o.ID)
		got := h.get(o.ID)
		if got.AmountRefunded != 0 || got.AmountRefundPending != 0 || len(got.Refunds) != 1 || got.Refunds[0].ProviderPaymentID != dup {
			t.Fatalf("payment amounts changed: %+v", got)
		}
		h.assertRefundBookkeeping()
		// The payment itself is still refundable in full.
		if r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID}); err != nil || r.Amount != 50000 || r.ProviderPaymentID != "" {
			t.Fatalf("refund of the payment: %+v %v", r, err)
		}
		h.assertRefundBookkeeping()
	}
	t.Run("by the merchant", func(t *testing.T) {
		h, p, o, _, dup := setup(t, false)
		if len(h.get(o.ID).Refunds) != 0 {
			t.Fatal("refunded without auto_refund_duplicates")
		}
		for _, id := range []string{"pay_other", ""} {
			_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, ProviderPaymentID: id, Amount: ptr(int64(60000))})
			if ae, ok := apierr.As(err); !ok || ae.Code == "" {
				t.Fatalf("id %q: %v", id, err)
			}
		}
		if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, ProviderPaymentID: dup}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, ProviderPaymentID: dup}); err == nil {
			t.Fatal("the duplicate was refunded twice")
		}
		check(t, h, p, o, dup)
	})
	t.Run("automatically", func(t *testing.T) {
		h, p, o, _, dup := setup(t, true)
		rs := h.get(o.ID).Refunds
		if len(rs) != 1 || rs[0].Origin != "duplicate_auto" {
			t.Fatalf("refunds %+v", rs)
		}
		if err := h.e.sendRefund(h.ctx, h.s, rs[0].ID); err != nil {
			t.Fatal(err)
		}
		check(t, h, p, o, dup)
	})
	t.Run("provider refunds orders only", func(t *testing.T) {
		h, p, o, _, dup := setup(t, false)
		p.orderOnly = true
		h.reg.Invalidate(h.ctx, o.ConnectionID)
		_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, ProviderPaymentID: dup})
		if ae, ok := apierr.As(err); !ok || ae.Code != "capability_not_supported" {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("the duplicate was charged back", func(t *testing.T) {
		h, _, o, own, dup := setup(t, false)
		a := h.attempts(o.ID)[0]
		dispute := func(pid string, amount int64) {
			h.sql(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency,
				reason, status, metadata) VALUES ($1,$2,$3,$4,$5,$6,$1,$7,'INR','duplicate','lost',jsonb_build_object('provider_payment_id', $8::text))`,
				ids.New(ids.Dispute), h.s.TenantID, h.s.Environment, o.ID, a.ID, a.ConnectionID, amount, pid)
		}
		dispute(dup, 50000)
		_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, ProviderPaymentID: dup})
		if ae, ok := apierr.As(err); !ok || ae.Code != "payment_not_refundable" || ae.Details["reason"] != "charged_back" {
			t.Fatalf("refund of a charged back duplicate: %v", err)
		}
		// The payment's own charge is untouched by the duplicate's chargeback, not by its own.
		dispute(own, 10000)
		_, err = h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: ptr(int64(40001))})
		if ae, ok := apierr.As(err); !ok || ae.Code != "refund_amount_exceeds_refundable" {
			t.Fatalf("refund over the payment's own chargeback: %v", err)
		}
		if r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: ptr(int64(40000))}); err != nil || r.Amount != 40000 {
			t.Fatalf("refund of the payment: %+v %v", r, err)
		}
		h.assertRefundBookkeeping()
	})
}

// A declined attempt's page is closed before the next attempt is sent; if it was paid meanwhile,
// the next attempt is never sent.
func TestDeclinedPageClosedBeforeFailover(t *testing.T) {
	run := func(t *testing.T, prepare func(h *harness, p *outcomeProvider, o *Object)) (*harness, *outcomeProvider, *Object, string, string) {
		h, p := newOutcomeHarness(t)
		a, b := h.addConn(0, nil), h.addConn(1, nil)
		h.fovPolicy(fovPriorityPolicy(map[string]any{"after_customer_action": true}, 3, a, b))
		cs := h.fovOpenSession(250000)
		o := h.create(250000, upi("intent", ""), func(c *CreateParams) { c.CheckoutSessionID = cs })
		wantStatus(t, o, "requires_customer_action")
		h.fovBankDownAfterIntent(a, h.attempts(o.ID)[0].ID)
		if prepare != nil {
			prepare(h, p, o)
		}
		h.fovDispatch(o.ID)
		return h, p, h.get(o.ID), a, b
	}
	pay := func(h *harness, p *outcomeProvider, o *Object) {
		h.deliverOff.Store(true)
		if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
			h.t.Fatal(err)
		}
	}
	t.Run("closed", func(t *testing.T) {
		_, p, o, a, b := run(t, nil)
		wantStatus(t, o, "requires_customer_action")
		if got := p.calls(); !slices.Equal(got, []string{"create " + a, "close " + a, "create " + b}) {
			t.Fatalf("calls %v", got)
		}
	})
	t.Run("paid meanwhile", func(t *testing.T) {
		h, p, o, a, _ := run(t, func(h *harness, p *outcomeProvider, o *Object) {
			pay(h, p, o)
			p.closing = func() (sdk.PaymentObservation, error) {
				return sdk.PaymentObservation{State: sdk.AttemptSucceeded}, nil
			}
		})
		wantStatus(t, o, "succeeded")
		if o.ConnectionID != a || o.OutcomeUncertain || o.DuplicateDetected || !slices.Equal(p.calls(), []string{"create " + a, "close " + a}) {
			t.Fatalf("payment %+v calls %v", o, p.calls())
		}
		if atts := h.attempts(o.ID); len(atts) != 2 || atts[1].Status != "failed" || atts[1].ReachedProvider != "no" {
			t.Fatalf("attempts %+v", atts)
		}
	})
	t.Run("success webhook before the send", func(t *testing.T) {
		_, p, o, a, _ := run(t, func(h *harness, _ *outcomeProvider, o *Object) {
			h.webhook(h.attempts(o.ID)[0].ConnectionID, h.attempts(o.ID)[0].ID, sdk.PaymentObservation{State: sdk.AttemptSucceeded, AmountCaptured: 250000})
		})
		wantStatus(t, o, "succeeded")
		if !slices.Equal(p.calls(), []string{"create " + a}) || o.OutcomeUncertain {
			t.Fatalf("calls %v", p.calls())
		}
	})
	t.Run("provider does not answer", func(t *testing.T) {
		_, p, o, _, b := run(t, func(_ *harness, p *outcomeProvider, _ *Object) {
			p.closing = func() (sdk.PaymentObservation, error) {
				return sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe}
			}
		})
		wantStatus(t, o, "requires_customer_action")
		if o.ConnectionID != b || !slices.Contains(p.calls(), "create "+b) {
			t.Fatalf("no failover: %v", p.calls())
		}
	})
}
