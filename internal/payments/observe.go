package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/registry"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tracing"
)

// ErrUnmatched is returned when a verified provider observation matches no PayMesh object.
// The inbound webhook worker retries such observations a bounded number of times: the
// object may not be committed yet, or the provider may have sent an event about an object
// created outside PayMesh.
var ErrUnmatched = errors.New("observation matches no PayMesh object")

// srcRecovery marks observations synthesized by crash recovery (never a provider fact).
const srcRecovery = sdk.ObservationSource("recovery")

// enqueueDispatch schedules the send of a failover attempt decided off the request path.
func enqueueDispatch(ctx context.Context, tx db.Tx, s db.Scope, attemptID string) error {
	if attemptID == "" {
		return nil
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobAttemptDispatch, TenantID: s.TenantID, Environment: s.Environment,
		Payload: dispatchJob{AttemptID: attemptID}, UniqueKey: "attempt.dispatch:" + attemptID})
}

// Inquire asks the provider for an attempt's status and applies the answer (06 §6.9.4).
// mode is "" or modeExpiry; after the payment's expiry the expiry semantics apply anyway.
// It returns errNoInfo when the provider gave no usable answer.
func (e *Engine) Inquire(ctx context.Context, s db.Scope, attemptID, mode string) error {
	ctx = context.WithoutCancel(ctx)
	var ref sdk.PaymentRef
	var connID string
	skip := false
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		a, err := loadAttempt(ctx, tx, s, attemptID)
		if err != nil {
			return err
		}
		if a.Status == sdk.AttemptInitialized {
			skip = true // not sent yet: the send path (or recovery) owns it
			return nil
		}
		ref, connID = paymentRef(a), a.ConnectionID
		return mandateOf(ctx, tx, a, &ref)
	})
	if err != nil || skip {
		return err
	}
	conn, err := e.Registry.Get(ctx, s, connID)
	if err != nil {
		return err
	}
	if conn.Adapter == nil {
		return errNoInfo
	}
	caps, _ := e.Registry.Capabilities(ctx, conn)
	deadline := e.InquiryDeadline
	if m := conn.Adapter.Manifest; m != nil {
		deadline = m.Deadline("get_payment", deadline)
	}
	sctx, call := startAdapterCall(ctx, conn, "get_payment", tracing.String(tracing.AttrAttemptID, attemptID))
	cctx, cancel := context.WithTimeout(sctx, deadline)
	obs, callErr := conn.Adapter.Provider.GetPayment(cctx, e.Registry.SDKConn(conn), ref)
	cancel()
	call.end(callErr)
	if callErr != nil && sdk.AsAdapterError(callErr).Class == sdk.ErrNotFound {
		callErr, obs = nil, sdk.PaymentObservation{NotFound: true}
	}
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return err
	}
	var result error
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		a, err := loadAttempt(ctx, tx, s, attemptID)
		if err != nil {
			return err
		}
		p, err := loadPayment(ctx, tx, s, a.PaymentID, true)
		if err != nil {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		a = find(atts, attemptID)
		if a == nil || a.Status == sdk.AttemptInitialized {
			return nil
		}
		now := e.now()
		a.StatusCheckCount++
		if callErr != nil {
			e.Log.Warn("status inquiry failed", "attempt_id", a.ID, "error_class", errClass(callErr))
			scheduleCheck(a, now, false)
			if err := e.askAboutModification(ctx, tx, p, a, false); err != nil {
				return err
			}
			result = errNoInfo
			return saveAttempt(ctx, tx, a)
		}
		if obs.NotFound {
			// A not-found answer is evidence only when the provider can look the payment up by
			// our reference, or we know its id (05 StatusCaps; 06 §6.9.4).
			trustable := caps.Status.ByProviderReference || a.ProviderPaymentID != "" || a.ProviderOrderID != ""
			if !uncertain(a.Status) || !trustable {
				scheduleCheck(a, now, false)
				result = errNoInfo
				return saveAttempt(ctx, tx, a)
			}
			a.NotFoundCount++
			if a.FirstNotFoundAt == nil {
				a.FirstNotFoundAt = &now
			}
			sent := a.CreatedAt
			if a.RequestSentAt != nil {
				sent = *a.RequestSentAt
			}
			if !failover.NotFoundTrusted(sent, now, caps.Status.VisibilityDelay, a.NotFoundCount, *a.FirstNotFoundAt) {
				scheduleCheck(a, now, false)
				if next := now.Add(30 * time.Second); a.NextStatusCheckAt == nil || a.NextStatusCheckAt.After(next) {
					a.NextStatusCheckAt = &next // the confirming second check
				}
				return saveAttempt(ctx, tx, a)
			}
			f := sdk.NewFailure(sdk.FailNotFoundAtProvider, "", "the provider has no record of this payment")
			obs = sdk.PaymentObservation{State: sdk.AttemptFailed, Failure: f, Source: sdk.SourceStatusInquiry, ObservedAt: now}
		} else {
			a.NotFoundCount, a.FirstNotFoundAt = 0, nil
		}
		if obs.State == "" {
			scheduleCheck(a, now, false)
			result = errNoInfo
			return saveAttempt(ctx, tx, a)
		}
		obs.Source = sdk.SourceStatusInquiry
		if mode == "" && !p.Status.Terminal() && p.Status != sm.PaymentAuthorized && now.After(p.ExpiresAt) {
			mode = modeExpiry
		}
		if obs.State == a.Status {
			scheduleCheck(a, now, false)
			if err := e.askAboutModification(ctx, tx, p, a, true); err != nil {
				return err
			}
		}
		out, err := e.apply(ctx, tx, t, p, atts, a, applyInput{Obs: obs, Res: failover.Classify(obs, nil),
			Source: sdk.SourceStatusInquiry, Mode: mode})
		if err != nil {
			return err
		}
		// apply saves the attempt only when it changed: persist the inquiry bookkeeping.
		if err := saveAttempt(ctx, tx, a); err != nil {
			return err
		}
		return enqueueDispatch(ctx, tx, s, out.NewAttempt)
	})
	if err != nil {
		return err
	}
	return result
}

