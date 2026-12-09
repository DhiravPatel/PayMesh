package payments

import (
	"context"
	"errors"
	"slices"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/tracing"
)

// closeDeadline bounds closing an earlier attempt's page: the customer is waiting for the next one.
const closeDeadline = 5 * time.Second

// clockSkew is how far a provider's event time may lie before our own clock.
const clockSkew = 5 * time.Minute

// settledPayment: the payment was paid or has ended, so no further attempt may be sent for it.
func settledPayment(p *Payment) bool {
	return p.Status.Terminal() || p.Status == sm.PaymentAuthorized
}

// newDuplicates adds the provider's duplicate payments to the attempt and returns those not known
// before. A provider may list the payments of an order in any order: once the attempt is paid, the
// payment it already has stays the attempt's own and the other one is the duplicate, because
// refunds and reconciliation use the first.
func newDuplicates(a *Attempt, o *sdk.PaymentObservation) []string {
	if len(o.DuplicateProviderPayments) == 0 || (o.State != sdk.AttemptSucceeded && o.State != sdk.AttemptAuthorized) {
		return nil
	}
	paid := a.Status == sdk.AttemptSucceeded || a.Status == sdk.AttemptAuthorized
	own := o.ProviderPaymentID
	ids := append([]string{own}, o.DuplicateProviderPayments...)
	if paid && a.ProviderPaymentID != "" && slices.Contains(ids, a.ProviderPaymentID) {
		own = a.ProviderPaymentID
		o.ProviderPaymentID = own
	}
	var fresh []string
	for _, id := range ids {
		if id != "" && id != own && !slices.Contains(a.DuplicateIDs, id) && !slices.Contains(fresh, id) {
			fresh = append(fresh, id)
		}
	}
	a.DuplicateIDs = append(a.DuplicateIDs, fresh...)
	return fresh
}

// flagDuplicates tells the merchant about provider payments that took the money a second time for
// the same attempt (payment.duplicate_detected) and, with auto_refund_duplicates, refunds them
// where the provider can refund a single payment.
func (e *Engine) flagDuplicates(ctx context.Context, tx db.Tx, t *tenant.Tenant, c *change, a *Attempt, fresh []string) error {
	if len(fresh) == 0 || (a.Status != sdk.AttemptSucceeded && a.Status != sdk.AttemptAuthorized) {
		return nil
	}
	p := c.p
	p.DuplicateDetected = true
	e.Log.Warn("provider reported a duplicate capture", "payment_id", p.ID, "attempt_id", a.ID, "duplicates", len(fresh))
	c.event(sm.EvPaymentDuplicate, map[string]any{"attempts": []AttemptObject{a.Object()}, "duplicate_provider_payment_ids": fresh})
	if !t.Settings.AutoRefundDuplicates || a.Status != sdk.AttemptSucceeded {
		return nil
	}
	for _, id := range fresh {
		if _, err := e.createDuplicateRefund(ctx, tx, p, a, id); err != nil {
			if _, refused := apierr.As(err); !refused {
				return err
			}
			e.Log.Warn("duplicate capture not refunded automatically", "payment_id", p.ID, "attempt_id", a.ID, "error", err)
		}
	}
	return nil
}

// captureFailed handles a provider's report that a capture did not go through. It returns false
// when the observation says nothing of the kind.
//
//   - The attempt is still authorized: the open capture ends as failed, so that the merchant can
//     capture again.
//   - The attempt had succeeded and the provider takes the capture back (CaptureFailed): the
//     payment stays succeeded, because refunds, disputes and settlements hang on it, and carries
//     capture_failed until a later capture succeeds.
//
// Either way the merchant gets payment.capture_failed.
func (e *Engine) captureFailed(ctx context.Context, tx db.Tx, p *Payment, a *Attempt, in applyInput) (bool, error) {
	if in.Res.State != sdk.AttemptAuthorized || in.Obs.Failure == nil || !in.Source.IsVerifiedProviderSource() || a.ID != p.CurrentAttemptID {
		return false, nil
	}
	tell := false
	switch {
	case a.Status == sdk.AttemptAuthorized && p.Status == sm.PaymentAuthorized:
		op, err := latestOp(ctx, tx, a.Scope(), a.ID, opCapture, opVoid)
		if err != nil {
			return false, err
		}
		if op != nil && op.Kind == opVoid { // the provider refused to void it
			if !op.open() {
				return true, nil
			}
			return true, finishOp(ctx, tx, op, opFailed, sdk.ReachYes, in.Obs.Failure.Message, opResult{State: "failed"}, e.now())
		}
		// An event older than the capture is about an earlier one.
		if op != nil && op.open() && (op.SentAt == nil || !in.Obs.ObservedAt.Before(op.SentAt.Add(-clockSkew))) {
			if err := finishOp(ctx, tx, op, opFailed, sdk.ReachYes, in.Obs.Failure.Message, opResult{State: "failed"}, e.now()); err != nil {
				return false, err
			}
			tell = true
		}
	case a.Status == sdk.AttemptSucceeded && in.Obs.CaptureFailed:
	default:
		return false, nil
	}
	if at := in.Obs.ObservedAt; in.Obs.CaptureFailed && (p.CaptureFailedAt == nil || at.After(*p.CaptureFailedAt)) {
		tell = true
		p.CaptureFailedAt = &at
	}
	if !tell {
		return true, nil
	}
	e.Log.Warn("the provider reported a failed capture", "payment_id", p.ID, "attempt_id", a.ID, "attempt_status", a.Status)
	c := newChange(p)
	c.event(sm.EvPaymentCaptureFailed, map[string]any{"failure_code": failureCodeOf(in.Obs.Failure),
		"failure_message": truncate(in.Obs.Failure.Message, 200)})
	return true, e.commit(ctx, tx, c)
}

