package payments

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Cancellation reasons (04 §4.3.7).
var cancelReasons = map[string]bool{"": true, "requested_by_customer": true, "duplicate": true, "fraudulent": true, "abandoned": true}

// modification is a capture / void / cancel_pending prepared in a transaction.
type modification struct {
	op      *Operation
	conn    *registry.Conn
	ref     sdk.PaymentRef
	attempt string
	amount  int64
	final   bool
	// mode is modeExpiry when the expiry job asked the provider to close a pending order:
	// a refused or uncertain cancel then waits for the grace period instead of cancelling.
	mode string
	// uncertain: an earlier send of the operation may have reached the provider.
	uncertain bool
}

// payload of capture operations (encrypted at rest with the other operation payloads).
type capturePayload struct {
	Amount int64  `json:"amount"`
	Final  bool   `json:"final"`
	Mode   string `json:"mode,omitempty"` // of a cancel
}

// Capture captures an authorized payment (04 §4.3.6, 08 §8.2). Captures never fail over.
func (e *Engine) Capture(ctx context.Context, s db.Scope, id string, amount *int64, final bool) (*Object, error) {
	var m *modification
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		if p.Status != sm.PaymentAuthorized {
			return apierr.Transition("payment %s is %s; only authorized payments can be captured", id, p.Status)
		}
		a, err := loadAttempt(ctx, tx, s, p.CurrentAttemptID)
		if err != nil {
			return err
		}
		if op, err := latestOp(ctx, tx, s, a.ID, opCapture, opVoid); err != nil {
			return err
		} else if op != nil && (op.Status == opPending || op.open() && (op.SentAt == nil || e.now().Sub(*op.SentAt) < modificationStale)) {
			return apierr.New("idempotency_request_in_progress", "a capture or void of this payment is already in progress")
		}
		conn, err := e.Registry.Get(ctx, s, a.ConnectionID)
		if err != nil {
			return err
		}
		if err := moneyMovementAllowed(conn); err != nil {
			return err
		}
		caps, err := e.Registry.Capabilities(ctx, conn)
		if err != nil {
			return apierr.New("provider_unavailable", "connection capabilities unavailable").Wrap(err)
		}
		if !caps.Payment.ManualCapture {
			return apierr.New("capability_not_supported", "connection %s does not support manual capture", conn.ID)
		}
		amt := p.AmountCapturable
		if amount != nil {
			amt = *amount
		}
		if amt <= 0 || amt > p.AmountCapturable {
			return apierr.Param("amount_invalid", "amount", "amount must be between 1 and the capturable amount %d", p.AmountCapturable)
		}
		if amt < p.AmountCapturable && !caps.Payment.PartialCapture {
			return apierr.Param("capability_not_supported", "amount", "connection %s does not support partial capture", conn.ID)
		}
		if p.AmountCaptured > 0 && !caps.Payment.MultipleCapture {
			return apierr.New("capability_not_supported", "connection %s does not support multiple captures", conn.ID)
		}
		if amount == nil || !caps.Payment.MultipleCapture {
			final = true
		}
		pl, _ := json.Marshal(capturePayload{Amount: amt, Final: final})
		m, err = e.startModification(ctx, tx, p, a, conn, opCapture, caps.Idempotency.Capture, caps.Idempotency.KeyMaxLen, pl)
		if m != nil {
			m.amount, m.final = amt, final
		}
		return err
	})
	if err != nil {
		return nil, notFound(err, id)
	}
	if err := e.runModification(ctx, s, id, m, 0); err != nil {
		return nil, err
	}
	return e.Get(ctx, s, id, Expand{})
}

func notFound(err error, id string) error {
	if errors.Is(err, ErrNotFound) {
		return apierr.Missing("payment", id)
	}
	return err
}