// ApplyObservation applies one verified, parsed provider webhook observation received on
// connection conn (07 §7.1). Dispute observations are handled by the disputes service.
func (e *Engine) ApplyObservation(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	if o.Ignored {
		return nil
	}
	switch o.Kind {
	case sdk.ObsPayment:
		return e.observePayment(ctx, conn, o)
	case sdk.ObsRefund:
		return e.observeRefund(ctx, conn, o)
	case sdk.ObsMandate:
		return e.observeMandate(ctx, conn, o)
	}
	return fmt.Errorf("payments: unsupported observation kind %q", o.Kind)
}

func (e *Engine) observePayment(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	if o.Payment == nil {
		return fmt.Errorf("payments: payment observation without payload")
	}
	obs := *o.Payment
	if obs.Source == "" {
		obs.Source = sdk.SourceWebhook
	}
	var ref sdk.PaymentRef
	if o.PaymentRef != nil {
		ref = *o.PaymentRef
	}
	if ref.ProviderPaymentID == "" {
		ref.ProviderPaymentID = obs.ProviderPaymentID
	}
	if ref.ProviderOrderID == "" {
		ref.ProviderOrderID = obs.ProviderOrderID
	}
	s := conn.Scope()
	var matches []string
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		matches, err = matchAttempts(ctx, tx, s, conn.ID, ref)
		return err
	})
	if err != nil {
		return err
	}
	switch len(matches) {
	case 0:
		return ErrUnmatched
	case 1:
	default:
		// Conflicting identifiers: never guess. Ask the provider about each candidate.
		e.Log.Warn("webhook matches several attempts; resolving by inquiry", "connection_id", conn.ID, "attempts", matches)
		return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
			for _, id := range matches {
				if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobAttemptInquire, TenantID: s.TenantID, Environment: s.Environment,
					Payload: map[string]string{"attempt_id": id}, UniqueKey: "attempt.inquire:" + id}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	attemptID := matches[0]
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return err
	}
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		a, err := loadAttempt(ctx, tx, s, attemptID)
		if err != nil {
			return err
		}
		p, err := loadPayment(ctx, tx, s, a.PaymentID, true)
		if err != nil {
			return err
		}
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		a = find(atts, attemptID)
		if a.ProviderPaymentID != "" && obs.ProviderPaymentID != "" && a.ProviderPaymentID != obs.ProviderPaymentID {
			e.Log.Info("provider payment id changed for attempt (retry on the same provider order)", "attempt_id", a.ID)
		}
		if a.Status == sdk.AttemptInitialized {
			// The request is being written right now; the event is about it. Let the send path
			// own the attempt and retry the event shortly.
			return &jobs.RetryAfter{After: 5 * time.Second, Reason: "attempt not sent yet"}
		}
		out, err := e.apply(ctx, tx, t, p, atts, a, applyInput{Obs: obs, Res: failover.Classify(obs, nil), Source: obs.Source, Paid: ref.Amount})
		if err != nil {
			return err
		}
		return enqueueDispatch(ctx, tx, s, out.NewAttempt)
	})
}

// AttemptsByReference selects the id and tenant_id of the attempts of connection $1 that match the
// attempt id $2, our reference $3, the provider's payment id $4 or its order id $5; empty
// parameters match nothing. It looks each one up in its own index. The sub-select hides the
// connection from the planner, which takes a connection that is newer than its statistics for an
// empty one, and would then read all of the connection's attempts for every provider event.
const AttemptsByReference = `SELECT id, tenant_id FROM payment_attempts WHERE id=$2 AND connection_id=(SELECT $1::text)
	UNION SELECT id, tenant_id FROM payment_attempts WHERE connection_id=(SELECT $1::text) AND provider_reference=$3 AND $3 <> ''
	UNION SELECT id, tenant_id FROM payment_attempts WHERE connection_id=(SELECT $1::text) AND provider_payment_id=$4 AND $4 <> ''
	UNION SELECT id, tenant_id FROM payment_attempts WHERE connection_id=(SELECT $1::text) AND provider_order_id=$5 AND $5 <> ''`