// CloseDeclined closes, at the provider, the payment pages of the payment's attempts that were
// declined or given up but that the customer could still pay: many providers let the customer try
// another card on the same page. It runs before the customer is sent elsewhere (a failover, a 3DS
// re-attempt, another payment of the checkout session), once per attempt. If the page turns out to
// be paid, that is applied as a late success. Best effort: a provider that cannot close a page,
// or does not answer in time, does not stop the next attempt.
func (e *Engine) CloseDeclined(ctx context.Context, s db.Scope, paymentID string) error {
	var mods []*modification
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		mods = nil
		p, err := loadPayment(ctx, tx, s, paymentID, true)
		if err != nil || p.Status == sm.PaymentSucceeded || p.Status == sm.PaymentAuthorized {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		for _, a := range atts {
			left := a.Status == sdk.AttemptFailed || (a.Status == sdk.AttemptRequiresAction && p.Status.Terminal())
			if !left || !a.ReachedCustomer || a.ReachedProvider == sdk.ReachNo {
				continue
			}
			conn, err := e.Registry.Get(ctx, s, a.ConnectionID)
			if err != nil || conn.Adapter == nil {
				continue
			}
			caps, err := e.Registry.Capabilities(ctx, conn)
			if _, ok := adapterCanceller(conn); err != nil || !ok || !caps.Payment.CancelPending {
				continue
			}
			prev, err := latestOp(ctx, tx, s, a.ID, opCancelPending)
			if err != nil {
				return err
			}
			if prev != nil {
				continue
			}
			m, err := e.startModification(ctx, tx, p, a, conn, opCancelPending, sdk.IdempotencyNone, 0, nil)
			if err != nil {
				return err
			}
			mods = append(mods, m)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, m := range mods {
		if err := e.closeAttempt(ctx, s, paymentID, m); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) closeAttempt(ctx context.Context, s db.Scope, paymentID string, m *modification) error {
	ctx = context.WithoutCancel(ctx)
	sctx, call := startAdapterCall(ctx, m.conn, m.op.Kind, tracing.String(tracing.AttrPaymentID, paymentID))
	cctx, cancel := context.WithTimeout(sctx, closeDeadline)
	obs, callErr := closePage(cctx, e.Registry.SDKConn(m.conn), m)
	cancel()
	call.end(callErr)
	closed := callErr == nil && (obs.State == sdk.AttemptCancelled || obs.State == sdk.AttemptExpired)
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		op, err := loadOp(ctx, tx, s, m.op.ID)
		if err != nil || !op.open() {
			return err
		}
		status, reach := opFailed, sdk.ReachYes
		if closed {
			status = opSucceeded
		}
		if callErr != nil {
			reach = sdk.AsAdapterError(callErr).ReachedProvider
		}
		return finishOp(ctx, tx, op, status, reach, errString(callErr), opResult{State: string(obs.State), ErrorClass: errClass(callErr)}, e.now())
	})
	if err != nil || closed {
		return err
	}
	e.Log.Warn("a declined attempt could not be closed at the provider; asking for its status", "payment_id", paymentID,
		"attempt_id", m.attempt, "state", obs.State, "error", errString(callErr))
	// The customer may have paid on that page: only a status inquiry proves it.
	if err := e.Inquire(ctx, s, m.attempt, ""); err != nil && !errors.Is(err, errNoInfo) {
		return err
	}
	return nil
}

func closePage(ctx context.Context, conn sdk.Connection, m *modification) (sdk.PaymentObservation, error) {
	c, ok := adapterCanceller(m.conn)
	if !ok {
		return sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo}
	}
	return c.CancelPending(ctx, conn, m.ref)
}
