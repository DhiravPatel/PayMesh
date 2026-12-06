package payments

import (
	"context"

	"github.com/paymesh/paymesh/internal/db"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// ResumeCreate finishes a create-and-confirm request that stopped between its two
// transactions (03 §3.9, crash point "before operation insert commits"). Create commits the
// payment, its payment.created event and the Idempotency-Key attachment first, and only then
// routes and sends. If the process dies in between, the payment stays `created` with no
// attempt, and nothing was sent to any provider. The merchant's retry with the same
// Idempotency-Key, and therefore the same request body, is reprocessed: the confirmation runs
// now.
//
// The caller must only use this for a retry of a create request that asked for confirm=true.
// Confirmation runs only while the payment is still `created`, has a payment method, has never
// had an attempt and has not expired; otherwise the current state is returned unchanged.
// routeAndSend locks the payment and re-checks its status and attempts, so a concurrent
// confirmation cannot produce a second attempt.
func (e *Engine) ResumeCreate(ctx context.Context, s db.Scope, id string) (*Object, error) {
	var p *Payment
	if err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		p, err = loadPayment(ctx, tx, s, id, false)
		return err
	}); err != nil {
		return nil, err
	}
	if p.Status == sm.PaymentCreated && p.AttemptCount == 0 && p.Method != nil && e.now().Before(p.ExpiresAt) {
		t, err := e.Tenants.Get(ctx, s.TenantID)
		if err != nil {
			return nil, err
		}
		if err := e.confirm(ctx, s, id, t); err != nil {
			return nil, err
		}
	}
	return e.Get(ctx, s, id, Expand{})
}
