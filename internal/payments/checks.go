package payments

import (
	"context"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/registry"
)

// Proof is something a connection has shown to work with a real payment or refund.
type Proof struct {
	ConnectionID string
	Check        string // registry.CheckPayment, ...
	PaymentID    string
	RefundID     string
	// StartedAt is when the payment attempt or refund was created: one started before the
	// credentials changed proves nothing about the new ones.
	StartedAt time.Time
}

// proofKey remembers what is already stored, so that normal traffic costs no query. A changed
// connection has a new config version and has to prove itself again.
type proofKey struct {
	connectionID, check string
	version             int
}

// prove passes a proof on once tx has committed. It is outside the payment's transaction: a
// failure here must not touch the payment.
func (e *Engine) prove(ctx context.Context, tx db.Tx, s db.Scope, p Proof) {
	if e.Proved == nil {
		return
	}
	db.AfterCommit(tx, func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		conn, err := e.Registry.Get(ctx, s, p.ConnectionID)
		if err != nil {
			return
		}
		key := proofKey{p.ConnectionID, p.Check, conn.ConfigVersion}
		if _, ok := e.proofs.Load(key); ok {
			return
		}
		stored, err := e.Proved(ctx, s, p)
		if err != nil {
			e.Log.Warn("recording a connection check failed", "connection_id", p.ConnectionID, "check", p.Check, "error", err)
		} else if stored {
			e.proofs.Store(key, true)
		}
	})
}

// proveAttempt records what an attempt observation shows about its connection. Manual and
// reconciliation results do not come from the provider's API or webhooks and show nothing.
func (e *Engine) proveAttempt(ctx context.Context, tx db.Tx, p *Payment, a *Attempt, in applyInput) {
	proof := Proof{ConnectionID: a.ConnectionID, PaymentID: p.ID, StartedAt: a.CreatedAt}
	switch in.Source {
	case sdk.SourceWebhook:
		proof.Check = registry.CheckWebhook
		e.prove(ctx, tx, p.Scope(), proof)
	case sdk.SourceStatusInquiry:
		if in.Res.Failure == nil || in.Res.Failure.Code != sdk.FailNotFoundAtProvider {
			proof.Check = registry.CheckStatusLookup
			e.prove(ctx, tx, p.Scope(), proof)
		}
	case sdk.SourceSyncResponse:
	default:
		return
	}
	if in.Res.State == sdk.AttemptSucceeded {
		proof.Check = registry.CheckPayment
		e.prove(ctx, tx, p.Scope(), proof)
	}
}

// proveRefund records that the provider took a refund PayMesh sent.
func (e *Engine) proveRefund(ctx context.Context, tx db.Tx, p *Payment, r *Refund, source sdk.ObservationSource) {
	if r.Origin == "provider_auto" || source == sdk.SourceManual || source == sdk.SourceReconciliation ||
		(r.Status != sdk.RefundProcessing && r.Status != sdk.RefundSucceeded) {
		return
	}
	e.prove(ctx, tx, p.Scope(), Proof{ConnectionID: r.ConnectionID, Check: registry.CheckRefund, PaymentID: p.ID, RefundID: r.ID, StartedAt: r.CreatedAt})
}