// matchAttempts finds the attempts a provider reference set identifies on one connection.
func matchAttempts(ctx context.Context, tx db.Tx, s db.Scope, connID string, ref sdk.PaymentRef) ([]string, error) {
	if ref.AttemptID == "" && ref.ProviderReference == "" && ref.ProviderPaymentID == "" && ref.ProviderOrderID == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM (`+AttemptsByReference+`) a WHERE tenant_id=$6 LIMIT 5`, connID, ref.AttemptID, ref.ProviderReference, ref.ProviderPaymentID,
		ref.ProviderOrderID, s.TenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (e *Engine) observeRefund(ctx context.Context, conn *registry.Conn, o sdk.Observation) error {
	if o.Refund == nil {
		return fmt.Errorf("payments: refund observation without payload")
	}
	obs := *o.Refund
	if obs.Source == "" {
		obs.Source = sdk.SourceWebhook
	}
	var ref sdk.RefundRef
	if o.RefundRef != nil {
		ref = *o.RefundRef
	}
	if ref.ProviderRefundID == "" {
		ref.ProviderRefundID = obs.ProviderRefundID
	}
	s := conn.Scope()
	var refundID string
	var attempts []string
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id FROM ( -- as AttemptsByReference
				SELECT id, tenant_id, created_at FROM refunds WHERE id=$2 AND connection_id=(SELECT $1::text)
				UNION ALL SELECT id, tenant_id, created_at FROM refunds WHERE connection_id=(SELECT $1::text) AND provider_reference=$3 AND $3 <> ''
				UNION ALL SELECT id, tenant_id, created_at FROM refunds WHERE connection_id=(SELECT $1::text) AND provider_refund_id=$4 AND $4 <> ''
			) r WHERE tenant_id=$5 ORDER BY created_at LIMIT 1`,
			conn.ID, ref.RefundID, ref.ProviderReference, ref.ProviderRefundID, s.TenantID).Scan(&refundID)
		if err != nil && !errors.Is(db.NotFound(err), db.ErrNotFound) {
			return err
		}
		if refundID == "" {
			attempts, err = matchAttempts(ctx, tx, s, conn.ID, ref.Payment)
		}
		return err
	})
	if err != nil {
		return err
	}
	if refundID != "" {
		return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
			r, err := loadRefund(ctx, tx, s, refundID)
			if err != nil {
				return err
			}
			p, err := loadPayment(ctx, tx, s, r.PaymentID, true)
			if err != nil {
				return err
			}
			if r, err = loadRefund(ctx, tx, s, refundID); err != nil {
				return err
			}
			return e.applyRefund(ctx, tx, p, r, obs)
		})
	}
	if len(attempts) != 1 || obs.ProviderRefundID == "" {
		return ErrUnmatched
	}
	// A refund PayMesh did not request: the provider refunded on its own (e.g. a UPI late
	// success auto-refunded) or someone refunded in the provider dashboard. Record it so
	// amounts stay true (08 §8.1.2).
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		a, err := loadAttempt(ctx, tx, s, attempts[0])
		if err != nil {
			return err
		}
		p, err := loadPayment(ctx, tx, s, a.PaymentID, true)
		if err != nil {
			return err
		}
		if a, err = loadAttempt(ctx, tx, s, attempts[0]); err != nil {
			return err
		}
		if a.Status != sdk.AttemptSucceeded {
			if !obs.ObservedAt.IsZero() && e.now().Sub(obs.ObservedAt) > 6*time.Hour {
				return ErrUnmatched // it was never captured: the provider calls a released authorization a refund
			}
			// The capture itself is not known yet: learn it first, then retry this event.
			if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobAttemptInquire, TenantID: s.TenantID, Environment: s.Environment,
				Payload: map[string]string{"attempt_id": a.ID}, UniqueKey: "attempt.inquire:" + a.ID}); err != nil {
				return err
			}
			return &jobs.RetryAfter{After: 30 * time.Second, Reason: "refund for a capture not yet observed"}
		}
		amount := obs.Amount.Amount
		if amount <= 0 {
			amount = a.AmountCaptured
		}
		r := &Refund{ID: ids.New(ids.Refund), TenantID: p.TenantID, Environment: p.Environment, PaymentID: p.ID, AttemptID: a.ID,
			ConnectionID: conn.ID, Amount: amount, Currency: a.Currency, Status: sdk.RefundPending, Reason: "other",
			ProviderReference: "ext_" + obs.ProviderRefundID, Origin: "provider_auto", SpeedRequested: "normal", CreatedAt: e.now()}
		if id := ref.Payment.ProviderPaymentID; slices.Contains(a.DuplicateIDs, id) {
			r.DuplicatePaymentID = id // money of the duplicate charge, not of the payment
		}
		if _, err := tx.Exec(ctx, `INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status,
			reason, provider_reference, provider_refund_id, speed_requested, origin, metadata, provider_payment_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'pending',$9,$10,$11,'normal','provider_auto','{}',NULLIF($12,''))`,
			r.ID, r.TenantID, r.Environment, r.PaymentID, r.AttemptID, r.ConnectionID, r.Amount, r.Currency, r.Reason,
			r.ProviderReference, obs.ProviderRefundID, r.DuplicatePaymentID); err != nil {
			if db.IsUniqueViolation(err) {
				return nil // recorded concurrently by a duplicate delivery
			}
			return err
		}
		r.Version = 1
		if !a.DuplicateCapture && r.DuplicatePaymentID == "" {
			p.AmountRefundPending += amount
			if err := savePayment(ctx, tx, p); err != nil {
				if db.IsCheckViolation(err) {
					return &jobs.Permanent{Err: fmt.Errorf("provider refund %s exceeds the refundable amount of payment %s", obs.ProviderRefundID, p.ID)}
				}
				return err
			}
		}
		e.Log.Warn("provider-originated refund recorded", "payment_id", p.ID, "refund_id", r.ID, "amount", amount)
		if err := e.emitRefund(ctx, tx, r, sm.EvRefundCreated); err != nil {
			return err
		}
		countRefundCreated(tx, r)
		if obs.State == "" || obs.State == sdk.RefundPending {
			obs.State = sdk.RefundProcessing
		}
		return e.applyRefund(ctx, tx, p, r, obs)
	})
}