// startModification writes the operation as sent (committed before the provider call:
// REQ-OP-001; sent_at before the write).
func (e *Engine) startModification(ctx context.Context, tx db.Tx, p *Payment, a *Attempt, conn *registry.Conn, kind string,
	idem sdk.IdempotencyStrength, keyMax int, payload []byte) (*modification, error) {
	// The payload is encrypted after insert: its AAD binds it to the operation id.
	op, err := insertOp(ctx, tx, p.Scope(), kind, a.ID, p.ID, conn.ID, idem, keyMax, requestHash(kind, a.ProviderReference, string(payload)), nil)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		b, err := e.Vault.EncryptField(ctx, tx, p.Scope(), "operations", op.ID, "payload_enc", payload)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE operations SET payload_enc=$2 WHERE id=$1 AND tenant_id=$3`, op.ID, b, op.TenantID); err != nil {
			return nil, err
		}
		op.PayloadEnc = b
	}
	if err := markSent(ctx, tx, op, e.now()); err != nil {
		return nil, err
	}
	m := &modification{op: op, conn: conn, ref: paymentRef(a), attempt: a.ID}
	return m, mandateOf(ctx, tx, a, &m.ref)
}

// runModification calls the provider for a capture / void / cancel_pending and applies the
// result. Provably-unprocessed failures are retried on the same connection by the worker
// (REQ-RFD-010); uncertain outcomes are resolved by status inquiry.
func (e *Engine) runModification(ctx context.Context, s db.Scope, paymentID string, m *modification, retries int) error {
	if m == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	deadline := 10 * time.Second
	if mf := m.conn.Adapter.Manifest; mf != nil {
		deadline = mf.Deadline(m.op.Kind, deadline)
	}
	sctx, call := startAdapterCall(ctx, m.conn, m.op.Kind, tracing.String(tracing.AttrPaymentID, paymentID))
	cctx, cancel := context.WithTimeout(sctx, deadline)
	sc := e.Registry.SDKConn(m.conn)
	var obs sdk.PaymentObservation
	var callErr error
	switch m.op.Kind {
	case opCapture:
		cp, ok := sdk.Optional[sdk.Capturer](m.conn.Adapter.Provider)
		if !ok {
			callErr = &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo}
			break
		}
		obs, callErr = cp.Capture(cctx, sc, sdk.CaptureRequest{OperationID: m.op.ID, IdempotencyKey: m.op.IdempotencyKey, Payment: m.ref,
			Amount: sdk.Money{Amount: m.amount, Currency: m.ref.Amount.Currency}, Final: m.final, Deadline: time.Now().Add(deadline)})
	case opVoid:
		vp, ok := sdk.Optional[sdk.Voider](m.conn.Adapter.Provider)
		if !ok {
			callErr = &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo}
			break
		}
		obs, callErr = vp.Void(cctx, sc, sdk.VoidRequest{OperationID: m.op.ID, IdempotencyKey: m.op.IdempotencyKey, Payment: m.ref,
			Deadline: time.Now().Add(deadline)})
	case opCancelPending:
		cp, ok := sdk.Optional[sdk.Canceller](m.conn.Adapter.Provider)
		if !ok {
			callErr = &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo}
			break
		}
		obs, callErr = cp.CancelPending(cctx, sc, m.ref)
	}
	cancel()
	call.end(callErr)
	if obs.Source == "" {
		obs.Source = sdk.SourceSyncResponse
	}
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return err
	}
	// result is the error reported to the caller after the outcome is committed (an error
	// returned from the transaction would roll the operation record back).
	var result error
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, paymentID, true)
		if err != nil {
			return err
		}
		op, err := loadOp(ctx, tx, s, m.op.ID)
		if err != nil {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		a := find(atts, m.attempt)
		mode := m.mode
		if mode == "" && (m.op.Kind == opVoid || m.op.Kind == opCancelPending) {
			mode = modeCancel
		}
		// local cancels a payment awaiting the customer when the provider would not (or could
		// not) cancel its order; under expiry the grace period decides instead.
		local := func() error {
			if mode == modeExpiry {
				return nil
			}
			if p.Status == sm.PaymentProcessing {
				result = apierr.Transition("the customer is paying payment %s right now; it was not cancelled", p.ID)
				return nil
			}
			return e.cancelLocally(ctx, tx, p)
		}
		if callErr == nil {
			if m.op.Kind == opCapture && obs.AmountCaptured == 0 && obs.State == sdk.AttemptSucceeded {
				obs.AmountCaptured = m.amount + p.AmountCaptured
			}
			switch obs.State {
			case sdk.AttemptProcessing:
				if op.Status != opSent {
					return nil // the provider's webhook settled it before this response was stored
				}
				// Asynchronous modification (e.g. Adyen): the attempt keeps its state; the
				// result arrives by webhook or inquiry (IMPLEMENTATION_NOTES §7.2).
				t := e.now().Add(time.Minute)
				a.NextStatusCheckAt = &t
				if err := saveAttempt(ctx, tx, a); err != nil {
					return err
				}
				return finishOp(ctx, tx, op, opSent, sdk.ReachYes, "", opResult{State: "processing"}, e.now())
			case sdk.AttemptFailed:
				if err := finishOp(ctx, tx, op, opFailed, sdk.ReachYes, "", opResult{State: "failed"}, e.now()); err != nil {
					return err
				}
				if m.op.Kind == opCapture {
					c := newChange(p)
					c.event(sm.EvPaymentCaptureFailed, map[string]any{"failure_code": failureCodeOf(obs.Failure)})
					return e.commit(ctx, tx, c)
				}
				if m.op.Kind == opCancelPending {
					// The provider would not cancel: cancel locally and keep listening (P13 + late success).
					return local()
				}
				result = apierr.Transition("the provider rejected the void")
				return e.voidFailed(ctx, tx, p, a)
			case sdk.AttemptAuthorized:
				if m.op.Kind == opCapture && obs.AmountCaptured > 0 { // partial capture on a multi-capture authorization
					c := newChange(p)
					p.AmountCaptured += m.amount
					p.AmountCapturable -= m.amount
					if err := finishOp(ctx, tx, op, opSucceeded, sdk.ReachYes, "", opResult{State: "authorized"}, e.now()); err != nil {
						return err
					}
					return e.commit(ctx, tx, c)
				}
			}
			if err := finishOp(ctx, tx, op, opSucceeded, sdk.ReachYes, "", opResult{State: string(obs.State)}, e.now()); err != nil {
				return err
			}
			if m.op.Kind == opCancelPending && (obs.State == sdk.AttemptRequiresAction) {
				return local()
			}
			_, err := e.apply(ctx, tx, t, p, atts, a, applyInput{Obs: obs, Res: failover.Result{State: obs.State, Failure: obs.Failure, Reach: sdk.ReachYes},
				Source: sdk.SourceSyncResponse, Mode: mode})
			return err
		}
		ae := sdk.AsAdapterError(callErr)
		if ae.Class == sdk.ErrUnsupported {
			if err := finishOp(ctx, tx, op, opFailed, sdk.ReachNo, errString(callErr), nil, e.now()); err != nil {
				return err
			}
			if m.op.Kind == opCancelPending {
				return local()
			}
			result = apierr.New("capability_not_supported", "the connection does not support %s", m.op.Kind)
			if m.op.Kind == opVoid {
				return e.voidFailed(ctx, tx, p, a)
			}
			return nil
		}
		res := failover.Result{State: sdk.AttemptUnknown, Reach: sdk.ReachMaybe, Err: ae}
		if ae.Definitive() {
			res = failover.Result{State: sdk.AttemptFailed, Reach: ae.ReachedProvider, Err: ae, Failure: definitive(ae)}
		}
		if m.uncertain {
			res = failover.AfterUncertainSend(res)
		}
		caps, _ := e.Registry.Capabilities(ctx, m.conn)
		d := failover.Decide(failover.Input{Operation: failover.Operation(m.op.Kind), Result: res,
			Idempotency: caps.Idempotency.For(m.op.Kind), SameOpRetries: retries, PreSendRetries: op.Attempts - 1})
		switch d.Outcome {
		case failover.RetrySameConnection, failover.RetrySameOperation:
			if err := finishOp(ctx, tx, op, opPending, res.Reach, errString(callErr), nil, e.now()); err != nil {
				return err
			}
			if m.op.Kind == opCancelPending { // never block the merchant on a cancel retry
				if err := local(); err != nil {
					return err
				}
			}
			return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobModificationSend, TenantID: s.TenantID, Environment: s.Environment,
				Payload: map[string]string{"operation_id": op.ID}, RunAt: e.now().Add(d.Backoff), UniqueKey: "modification:" + op.ID})
		case failover.NoFailover:
			if err := finishOp(ctx, tx, op, opFailed, res.Reach, errString(callErr), nil, e.now()); err != nil {
				return err
			}
			switch m.op.Kind {
			case opCapture:
				c := newChange(p)
				c.event(sm.EvPaymentCaptureFailed, map[string]any{"failure_code": failureCodeOf(res.Failure)})
				return e.commit(ctx, tx, c)
			case opCancelPending:
				return local()
			}
			// A refused void can mean that the money was captured: ask.
			result = apierr.Transition("the provider rejected the void")
			t := e.now().Add(5 * time.Second)
			a.NextStatusCheckAt, a.StatusCheckCount = &t, 0
			if err := saveAttempt(ctx, tx, a); err != nil {
				return err
			}
			return e.voidFailed(ctx, tx, p, a)
		default: // unknown: resolve by inquiry; the payment keeps its state
			if err := finishOp(ctx, tx, op, opUnknown, sdk.ReachMaybe, errString(callErr), nil, e.now()); err != nil {
				return err
			}
			t := e.now().Add(5 * time.Second)
			a.NextStatusCheckAt, a.StatusCheckCount = &t, 0
			if err := saveAttempt(ctx, tx, a); err != nil {
				return err
			}
			if m.op.Kind == opCancelPending {
				return local()
			}
			return nil
		}
	})
	if err != nil {
		return err
	}
	return result
}

func failureCodeOf(f *sdk.Failure) string {
	if f == nil {
		return string(sdk.FailUnknown)
	}
	return string(f.Code)
}

// cancelLocally cancels a payment awaiting the customer without provider confirmation; a
// later verified success becomes a late success (P25) with an alert (04 §4.3.7).
func (e *Engine) cancelLocally(ctx context.Context, tx db.Tx, p *Payment) error {
	if p.Status.Terminal() {
		return nil
	}
	c := newChange(p)
	p.NextAction = nil
	if err := c.move(sm.PaymentCancelled, sm.PaymentGuard{}); err != nil {
		return err
	}
	return e.commit(ctx, tx, c)
}

// Cancel cancels a payment (04 §4.3.7): locally for created/requires_review, provider order
// cancellation for requires_customer_action, void for authorized. Never from succeeded.
func (e *Engine) Cancel(ctx context.Context, s db.Scope, id, reason string) (*Object, error) {
	if !cancelReasons[reason] {
		return nil, apierr.Invalid("reason", "reason must be requested_by_customer, duplicate, fraudulent or abandoned")
	}
	var m *modification
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		p.CancellationReason = reason
		switch p.Status {
		case sm.PaymentCreated, sm.PaymentRequiresReview:
			// Spec conflict: 04 §4.3.7 allows cancel from created/requires_review but the 03 §3.6.1
			// table has no such edge. No provider is involved yet, so the engine applies it
			// directly (IMPLEMENTATION_NOTES §10).
			atts, err := loadAttempts(ctx, tx, s, p.ID)
			if err != nil {
				return err
			}
			for _, a := range atts {
				if !sm.AttemptTerminal(a.Status) {
					return apierr.Transition("an attempt of payment %s is in flight", id)
				}
			}
			c := newChange(p)
			p.Status, p.NextAction = sm.PaymentCancelled, nil
			c.events = append(c.events, sm.EvPaymentCancelled)
			return e.commit(ctx, tx, c)
		case sm.PaymentRequiresCustomerAction:
			a, err := loadAttempt(ctx, tx, s, p.CurrentAttemptID)
			if err != nil {
				return err
			}
			conn, err := e.Registry.Get(ctx, s, a.ConnectionID)
			if err != nil {
				return err
			}
			caps, _ := e.Registry.Capabilities(ctx, conn)
			if a.ReachedProvider == sdk.ReachNo || !caps.Payment.CancelPending || conn.Adapter == nil {
				return e.cancelLocally(ctx, tx, p)
			}
			if err := savePayment(ctx, tx, p); err != nil {
				return err
			}
			m, err = e.startModification(ctx, tx, p, a, conn, opCancelPending, sdk.IdempotencyNone, 0, nil)
			return err
		case sm.PaymentAuthorized:
			a, err := loadAttempt(ctx, tx, s, p.CurrentAttemptID)
			if err != nil {
				return err
			}
			conn, err := e.Registry.Get(ctx, s, a.ConnectionID)
			if err != nil {
				return err
			}
			caps, _ := e.Registry.Capabilities(ctx, conn)
			if !caps.Payment.Void || conn.Adapter == nil {
				return apierr.New("capability_not_supported", "connection %s does not support voiding authorizations", conn.ID)
			}
			if err := savePayment(ctx, tx, p); err != nil {
				return err
			}
			m, err = e.startModification(ctx, tx, p, a, conn, opVoid, caps.Idempotency.Void, caps.Idempotency.KeyMaxLen, nil)
			return err
		case sm.PaymentSucceeded:
			return apierr.Transition("succeeded payments cannot be cancelled; create a refund")
		default:
			return apierr.Transition("payment %s cannot be cancelled in status %s", id, p.Status)
		}
	})
	if err != nil {
		return nil, notFound(err, id)
	}
	if err := e.runModification(ctx, s, id, m, 0); err != nil {
		return nil, err
	}
	return e.Get(ctx, s, id, Expand{})
}

// RetryModification resends a capture/void/cancel operation on the same connection with the
// same key (job handler, REQ-RFD-010).
func (e *Engine) RetryModification(ctx context.Context, s db.Scope, opID string) error {
	var m *modification
	var paymentID string
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		op, err := loadOp(ctx, tx, s, opID)
		if err != nil {
			return err
		}
		if op.Status != opPending {
			return nil
		}
		p, err := loadPayment(ctx, tx, s, op.PaymentID, true)
		if err != nil {
			return err
		}
		a, err := loadAttempt(ctx, tx, s, op.TargetID)
		if err != nil {
			return err
		}
		if op.Kind == opCapture && p.Status != sm.PaymentAuthorized || op.Kind == opVoid && a.Status != sdk.AttemptAuthorized {
			return finishOp(ctx, tx, op, opFailed, op.Reached, "payment no longer authorized", nil, e.now())
		}
		conn, err := e.Registry.Get(ctx, s, op.ConnectionID)
		if err != nil {
			return err
		}
		m = &modification{op: op, conn: conn, ref: paymentRef(a), attempt: a.ID, final: true}
		if err := mandateOf(ctx, tx, a, &m.ref); err != nil {
			return err
		}
		if op.PayloadEnc != nil {
			b, err := e.Vault.DecryptField(ctx, tx, s, "operations", op.ID, "payload_enc", op.PayloadEnc)
			if err != nil {
				return err
			}
			var cp capturePayload
			if json.Unmarshal(b, &cp) == nil {
				m.amount, m.final, m.mode = cp.Amount, cp.Final, cp.Mode
			}
		}
		paymentID = p.ID
		m.uncertain = op.uncertain()
		return markSent(ctx, tx, op, e.now())
	})
	if err != nil || m == nil {
		return err
	}
	err = e.runModification(ctx, s, paymentID, m, m.op.Attempts-1)
	var refused *apierr.Error
	if errors.As(err, &refused) && refused.Status() < 500 {
		return nil // the provider's answer is stored; sending it again changes nothing
	}
	return err
}

// Review applies a merchant review decision (04 §4.3.9).
func (e *Engine) Review(ctx context.Context, s db.Scope, id, decision string) (*Object, error) {
	if decision != "approve" && decision != "reject" {
		return nil, apierr.Invalid("decision", "decision must be approve or reject")
	}
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return nil, err
	}
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		if p.Status != sm.PaymentRequiresReview {
			return apierr.Transition("payment %s is not awaiting review", id)
		}
		if decision == "reject" {
			c := newChange(p)
			p.FailureCode, p.FailureMessage = string(sdk.FailRiskBlocked), "rejected in risk review"
			if err := c.move(sm.PaymentFailed, sm.PaymentGuard{}); err != nil {
				return err
			}
			return e.commit(ctx, tx, c)
		}
		return nil
	})
	if err != nil {
		return nil, notFound(err, id)
	}
	if decision == "approve" {
		if err := e.routeAndSend(ctx, s, id, t, nil, true); err != nil {
			return nil, err
		}
	}
	return e.Get(ctx, s, id, Expand{})
}

// syncLimiter allows one sync per payment per 10 s (04 §4.3.8).
type syncLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var limiter = &syncLimiter{last: map[string]time.Time{}}

func (l *syncLimiter) allow(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, ok := l.last[id]; ok && now.Sub(t) < 10*time.Second {
		return false
	}
	if len(l.last) > 100000 {
		l.last = map[string]time.Time{}
	}
	l.last[id] = now
	return true
}

// Sync forces a status inquiry for the payment's active or unknown attempts.
func (e *Engine) Sync(ctx context.Context, s db.Scope, id string) (*Object, error) {
	if !limiter.allow(s.TenantID+"|"+id, e.now()) {
		err := apierr.New("rate_limited", "a payment can be synced at most once every 10 seconds")
		err.RetryAfter = 10
		return nil, err
	}
	var targets []string
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, false)
		if err != nil {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		for _, a := range atts {
			if a.ID == p.CurrentAttemptID || uncertain(a.Status) {
				if a.Status != sdk.AttemptInitialized {
					targets = append(targets, a.ID)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, notFound(err, id)
	}
	for _, a := range targets {
		if err := e.Inquire(ctx, s, a, ""); err != nil && !errors.Is(err, errNoInfo) {
			e.Log.Warn("sync inquiry failed", "attempt_id", a, "error", err)
		}
	}
	return e.Get(ctx, s, id, Expand{})
}
