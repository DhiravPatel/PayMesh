package payments

import (
	"context"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/jobs"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// How authorizations end, and what happens to captures and voids whose answer was lost.

const (
	// modificationLost: when the provider still says "authorized" this long after a capture or void
	// was sent, it never received it.
	modificationLost = 2 * time.Minute
	// modificationStale: a provider that cannot be asked has not reported the result by then. A new
	// capture is safe: no provider captures more than was authorized.
	modificationStale = 24 * time.Hour
)

// authorizationEnded moves an authorized payment whose authorization is gone at the provider: it was
// voided there, or it lapsed.
func (e *Engine) authorizationEnded(c *change, a *Attempt) error {
	p, to := c.p, sm.PaymentCancelled
	if a.Status == sdk.AttemptExpired {
		to, p.FailureCode, p.FailureMessage = sm.PaymentExpired, string(sdk.FailExpired), "the authorization lapsed before it was captured"
	}
	p.AmountCapturable = 0
	return c.move(to, sm.PaymentGuard{ExpiryConfirmed: true})
}

// releaseAuthorization voids an authorization nobody wants: it arrived after the payment had ended, or
// another attempt holds the money already.
func (e *Engine) releaseAuthorization(ctx context.Context, tx db.Tx, p *Payment, a *Attempt, caps sdk.Capabilities) error {
	if !caps.Payment.Void {
		e.Log.Error("the customer's money is held for a payment that has ended, and the provider cannot void it", "payment_id", p.ID, "attempt_id", a.ID)
		return nil
	}
	e.Log.Warn("voiding an authorization of a payment that has ended", "payment_id", p.ID, "attempt_id", a.ID)
	op, err := insertOp(ctx, tx, p.Scope(), opVoid, a.ID, p.ID, a.ConnectionID, caps.Idempotency.Void, caps.Idempotency.KeyMaxLen,
		requestHash(opVoid, a.ProviderReference, ""), nil)
	if err != nil {
		return err
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobModificationSend, TenantID: p.TenantID, Environment: p.Environment,
		Payload: map[string]string{"operation_id": op.ID}, RunAt: e.now(), UniqueKey: "modification:" + op.ID})
}

// askAboutModification keeps asking the provider while a capture or void of an authorized attempt is
// open. stillAuthorized is an answer of the provider: after a while it means that the request got lost.
func (e *Engine) askAboutModification(ctx context.Context, tx db.Tx, p *Payment, a *Attempt, stillAuthorized bool) error {
	if a.Status != sdk.AttemptAuthorized {
		return nil
	}
	op, err := latestOp(ctx, tx, a.Scope(), a.ID, opCapture, opVoid)
	if err != nil || op == nil || !op.open() || op.SentAt == nil {
		return err
	}
	now := e.now()
	if stillAuthorized && op.Status == opUnknown && now.Sub(*op.SentAt) >= modificationLost {
		if err := finishOp(ctx, tx, op, opFailed, sdk.ReachYes, "the provider did not receive it", opResult{State: "failed"}, now); err != nil {
			return err
		}
		if op.Kind != opCapture || a.ID != p.CurrentAttemptID || p.Status != sm.PaymentAuthorized {
			return nil
		}
		c := newChange(p)
		c.event(sm.EvPaymentCaptureFailed, map[string]any{"failure_code": string(sdk.FailNotFoundAtProvider),
			"failure_message": "the provider did not receive the capture; capture again"})
		return e.commit(ctx, tx, c)
	}
	if d, ok := failover.NextInquiry(a.StatusCheckCount); ok {
		t := op.SentAt.Add(d)
		if t.Before(now) {
			t = now.Add(time.Minute)
		}
		a.NextStatusCheckAt = &t
	}
	return nil
}