// Return handles the customer's return from a provider redirect (GET /checkout/return/{attempt}). It
// asks the provider for the latest status and returns where to send the browser. The status
// in the URL is a non-authoritative hint: merchants must confirm server-side (REQ-API-007).
//
// The URL needs no credential, so the provider is asked only while the outcome is open (neither
// the attempt nor the payment is final) and at most once per payment per 10 s per instance
// (the Sync limiter, under its own key); other landings answer from PayMesh's state.
func (e *Engine) Return(ctx context.Context, attemptID, rt string) (string, error) {
	var s db.Scope
	var paymentID string
	var attemptStatus sdk.AttemptState
	var paymentStatus sm.PaymentStatus
	err := e.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT a.tenant_id, a.environment, a.payment_id, a.status, p.status
			FROM payment_attempts a JOIN payments p ON p.id = a.payment_id AND p.tenant_id = a.tenant_id WHERE a.id=$1`, attemptID).
			Scan(&s.TenantID, &s.Environment, &paymentID, &attemptStatus, &paymentStatus)
	})
	if err != nil {
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	if !sm.AttemptTerminal(attemptStatus) && !paymentStatus.Terminal() &&
		limiter.allow("return|"+s.TenantID+"|"+paymentID, e.now()) {
		if err := e.Inquire(ctx, s, attemptID, ""); err != nil && !errors.Is(err, errNoInfo) {
			e.Log.Warn("return inquiry failed", "attempt_id", attemptID, "error", err)
		}
	}
	var p *Payment
	err = e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		p, err = loadPayment(ctx, tx, s, paymentID, false)
		return err
	})
	if err != nil {
		return "", err
	}
	hint := "processing"
	switch p.Status {
	case sm.PaymentSucceeded, sm.PaymentAuthorized, sm.PaymentFailed, sm.PaymentCancelled, sm.PaymentExpired:
		hint = string(p.Status)
	case sm.PaymentRequiresCustomerAction:
		hint = "requires_customer_action"
	}
	// The page token goes into the address only for a signed, unexpired return link: anybody can
	// name an attempt id. Without one the browser needs the page cookie.
	hosted := e.BaseURL + "/checkout/pay/" + p.ID
	if e.CheckReturn(attemptID, rt) {
		hosted += "?token=" + url.QueryEscape(e.PageToken(p.ID))
	}
	target := p.ReturnURL
	if p.cancelledByCustomer() && p.CancelURL != "" {
		target = p.CancelURL
	}
	if target == "" || p.CheckoutSessionID != "" {
		// Hosted page (or checkout session): it shows the status and continues the flow.
		return hosted, nil
	}
	// The account may have removed the domain since the payment was created (ASVS V5.1.5). The
	// customer then sees the result on PayMesh's page; so they do when the settings cannot be read.
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		e.Log.Warn("cannot check the return domain; showing the hosted page", "payment_id", p.ID, "error", err)
		return hosted, nil
	}
	if target == p.CancelURL && p.ReturnURL != "" && CheckReturnDomain(t, target, s.Environment) != nil {
		target = p.ReturnURL
	}
	u, err := url.Parse(target)
	if err != nil || CheckReturnDomain(t, target, s.Environment) != nil {
		return hosted, nil
	}
	q := u.Query()
	q.Set("payment_id", p.ID)
	q.Set("status", hint)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// ---------------- Expiry (03 §3.10) ----------------

// debitCheck is how often the provider is asked about a mandate debit it is still processing.
const debitCheck = 6 * time.Hour

// expiryStatuses are the payment states the expiry job looks at.
var expiryStatuses = []string{string(sm.PaymentCreated), string(sm.PaymentRequiresReview), string(sm.PaymentRequiresCustomerAction),
	string(sm.PaymentProcessing), string(sm.PaymentAuthorized)}

// ExpireDue runs the expiry procedure for due payments (cron payments.expire).
func (e *Engine) ExpireDue(ctx context.Context) error {
	type due struct {
		s  db.Scope
		id string
	}
	var list []due
	err := e.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, tenant_id, environment FROM payments
			WHERE status = ANY($1) AND coalesce(next_expiry_check_at, expires_at) <= $2
			ORDER BY coalesce(next_expiry_check_at, expires_at) LIMIT 200`, expiryStatuses, e.now())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.s.TenantID, &d.s.Environment); err != nil {
				return err
			}
			list = append(list, d)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return forEach(ctx, len(list), 8, func(i int) {
		d := list[i]
		if err := e.ExpirePayment(ctx, d.s, d.id); err != nil {
			e.Log.Error("payment expiry failed", "payment_id", d.id, "error", err)
			// Back off this payment so one failure cannot starve the others.
			_ = e.DB.Tenant(ctx, d.s, func(tx db.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE payments SET next_expiry_check_at=$2 WHERE id=$1 AND tenant_id=$3`, d.id, e.now().Add(5*time.Minute), d.s.TenantID)
				return err
			})
		}
	})
}

// forEach runs fn(0..n-1) with bounded parallelism, stopping early when ctx ends.
func forEach(ctx context.Context, n, parallel int, fn func(i int)) error {
	sem := make(chan struct{}, parallel)
	done := make(chan struct{}, n)
	started := 0
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		started++
		go func(i int) {
			defer func() { <-sem; done <- struct{}{} }()
			fn(i)
		}(i)
	}
	for i := 0; i < started; i++ {
		<-done
	}
	return ctx.Err()
}

// slowMethods can be under way for days at the provider.
var slowMethods = map[sdk.MethodType]bool{sdk.MethodInternationalAPM: true, sdk.MethodNetbanking: true, sdk.MethodBankTransfer: true}

const slowLimit = 21 * 24 * time.Hour

// ExpirePayment applies the expiry rules to one payment (03 §3.10):
//   - created → expired; requires_review → failed (review window passed);
//   - awaiting the customer or the provider: the provider is asked to close the order
//     (CancelPending) or for the status; after the method's grace period without a provider
//     answer the payment expires with expired_without_confirmation=true, and a later
//     verified success is still applied as a late success;
//   - authorized: voided shortly before the authorization lapses when auto_void_on_expiry is
//     set, otherwise expired once capture_before has passed.
func (e *Engine) ExpirePayment(ctx context.Context, s db.Scope, id string) error {
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return err
	}
	var m *modification
	err = e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		now := e.now()
		var next *time.Time
		at := func(x time.Time) { next = &x }
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		others := false
		for _, x := range atts {
			if uncertain(x.Status) && x.Status != sdk.AttemptInitialized {
				others = true
			}
		}
		expire := func(to sm.PaymentStatus, unconfirmed bool, msg string) error {
			c := newChange(p)
			p.FailureCode, p.FailureMessage, p.NextAction = string(sdk.FailExpired), msg, nil
			p.ExpiredWithoutConfirmation = unconfirmed
			if err := c.move(to, sm.PaymentGuard{ExpiryConfirmed: true, AnyAttemptUnknown: others}); err != nil {
				return err
			}
			return e.commit(ctx, tx, c)
		}
		switch p.Status {
		case sm.PaymentCreated:
			if now.Before(p.ExpiresAt) {
				at(p.ExpiresAt)
				break
			}
			for _, x := range atts {
				if !sm.AttemptTerminal(x.Status) {
					at(now.Add(time.Minute)) // a send is in progress
					return setNextExpiry(ctx, tx, p, next)
				}
			}
			if err := expire(sm.PaymentExpired, false, "the payment was not completed before it expired"); err != nil {
				return err
			}
		case sm.PaymentRequiresReview:
			if now.Before(p.ExpiresAt) {
				at(p.ExpiresAt)
				break
			}
			if err := expire(sm.PaymentFailed, false, "the risk review was not completed before the payment expired"); err != nil {
				return err
			}
		case sm.PaymentRequiresCustomerAction, sm.PaymentProcessing:
			a := find(atts, p.CurrentAttemptID)
			if now.Before(p.ExpiresAt) {
				at(p.ExpiresAt)
				if p.MandateRole == "execution" {
					// A debit can take days: keep asking, in case its webhook is lost.
					at(minTime(p.ExpiresAt, now.Add(debitCheck)))
					if a != nil && a.Status == sdk.AttemptProcessing && a.NextStatusCheckAt == nil {
						a.NextStatusCheckAt = &now
						if err := saveAttempt(ctx, tx, a); err != nil {
							return err
						}
					}
				}
				break
			}
			if a == nil || others {
				// The outcome is unknown: expiry must wait for the inquiry schedule (REQ-SM-001).
				at(now.Add(10 * time.Minute))
				break
			}
			graceEnd := p.ExpiresAt.Add(t.Settings.ExpiryGrace(p.MethodType()))
			if !now.Before(graceEnd) && slowMethods[p.MethodType()] && a.Status == sdk.AttemptProcessing && now.Before(p.ExpiresAt.Add(slowLimit)) {
				// A bank debit takes days. While the provider's last word is that it is under way, the customer must
				// not be asked to pay again.
				var last string
				if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT state FROM attempt_observations WHERE attempt_id=$1 AND tenant_id=$2
					ORDER BY received_at DESC LIMIT 1), '')`, a.ID, a.TenantID).Scan(&last); err != nil {
					return err
				}
				if last == string(sdk.AttemptProcessing) {
					at(now.Add(debitCheck))
					a.NextStatusCheckAt = &now
					if err := saveAttempt(ctx, tx, a); err != nil {
						return err
					}
					break
				}
			}
			if !now.Before(graceEnd) {
				e.Log.Warn("payment expired without provider confirmation", "payment_id", p.ID, "attempt_id", a.ID)
				if err := expire(sm.PaymentExpired, true, "the payment expired without confirmation from the provider"); err != nil {
					return err
				}
				break
			}
			at(minTime(graceEnd, now.Add(5*time.Minute)))
			conn, err := e.Registry.Get(ctx, s, a.ConnectionID)
			if err != nil {
				return err
			}
			caps, _ := e.Registry.Capabilities(ctx, conn)
			prev, err := latestOp(ctx, tx, s, a.ID, opCancelPending)
			if err != nil {
				return err
			}
			if _, ok := adapterCanceller(conn); ok && caps.Payment.CancelPending && prev == nil {
				pl, _ := json.Marshal(capturePayload{Mode: modeExpiry})
				if m, err = e.startModification(ctx, tx, p, a, conn, opCancelPending, sdk.IdempotencyNone, 0, pl); err != nil {
					return err
				}
				m.mode = modeExpiry
				break
			}
			// Otherwise make sure the provider is asked once after expiry; the answer is
			// applied with expiry semantics (no failover).
			var asked bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM attempt_observations WHERE attempt_id=$1 AND source='status_inquiry'
				AND received_at >= $2 AND tenant_id=$3)`, a.ID, p.ExpiresAt, a.TenantID).Scan(&asked); err != nil {
				return err
			}
			if !asked && (a.NextStatusCheckAt == nil || a.NextStatusCheckAt.After(now)) {
				a.NextStatusCheckAt = &now
				if err := saveAttempt(ctx, tx, a); err != nil {
					return err
				}
			}
		case sm.PaymentAuthorized:
			a := find(atts, p.CurrentAttemptID)
			if a != nil && (a.Status == sdk.AttemptCancelled || a.Status == sdk.AttemptExpired) && p.AmountCaptured == 0 {
				c := newChange(p) // ended before PayMesh followed the provider here
				if err := e.authorizationEnded(c, a); err != nil {
					return err
				}
				if err := e.commit(ctx, tx, c); err != nil {
					return err
				}
				break
			}
			if a == nil || a.CaptureBefore == nil {
				at(now.Add(24 * time.Hour))
				break
			}
			if op, err := latestOp(ctx, tx, s, a.ID, opCapture); err != nil {
				return err
			} else if op != nil && (op.open() || op.Status == opPending) && now.Before(a.CaptureBefore.Add(7*24*time.Hour)) {
				at(now.Add(time.Hour)) // it may have been captured: the inquiry decides
				if a.NextStatusCheckAt == nil {
					a.NextStatusCheckAt = &now
					if err := saveAttempt(ctx, tx, a); err != nil {
						return err
					}
				}
				break
			}
			cb := *a.CaptureBefore
			if !now.Before(cb) {
				p.AmountCapturable = 0
				if err := expire(sm.PaymentExpired, false, "the authorization lapsed before it was captured"); err != nil {
					return err
				}
				break
			}
			voidAt := cb.Add(-time.Hour)
			if !t.Settings.AutoVoidOnExpiry {
				at(cb)
				break
			}
			if now.Before(voidAt) {
				at(voidAt)
				break
			}
			at(cb)
			conn, err := e.Registry.Get(ctx, s, a.ConnectionID)
			if err != nil {
				return err
			}
			caps, _ := e.Registry.Capabilities(ctx, conn)
			prev, err := latestOp(ctx, tx, s, a.ID, opVoid, opCapture)
			if err != nil {
				return err
			}
			if caps.Payment.Void && conn.Adapter != nil && (prev == nil || prev.Status == opFailed) {
				p.CancellationReason = "abandoned"
				if err := savePayment(ctx, tx, p); err != nil {
					return err
				}
				m, err = e.startModification(ctx, tx, p, a, conn, opVoid, caps.Idempotency.Void, caps.Idempotency.KeyMaxLen, nil)
				if err != nil {
					return err
				}
			}
		}
		if p.Status.Terminal() {
			next = nil
		}
		return setNextExpiry(ctx, tx, p, next)
	})
	if err != nil {
		return err
	}
	return e.runModification(ctx, s, id, m, 0)
}

func setNextExpiry(ctx context.Context, tx db.Tx, p *Payment, next *time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE payments SET next_expiry_check_at=$2 WHERE id=$1 AND tenant_id=$3 AND created_at BETWEEN $4 AND $5`,
		p.ID, next, p.TenantID, p.CreatedAt.Add(-time.Second), p.CreatedAt.Add(time.Second))
	return err
}

