package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// lostThenRefused processes the first send but loses the response; the resend is refused before
// it is written.
type lostThenRefused struct {
	*all.Sandbox
	creates int
	conns   map[string]bool
}

func (p *lostThenRefused) outcome(n int) error {
	switch n {
	case 1:
		return &sdk.AdapterError{Class: sdk.ErrTimeout, ReachedProvider: sdk.ReachMaybe, Err: errors.New("response lost")}
	case 2:
		return &sdk.AdapterError{Class: sdk.ErrConnect, ReachedProvider: sdk.ReachNo, NotProcessed: true, Err: errors.New("connection refused")}
	}
	return nil
}

func (p *lostThenRefused) CreatePayment(ctx context.Context, c sdk.Connection, r sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	p.creates++
	p.conns[c.ID] = true
	if p.creates == 1 {
		if _, err := p.Sandbox.CreatePayment(ctx, c, r); err != nil {
			return sdk.PaymentObservation{}, err
		}
	}
	if err := p.outcome(p.creates); err != nil {
		return sdk.PaymentObservation{}, err
	}
	return p.Sandbox.CreatePayment(ctx, c, r)
}

// A refused resend says nothing about the first send: the payment must not go to another
// provider, or the customer pays twice.
func TestRefusedResendDoesNotFailOver(t *testing.T) {
	h := newHarness(t)
	p := &lostThenRefused{Sandbox: h.sbx, conns: map[string]bool{}}
	h.useProvider(p)
	h.deliverOff.Store(true)
	h.addConn(0, nil)
	h.addConn(1, nil)
	o := h.create(5000, card(), func(c *CreateParams) { c.Scenario = "instant_success" })
	if p.creates < 2 {
		t.Fatalf("%d sends: the resend was not exercised", p.creates)
	}
	if len(p.conns) != 1 || len(h.attempts(o.ID)) != 1 {
		t.Fatalf("sent to %d connections with %d attempts", len(p.conns), len(h.attempts(o.ID)))
	}
	if o.Status != "processing" {
		t.Fatalf("status %s, want processing until the provider tells", o.Status)
	}
	h.inquireAll(o.ID)
	wantStatus(t, h.get(o.ID), "succeeded")
	if n := h.providerPayments(o.ID); n != 1 {
		t.Fatalf("%d payments at the provider", n)
	}
}

// Manual capture: a declined card, then an authorized one on the same provider page.
func TestLateAuthorizationAfterDecline(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	o := h.create(10012, card(), func(c *CreateParams) { c.CaptureMethod = sdk.CaptureManual })
	wantStatus(t, o, "failed")
	h.advance(6 * time.Minute)
	o = h.get(o.ID)
	wantStatus(t, o, "authorized")
	if o.FailureCode != "" || o.AmountCapturable != 10012 || o.LateSuccess {
		t.Fatalf("failure %q capturable %d late %v", o.FailureCode, o.AmountCapturable, o.LateSuccess)
	}
	if evs := h.events(o.ID); count(evs, "payment.authorized") != 1 {
		t.Fatalf("events %v", evs)
	}
	if _, err := h.e.Capture(h.ctx, h.s, o.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, h.get(o.ID), "succeeded")
}