func adapterCanceller(c *registry.Conn) (sdk.Canceller, bool) {
	if c.Adapter == nil {
		return nil, false
	}
	cp, ok := sdk.Optional[sdk.Canceller](c.Adapter.Provider)
	return cp, ok
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// ---------------- Polling ----------------

// pollLease is how long a claimed status check is hidden from other pollers.
const pollLease = 2 * time.Minute

type dueItem struct {
	s  db.Scope
	id string
}

func (e *Engine) claimDue(ctx context.Context, q string) ([]dueItem, error) {
	var out []dueItem
	err := e.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, q, e.now(), e.now().Add(pollLease))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d dueItem
			if err := rows.Scan(&d.id, &d.s.TenantID, &d.s.Environment); err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// PollAttempts runs due status inquiries (cron attempts.poll). Checks are claimed with SKIP
// LOCKED and a lease, so several workers never ask about the same attempt at once.
func (e *Engine) PollAttempts(ctx context.Context) error {
	due, err := e.claimDue(ctx, `UPDATE payment_attempts SET next_status_check_at=$2 WHERE id IN (
		SELECT id FROM payment_attempts WHERE next_status_check_at <= $1
		AND status IN ('unknown','request_sent','processing','requires_action','authorized')
		ORDER BY next_status_check_at LIMIT 100 FOR UPDATE SKIP LOCKED) RETURNING id, tenant_id, environment`)
	if err != nil {
		return err
	}
	return forEach(ctx, len(due), 16, func(i int) {
		if err := e.Inquire(ctx, due[i].s, due[i].id, ""); err != nil && !errors.Is(err, errNoInfo) {
			e.Log.Warn("attempt status check failed", "attempt_id", due[i].id, "error", err)
		}
	})
}

// PollRefunds runs due refund status inquiries (cron refunds.poll).
func (e *Engine) PollRefunds(ctx context.Context) error {
	due, err := e.claimDue(ctx, `UPDATE refunds SET next_status_check_at=$2 WHERE id IN (
		SELECT id FROM refunds WHERE next_status_check_at <= $1 AND status IN ('processing','unknown')
		ORDER BY next_status_check_at LIMIT 100 FOR UPDATE SKIP LOCKED) RETURNING id, tenant_id, environment`)
	if err != nil {
		return err
	}
	return forEach(ctx, len(due), 16, func(i int) {
		if err := e.inquireRefund(ctx, due[i].s, due[i].id); err != nil && !errors.Is(err, errNoInfo) {
			e.Log.Warn("refund status check failed", "refund_id", due[i].id, "error", err)
		}
	})
}

// ---------------- Crash recovery (03 §3.9) ----------------

// Recovery thresholds: a pending operation older than recoverPending was never sent (the
// process died between commit and send; 03 §3.9 "older than 30 s"). Re-dispatching early is
// safe: sendOnce re-reads the attempt under the payment lock and only an attempt still
// `initialized` is marked sent, so a slow original sender and the recovery never both send.
// A sent operation older than recoverSent lost its response; recoverSent must stay above every
// adapter deadline (manifests declare at most tens of seconds) so in-flight calls are not
// mistaken for crashes.
const (
	recoverPending = 30 * time.Second
	recoverSent    = 5 * time.Minute
)

// RecoverOperations resumes or resolves operations interrupted by a crash (cron
// operations.recover). Pending operations are re-dispatched with their original identifiers;
// sent operations become unknown and are resolved by status inquiry (never resent blindly).
func (e *Engine) RecoverOperations(ctx context.Context) error {
	type stuck struct {
		s                db.Scope
		id, kind, target string
		status           string
	}
	var list []stuck
	err := e.DB.System(ctx, func(tx db.Tx) error {
		now := e.now()
		rows, err := tx.Query(ctx, `SELECT id, tenant_id, environment, kind, target_id, status FROM operations
			WHERE (status='pending' AND updated_at < $1) OR (status='sent' AND sent_at < $2)
			ORDER BY created_at LIMIT 200`, now.Add(-recoverPending), now.Add(-recoverSent))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x stuck
			if err := rows.Scan(&x.id, &x.s.TenantID, &x.s.Environment, &x.kind, &x.target, &x.status); err != nil {
				return err
			}
			list = append(list, x)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, x := range list {
		if ctx.Err() != nil {
			break
		}
		var err error
		if x.status == opPending {
			err = e.redispatch(ctx, x.s, x.id, x.kind, x.target)
		} else {
			err = e.recoverSent(ctx, x.s, x.id, x.kind, x.target)
		}
		if err != nil {
			e.Log.Error("operation recovery failed", "operation_id", x.id, "kind", x.kind, "error", err)
		}
	}
	return ctx.Err()
}

// redispatch enqueues the send of a never-sent operation (insert-if-absent: a retry already
// scheduled keeps its backoff).
func (e *Engine) redispatch(ctx context.Context, s db.Scope, opID, kind, target string) error {
	var spec jobs.Spec
	switch kind {
	case opPaymentCreate, opMandateExecute:
		spec = jobs.Spec{Kind: JobAttemptDispatch, Payload: dispatchJob{AttemptID: target}, UniqueKey: "attempt.dispatch:" + target}
	case opRefundCreate:
		spec = jobs.Spec{Kind: JobRefundSend, Payload: map[string]string{"refund_id": target}, UniqueKey: "refund.send:" + target}
	case opCapture, opVoid, opCancelPending:
		spec = jobs.Spec{Kind: JobModificationSend, Payload: map[string]string{"operation_id": opID}, UniqueKey: "modification:" + opID}
	case opMandateCreate, opMandateRevoke:
		spec = jobs.Spec{Kind: JobMandateSend, Payload: map[string]string{"operation_id": opID}, UniqueKey: "mandate.send:" + opID}
	default:
		return nil
	}
	spec.TenantID, spec.Environment = s.TenantID, s.Environment
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		// Touch the operation so the next recovery pass skips it for a while.
		if _, err := tx.Exec(ctx, `UPDATE operations SET updated_at=now() WHERE id=$1 AND status='pending' AND tenant_id=$2`, opID, s.TenantID); err != nil {
			return err
		}
		return jobs.EnqueueIfAbsent(ctx, tx, spec)
	})
}

// recoverSent marks a sent operation whose response was lost as unknown and schedules the
// inquiry that resolves it.
func (e *Engine) recoverSent(ctx context.Context, s db.Scope, opID, kind, target string) error {
	t, err := e.Tenants.Get(ctx, s.TenantID)
	if err != nil {
		return err
	}
	return e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		var paymentID string
		if err := tx.QueryRow(ctx, `SELECT coalesce(payment_id,'') FROM operations WHERE id=$1 AND tenant_id=$2`, opID, s.TenantID).Scan(&paymentID); err != nil {
			return err
		}
		var p *Payment
		if paymentID != "" {
			if p, err = loadPayment(ctx, tx, s, paymentID, true); err != nil {
				return err
			}
		}
		op, err := loadOp(ctx, tx, s, opID)
		if err != nil {
			return err
		}
		if op.Status != opSent || op.SentAt == nil || e.now().Sub(*op.SentAt) < recoverSent {
			return nil // finished meanwhile
		}
		e.Log.Warn("operation response lost; resolving by status inquiry", "operation_id", op.ID, "kind", kind)
		if err := finishOp(ctx, tx, op, opUnknown, sdk.ReachMaybe, "response lost (process restarted)", nil, e.now()); err != nil {
			return err
		}
		switch kind {
		case opPaymentCreate, opMandateExecute:
			atts, err := loadAttempts(ctx, tx, s, p.ID)
			if err != nil {
				return err
			}
			a := find(atts, target)
			if a == nil || a.Status != sdk.AttemptRequestSent {
				return nil
			}
			_, err = e.apply(ctx, tx, t, p, atts, a, applyInput{Res: failover.Result{State: sdk.AttemptUnknown, Reach: sdk.ReachMaybe},
				Source: srcRecovery})
			return err
		case opCapture, opVoid, opCancelPending:
			a, err := loadAttempt(ctx, tx, s, target)
			if err != nil {
				return err
			}
			now := e.now()
			a.NextStatusCheckAt, a.StatusCheckCount = &now, 0
			return saveAttempt(ctx, tx, a)
		case opRefundCreate:
			r, err := loadRefund(ctx, tx, s, target)
			if err != nil {
				return err
			}
			if r.Status != sdk.RefundPending {
				return nil
			}
			return e.applyRefund(ctx, tx, p, r, sdk.RefundObservation{State: sdk.RefundUnknown, Source: srcRecovery})
		case opMandateCreate, opMandateRevoke:
			now := e.now()
			_, err := tx.Exec(ctx, `UPDATE mandates SET next_status_check_at=$2, status_check_count=0 WHERE id=$1 AND tenant_id=$3`, target, now, s.TenantID)
			return err
		}
		return nil
	})
}

// settleModifications closes capture/void/cancel operations left open (asynchronous provider
// processing, lost responses) once an observation shows their effect.
func settleModifications(ctx context.Context, tx db.Tx, a *Attempt, now time.Time) error {
	op, err := latestOp(ctx, tx, a.Scope(), a.ID, opCapture, opVoid, opCancelPending)
	if err != nil || op == nil || !op.open() {
		return err
	}
	done := false
	switch op.Kind {
	case opCapture:
		done = a.Status == sdk.AttemptSucceeded
	case opVoid, opCancelPending:
		done = a.Status == sdk.AttemptCancelled || a.Status == sdk.AttemptExpired || a.Status == sdk.AttemptFailed
	}
	if !done {
		return nil
	}
	return finishOp(ctx, tx, op, opSucceeded, sdk.ReachYes, "", opResult{State: string(a.Status)}, now)
}
