package payments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/failover"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/routing"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
)

// applyInput is one provider result for an attempt.
type applyInput struct {
	Obs           sdk.PaymentObservation
	Res           failover.Result
	Source        sdk.ObservationSource
	SameOpRetries int
	Latency       time.Duration
	// Mode is set when the observation answers a merchant cancel/void or the expiry job: a
	// definitive non-success then cancels/expires the payment instead of running failover.
	Mode string
	// Paid is the amount and currency a webhook's payment reference names (empty when the
	// provider sends none); a paid webhook in another currency than the attempt's is inquired.
	Paid sdk.Money
}

// Apply modes.
const (
	modeCancel = "cancel"
	modeExpiry = "expiry"
)

// applyOutcome tells the caller what to do after commit.
type applyOutcome struct {
	NewAttempt string        // failover attempt to send
	RetryAfter time.Duration // resend the same operation (06 §6.9.3 step 3)
	RefundID   string        // auto refund of a duplicate capture to send
	Decision   *failover.Decision
}

// pendingPoll is the safety-net inquiry schedule for attempts awaiting the customer or the
// provider (webhooks are primary): +1 m, +3 m, +10 m, then the expiry job takes over.
func pendingPoll(n int) (time.Duration, bool) {
	s := []time.Duration{time.Minute, 3 * time.Minute, 10 * time.Minute}
	if n < len(s) {
		return s[n], true
	}
	return 0, false
}

// scheduleCheck sets the next status check for an attempt in state st.
func scheduleCheck(a *Attempt, now time.Time, reset bool) {
	if reset {
		a.StatusCheckCount = 0
	}
	a.NextStatusCheckAt = nil
	switch a.Status {
	case sdk.AttemptUnknown, sdk.AttemptRequestSent, sdk.AttemptInitialized:
		base := now
		if a.RequestSentAt != nil {
			base = *a.RequestSentAt
		}
		if d, ok := failover.NextInquiry(a.StatusCheckCount); ok {
			t := base.Add(d)
			if t.Before(now) {
				t = now
			}
			a.NextStatusCheckAt = &t
		} else {
			a.ManualReview = true
		}
	case sdk.AttemptRequiresAction, sdk.AttemptProcessing:
		if d, ok := pendingPoll(a.StatusCheckCount); ok {
			t := now.Add(d)
			a.NextStatusCheckAt = &t
		}
	}
}

func (e *Engine) recordObservation(ctx context.Context, tx db.Tx, a *Attempt, in applyInput, applied bool, reason string) error {
	obsAt := in.Obs.ObservedAt
	if obsAt.IsZero() {
		obsAt = e.now()
	}
	fc := ""
	if in.Res.Failure != nil {
		fc = string(in.Res.Failure.Code)
	}
	state := in.Res.State
	if state == "" {
		state = in.Obs.State
	}
	return db.Later(ctx, tx, `INSERT INTO attempt_observations (tenant_id, environment, attempt_id, source, state, applied, reason,
		provider_status_raw, failure_code, observed_at) VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),$10)`,
		a.TenantID, a.Environment, a.ID, string(in.Source), string(state), applied, reason, truncate(in.Obs.ProviderStatusRaw, 200), fc, obsAt)
}

// mergeObservation copies provider facts onto the attempt (never erasing known values).
func mergeObservation(a *Attempt, o sdk.PaymentObservation) {
	// Some providers add a fee the customer pays to the amount. It is not the merchant's money,
	// and the books never hold more than the payment's amount.
	o.AmountAuthorized, o.AmountCaptured = min(o.AmountAuthorized, a.Amount), min(o.AmountCaptured, a.Amount)
	if o.ProviderPaymentID != "" {
		a.ProviderPaymentID = o.ProviderPaymentID
	}
	if o.ProviderOrderID != "" {
		a.ProviderOrderID = o.ProviderOrderID
	}
	if o.ProviderStatusRaw != "" {
		a.ProviderStatusRaw = truncate(o.ProviderStatusRaw, 200)
	}
	if o.AmountAuthorized > 0 {
		a.AmountAuthorized = o.AmountAuthorized
	}
	if o.AmountCaptured > 0 {
		a.AmountCaptured = o.AmountCaptured
	}
	if !o.CaptureBefore.IsZero() {
		cb := o.CaptureBefore
		a.CaptureBefore = &cb
	}
	if o.ProviderFee != nil {
		f := o.ProviderFee.Amount
		a.ProviderFee = &f
	}
	if o.ProviderTax != nil {
		t := o.ProviderTax.Amount
		a.ProviderTax = &t
	}
	if o.RRN != "" {
		a.RRN = o.RRN
	}
	if o.UTR != "" {
		a.UTR = o.UTR
	}
	if o.ARN != "" {
		a.ARN = o.ARN
	}
	if o.MethodDetails != (sdk.MethodDetails{}) {
		md := o.MethodDetails
		if a.MethodDetails != nil {
			merged := *a.MethodDetails
			mergeDetails(&merged, md)
			md = merged
		}
		a.MethodDetails = &md
	}
	if o.NextAction != nil {
		a.NextAction = o.NextAction
		a.ReachedCustomer = true
	}
}

// wantsToken reports whether the attempt paid a payment that asked to save its method
// (setup_future_usage) and none was saved yet. A payment made with a saved method already has
// its token.
func wantsToken(p *Payment, a *Attempt) bool {
	return p.SetupFutureUsage != "" && p.CustomerID != "" && p.TokenID == "" && !a.DuplicateCapture &&
		(a.Status == sdk.AttemptSucceeded || a.Status == sdk.AttemptAuthorized)
}

// saveMethod stores the token a provider returned for setup_future_usage as a saved method of
// the customer (04 §4.6), once per payment, and links the payment to it. The caller saves p. For a
// customer that is erased, or being erased right now, the method is removed at the provider again.
func (e *Engine) saveMethod(ctx context.Context, tx db.Tx, p *Payment, a *Attempt, o sdk.PaymentObservation) (bool, error) {
	if o.SavedMethodToken == nil || o.SavedMethodToken.Token == "" || !wantsToken(p, a) {
		return false, nil
	}
	var live bool
	err := tx.QueryRow(ctx, `SELECT anonymised_at IS NULL FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR KEY SHARE SKIP LOCKED`,
		p.CustomerID, p.TenantID, p.Environment).Scan(&live)
	if errors.Is(db.NotFound(err), db.ErrNotFound) || (err == nil && !live) {
		p.TokenID, err = e.Customers.DiscardToken(ctx, tx, p.Scope(), a.ConnectionID, p.MethodType(), o.SavedMethodToken)
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	p.TokenID, err = e.Customers.SaveToken(ctx, tx, p.Scope(), p.CustomerID, a.ConnectionID, p.MethodType(), o.SavedMethodToken)
	return err == nil, err
}

// keepProviderIDs clears from o the provider identifiers the attempt already has, so that
// mergeObservation keeps the stored ones, and reports whether any of them differed. Used for
// same-state webhooks: a replayed or partly unsigned callback (PayU's mihpayid is outside the
// reverse hash) must not change the ids that refunds, captures and reconciliation use. A state
// change, a status inquiry or a sync response still updates them.
func keepProviderIDs(a *Attempt, o *sdk.PaymentObservation) bool {
	differs := false
	keep := func(stored string, got *string) {
		if stored == "" || *got == "" {
			return
		}
		if *got != stored {
			differs = true
		}
		*got = ""
	}
	keep(a.ProviderPaymentID, &o.ProviderPaymentID)
	keep(a.ProviderOrderID, &o.ProviderOrderID)
	keep(a.UTR, &o.UTR)
	keep(a.RRN, &o.RRN)
	keep(a.ARN, &o.ARN)
	return differs
}

// notThisPayment reports whether an observation that marks the attempt paid (succeeded or
// authorized) names another provider order than the attempt's, another currency, or less money
// than its amount. paid is the money the webhook's payment reference names, if any.
func notThisPayment(a *Attempt, o sdk.PaymentObservation, paid sdk.Money, state sdk.AttemptState) bool {
	amount := int64(0)
	switch state {
	case sdk.AttemptSucceeded:
		amount = o.AmountCaptured
	case sdk.AttemptAuthorized:
		amount = o.AmountAuthorized
	default:
		return false
	}
	if amount == 0 {
		amount = paid.Amount
	}
	if amount > 0 && amount < a.Amount {
		return true
	}
	// Minor units mean nothing without their currency: 50000 paise is not 50000 cents.
	if paid.Currency != "" && !strings.EqualFold(paid.Currency, a.Currency) {
		return true
	}
	return a.ProviderOrderID != "" && o.ProviderOrderID != "" && o.ProviderOrderID != a.ProviderOrderID
}

// enqueueInquiry schedules one status inquiry of the attempt (deduplicated by unique key).
func enqueueInquiry(ctx context.Context, tx db.Tx, a *Attempt) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobAttemptInquire, TenantID: a.TenantID, Environment: a.Environment,
		Payload: map[string]string{"attempt_id": a.ID}, UniqueKey: "attempt.inquire:" + a.ID})
}

func mergeDetails(dst *sdk.MethodDetails, src sdk.MethodDetails) {
	set := func(d *string, s string) {
		if s != "" {
			*d = s
		}
	}
	set(&dst.PayerVPAMasked, src.PayerVPAMasked)
	set(&dst.UPIApp, src.UPIApp)
	set(&dst.PayerBank, src.PayerBank)
	set(&dst.CardBrand, src.CardBrand)
	set(&dst.CardLast4, src.CardLast4)
	set(&dst.CardNetwork, src.CardNetwork)
	set(&dst.CardIssuerCountry, src.CardIssuerCountry)
	set(&dst.CardType, src.CardType)
	set(&dst.CardFingerprint, src.CardFingerprint)
	set(&dst.BankCode, src.BankCode)
	set(&dst.Wallet, src.Wallet)
	set(&dst.TransferMode, src.TransferMode)
	set(&dst.PayerAccountLast4, src.PayerAccountLast4)
	set(&dst.PayerIFSC, src.PayerIFSC)
}

// decisionPolicy loads the routing decision and the policy version that created an attempt.
func (e *Engine) decisionPolicy(ctx context.Context, tx db.Tx, a *Attempt) (*DecisionRecord, *routing.Policy, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT result FROM routing_decisions WHERE id=$1 AND tenant_id=$2`, a.RoutingDecisionID, a.TenantID).Scan(&raw); err != nil {
		return nil, nil, err
	}
	rec := &DecisionRecord{}
	if err := json.Unmarshal(raw, rec); err != nil {
		return nil, nil, err
	}
	if rec.PolicyID == "" {
		return rec, nil, nil
	}
	l, err := policies.LoadVersion(ctx, tx, db.Scope{TenantID: a.TenantID, Environment: a.Environment}, rec.PolicyID, rec.PolicyVersion)
	if err != nil {
		return rec, nil, nil // policy deleted: defaults apply
	}
	return rec, l.Policy, nil
}

func (e *Engine) interactive(ctx context.Context, tx db.Tx, p *Payment) bool {
	if p.CheckoutSessionID == "" {
		return false
	}
	var open bool
	_ = tx.QueryRow(ctx, `SELECT status = 'open' AND expires_at > $2 FROM checkout_sessions WHERE id=$1 AND tenant_id=$3`,
		p.CheckoutSessionID, e.now(), p.TenantID).Scan(&open)
	return open
}

// recordHealth feeds the breaker/success-rate monitor.
func (e *Engine) recordHealth(a *Attempt, res failover.Result, latency time.Duration) {
	if e.Health == nil {
		return
	}
	var code sdk.FailureCode
	if res.Failure != nil {
		code = res.Failure.Code
	}
	kind, connErr := health.Classify(res.Err, code)
	e.Health.Record(health.Outcome{ConnectionID: a.ConnectionID, Method: a.MethodType, Kind: kind, ConnectError: connErr,
		Latency: latency, At: e.now()})
}

// apply applies one provider result for attempt a of payment p (locked) and decides what
// happens to the payment. It runs inside the caller's transaction.
func (e *Engine) apply(ctx context.Context, tx db.Tx, t *tenant.Tenant, p *Payment, atts []*Attempt, a *Attempt, in applyInput) (applyOutcome, error) {
	var out applyOutcome
	now := e.now()
	if in.Res.State == "" {
		in.Res.State = in.Obs.State
	}
	if in.Obs.Source == "" {
		in.Obs.Source = in.Source
	}
	others := false
	for _, x := range atts {
		if x.ID == a.ID || !uncertain(x.Status) {
			continue
		}
		if x.Status == sdk.AttemptInitialized && (in.Res.State == sdk.AttemptSucceeded || in.Res.State == sdk.AttemptAuthorized) {
			continue // not sent, and not going to be now that the payment is paid (sendAttempt)
		}
		others = true
	}
	conn, connErr := e.Registry.Get(ctx, p.Scope(), a.ConnectionID)
	var caps sdk.Capabilities
	if connErr == nil {
		caps, _ = e.Registry.Capabilities(ctx, conn)
	}
	op := failover.OpCreatePayment
	idem := caps.Idempotency.CreatePayment
	if p.MandateRole == "execution" {
		op, idem = failover.OpMandateExecute, caps.Idempotency.Mandate
	}

	// Step 3 of 06 §6.9.3 for synchronous uncertainty: resend the same operation when the
	// provider's idempotency makes it safe.
	if in.Source == sdk.SourceSyncResponse && in.Res.State == sdk.AttemptUnknown {
		d := failover.Decide(failover.Input{Operation: op, IsMandateExecution: p.MandateRole == "execution",
			OtherAttemptUncertain: others, Result: in.Res, Idempotency: idem, SameOpRetries: in.SameOpRetries})
		if d.Outcome == failover.RetrySameOperation {
			out.RetryAfter, out.Decision = d.Backoff, &d
			return out, e.recordObservation(ctx, tx, a, in, false, "retry_same_operation")
		}
	}

	// An older success delivered after the provider took the capture back changes nothing.
	if in.Source == sdk.SourceWebhook && in.Res.State == sdk.AttemptSucceeded && p.CaptureFailedAt != nil && a.ID == p.CurrentAttemptID &&
		!in.Obs.ObservedAt.After(*p.CaptureFailedAt) {
		return out, e.recordObservation(ctx, tx, a, in, false, "older_than_capture_failure")
	}
	// A webhook that would mark the attempt paid must be about the attempt's own provider order,
	// and for the whole amount. A payment for a few rupees on another order of the same provider
	// account, carrying this attempt's reference in fields the customer's browser could set,
	// must not mark this one paid: the provider is asked about this attempt instead.
	if in.Source == sdk.SourceWebhook && a.Status != sdk.AttemptSucceeded && a.Status != sdk.AttemptAuthorized && notThisPayment(a, in.Obs, in.Paid, in.Res.State) {
		e.Log.Warn("webhook reports another order or a smaller amount as paid; resolving by inquiry", "attempt_id", a.ID)
		if err := enqueueInquiry(ctx, tx, a); err != nil {
			return out, err
		}
		return out, e.recordObservation(ctx, tx, a, in, false, "resolving_by_inquiry")
	}
	fresh := newDuplicates(a, &in.Obs)

	dec := sm.ApplyAttempt(a.Status, a.LastObservationSeq, sm.AttemptObservation{State: in.Res.State, Source: in.Source, Sequence: in.Obs.Sequence})
	if err := e.recordObservation(ctx, tx, a, in, dec.Applied, dec.Reason); err != nil {
		return out, err
	}
	e.proveAttempt(ctx, tx, p, a, in)
	if !dec.Applied {
		if handled, err := e.captureFailed(ctx, tx, p, a, in); handled || err != nil {
			return out, err
		}
		if dec.Reason == "same_state" {
			// Same state with new facts (e.g. provider ids, a refreshed next action).
			before := a.NextAction
			obs := in.Obs
			if in.Source == sdk.SourceWebhook && keepProviderIDs(a, &obs) {
				// A webhook that repeats the state cannot re-point the attempt at another
				// provider payment (refunds and captures are sent against it): ask the
				// provider instead ("inquiry beats webhook", 07 §7.1.2).
				e.Log.Warn("webhook carries other provider ids than the attempt; resolving by inquiry", "attempt_id", a.ID)
				if err := enqueueInquiry(ctx, tx, a); err != nil {
					return out, err
				}
			}
			mergeObservation(a, obs)
			if err := saveAttempt(ctx, tx, a); err != nil {
				return out, err
			}
			c := newChange(p)
			if in.Source == sdk.SourceWebhook && a.Status == sdk.AttemptSucceeded && a.ID == p.CurrentAttemptID &&
				p.CaptureFailedAt != nil && in.Obs.ObservedAt.After(*p.CaptureFailedAt) {
				p.CaptureFailedAt = nil // captured after all: tell the merchant
				c.event(sm.EvPaymentSucceeded, nil)
			}
			if err := e.flagDuplicates(ctx, tx, t, c, a, fresh); err != nil {
				return out, err
			}
			if len(c.events) > 0 {
				if err := e.commit(ctx, tx, c); err != nil {
					return out, err
				}
			}
			if saved, err := e.saveMethod(ctx, tx, p, a, in.Obs); err != nil {
				return out, err
			} else if saved {
				return out, savePayment(ctx, tx, p)
			}
			if a.Status == sdk.AttemptRequiresAction && a.ID == p.CurrentAttemptID && in.Obs.NextAction != nil && before == nil &&
				p.Status == sm.PaymentRequiresCustomerAction {
				c := newChange(p)
				p.NextAction = a.NextAction
				c.event(sm.EvPaymentRequiresAction, nil)
				return out, e.commit(ctx, tx, c)
			}
		} else if dec.Reason != "stale_sequence" {
			e.Log.Warn("attempt observation ignored", "attempt_id", a.ID, "from", a.Status, "to", in.Res.State,
				"source", in.Source, "reason", dec.Reason)
		}
		return out, nil
	}

	prevStatus, unknownSince := a.Status, a.unknownSince()
	a.Status = in.Res.State
	mergeObservation(a, in.Obs)
	if in.Source != sdk.SourceSyncResponse || in.Res.Err == nil {
		a.ReachedProvider = sdk.ReachYes
	}
	if in.Res.Reach != "" && in.Source == sdk.SourceSyncResponse {
		a.ReachedProvider = in.Res.Reach
	}
	if in.Res.State == sdk.AttemptUnknown {
		a.ReachedProvider = sdk.ReachMaybe
	}
	if in.Latency > 0 {
		ms := int(in.Latency.Milliseconds())
		a.LatencyMS = &ms
	}
	if in.Res.Failure != nil && sm.AttemptTerminal(a.Status) && a.Status != sdk.AttemptSucceeded {
		f := in.Res.Failure
		a.FailureCode, a.FailureCategory, a.FailureCodeProvider, a.FailureMessage = string(f.Code), string(f.Category), f.ProviderCode, f.Message
		if a.FailureCategory == "" {
			a.FailureCategory = string(f.Code.Category())
		}
	}
	if a.Status == sdk.AttemptExpired && a.FailureCode == "" {
		a.FailureCode, a.FailureCategory = string(sdk.FailExpired), string(sdk.CatExpired)
	}
	if a.Status == sdk.AttemptSucceeded || a.Status == sdk.AttemptAuthorized {
		a.FailureCode, a.FailureCategory, a.FailureCodeProvider, a.FailureMessage = "", "", "", ""
	}
	if a.Status != sdk.AttemptRequiresAction {
		a.NextAction = nil
	}
	if prevStatus == sdk.AttemptRequiresAction && a.Status != sdk.AttemptRequiresAction {
		a.CustomerActed = true
	}
	if dec.LateSuccess {
		a.LateSuccess = true
	}
	obsAt := in.Obs.ObservedAt
	if obsAt.IsZero() {
		obsAt = now
	}
	a.LastObservationAt = &obsAt
	if in.Obs.Sequence > a.LastObservationSeq {
		a.LastObservationSeq = in.Obs.Sequence
	}
	if sm.AttemptTerminal(a.Status) {
		a.CompletedAt, a.NextStatusCheckAt = &now, nil
		if in.Source != sdk.SourceSyncResponse {
			e.recordHealth(a, in.Res, 0)
		}
	} else {
		scheduleCheck(a, now, prevStatus != a.Status)
	}
	if a.Status == sdk.AttemptSucceeded {
		// A second success is a duplicate capture (REQ-SM-003): flag it before the first save,
		// or the one-primary-success index rejects the row; onSuccess handles the rest.
		for _, x := range atts {
			if x.ID != a.ID && x.Status == sdk.AttemptSucceeded && !x.DuplicateCapture {
				a.DuplicateCapture = true
			}
		}
	}
	if err := saveAttempt(ctx, tx, a); err != nil {
		return out, err
	}
	countAttemptChange(tx, a, prevStatus, unknownSince, now, in.Source, in.Res.Failure)
	if in.Source == sdk.SourceWebhook && a.ProviderPaymentID == "" && caps.Status.ByProviderReference &&
		(a.Status == sdk.AttemptSucceeded || a.Status == sdk.AttemptAuthorized) {
		// The webhook proved the outcome but carried no trustworthy provider payment id (PayU's
		// callback): learn it from the provider now rather than at the first refund.
		if err := enqueueInquiry(ctx, tx, a); err != nil {
			return out, err
		}
	}
	if err := settleModifications(ctx, tx, a, now); err != nil {
		return out, err
	}
	if saved, err := e.saveMethod(ctx, tx, p, a, in.Obs); err != nil {
		return out, err
	} else if !saved && in.Source == sdk.SourceWebhook && wantsToken(p, a) {
		// Webhooks carry no token: fetch it with a status inquiry.
		if err := enqueueInquiry(ctx, tx, a); err != nil {
			return out, err
		}
	}

	c := newChange(p)
	verified := in.Source.IsVerifiedProviderSource()
	isCurrent := a.ID == p.CurrentAttemptID
	switch a.Status {
	case sdk.AttemptSucceeded:
		if err := e.onSuccess(ctx, tx, t, c, atts, a, others, verified, &out); err != nil {
			return out, err
		}
	case sdk.AttemptAuthorized:
		if p.Status == sm.PaymentSucceeded || p.Status == sm.PaymentAuthorized {
			if !isCurrent {
				if err := e.releaseAuthorization(ctx, tx, p, a, caps); err != nil {
					return out, err
				}
			}
			break
		}
		if verified && (p.Status == sm.PaymentCancelled || p.Status == sm.PaymentExpired) {
			if err := e.releaseAuthorization(ctx, tx, p, a, caps); err != nil {
				return out, err
			}
			break
		}
		if err := c.move(sm.PaymentAuthorized, sm.PaymentGuard{VerifiedProvider: verified, AnyAttemptUnknown: others}); err != nil {
			e.Log.Warn("payment transition rejected", "payment_id", p.ID, "error", err)
			break
		}
		p.AmountCapturable = a.AmountAuthorized
		if p.AmountCapturable == 0 {
			p.AmountCapturable = p.Amount
		}
		p.NextAction, p.CurrentAttemptID, p.SelectedConnectionID, p.OutcomeUncertain = nil, a.ID, a.ConnectionID, others
		p.FailureCode, p.FailureMessage = "", ""
	case sdk.AttemptRequiresAction:
		if !isCurrent || p.Status.Terminal() || p.Status == sm.PaymentAuthorized {
			break
		}
		p.NextAction = a.NextAction
		if !others {
			p.OutcomeUncertain = false // 03 §3.4: true only while an attempt is unknown
		}
		if p.Status != sm.PaymentRequiresCustomerAction {
			if err := c.move(sm.PaymentRequiresCustomerAction, sm.PaymentGuard{}); err != nil {
				e.Log.Warn("payment transition rejected", "payment_id", p.ID, "error", err)
			}
		} else {
			c.event(sm.EvPaymentRequiresAction, nil)
		}
	case sdk.AttemptProcessing, sdk.AttemptRequestSent:
		if !isCurrent || p.Status.Terminal() || p.Status == sm.PaymentAuthorized {
			break
		}
		p.NextAction = nil
		if a.Status == sdk.AttemptProcessing && !others {
			p.OutcomeUncertain = false // the provider has the payment: no longer unknown (03 §3.4)
		}
		if p.Status != sm.PaymentProcessing {
			if err := c.move(sm.PaymentProcessing, sm.PaymentGuard{}); err != nil {
				e.Log.Warn("payment transition rejected", "payment_id", p.ID, "error", err)
			}
		}
	case sdk.AttemptUnknown:
		if !isCurrent || p.Status.Terminal() {
			break
		}
		if p.Status != sm.PaymentProcessing {
			if err := c.move(sm.PaymentProcessing, sm.PaymentGuard{}); err != nil {
				e.Log.Warn("payment transition rejected", "payment_id", p.ID, "error", err)
			}
		}
		p.NextAction = nil
		if !p.OutcomeUncertain {
			p.OutcomeUncertain = true
			c.event(sm.EvPaymentProcessing, nil)
		}
		if err := e.parallelOnUnknown(ctx, tx, t, c, atts, a, in, op, idem, others, &out); err != nil {
			return out, err
		}
		if out.NewAttempt == "" && op == failover.OpCreatePayment {
			countFailoverBlocked(tx, a, blockedByUnknown)
		}
	case sdk.AttemptFailed, sdk.AttemptExpired, sdk.AttemptCancelled:
		// With another attempt still unknown (a parallel attempt) the payment cannot expire or
		// be cancelled yet (REQ-SM-001): the failover procedure below waits for it instead.
		if in.Mode != "" && isCurrent && !p.Status.Terminal() && !others {
			to := sm.PaymentExpired
			if in.Mode == modeCancel {
				to = sm.PaymentCancelled
			} else {
				p.FailureCode, p.FailureMessage = string(sdk.FailExpired), "the payment expired before it was completed"
			}
			p.NextAction, p.OutcomeUncertain, p.AmountCapturable = nil, others, 0
			if to == sm.PaymentCancelled && p.Status == sm.PaymentProcessing {
				// The customer had begun to pay when the provider cancelled it: not in the table.
				p.Status = to
				c.events = append(c.events, sm.EvPaymentCancelled)
				break
			}
			if err := c.move(to, sm.PaymentGuard{ExpiryConfirmed: true, AnyAttemptUnknown: others}); err != nil {
				return out, err
			}
			break
		}
		if isCurrent && p.Status == sm.PaymentAuthorized && p.AmountCaptured == 0 {
			if err := e.authorizationEnded(c, a); err != nil {
				return out, err
			}
			break
		}
		if !isCurrent || p.Status.Terminal() || p.Status == sm.PaymentAuthorized {
			// A late failure of a superseded attempt changes nothing; uncertainty may clear.
			if p.OutcomeUncertain && !others && !uncertain(p.currentStatus(atts)) {
				p.OutcomeUncertain = false
			}
			// A parallel attempt (allow_parallel_on_unknown) that already failed was waiting
			// for this one (06 §6.9.3 step 2): now that nothing is uncertain, decide on it.
			if cur := find(atts, p.CurrentAttemptID); !isCurrent && !others && cur != nil && !p.Status.Terminal() &&
				p.Status != sm.PaymentAuthorized && (cur.Status == sdk.AttemptFailed || cur.Status == sdk.AttemptExpired) {
				res := failover.Result{State: cur.Status, Reach: cur.ReachedProvider}
				if ok, err := e.reattemptWithThreeDS(ctx, tx, c, atts, cur, "", false, &out); err != nil || ok {
					if err != nil {
						return out, err
					}
					break
				}
				if err := e.onDefinitiveFailure(ctx, tx, t, c, atts, cur, applyInput{Res: res, Source: in.Source}, op, idem, false, &out); err != nil {
					return out, err
				}
			}
			break
		}
		// An authentication_required soft decline of a card is re-attempted on the same
		// connection with 3DS before (and instead of) failover (06 §6.9.5, threeds.go).
		if ok, err := e.reattemptWithThreeDS(ctx, tx, c, atts, a, in.Mode, others, &out); err != nil || ok {
			if err != nil {
				return out, err
			}
			break
		}
		if err := e.onDefinitiveFailure(ctx, tx, t, c, atts, a, in, op, idem, others, &out); err != nil {
			return out, err
		}
	}
	if a.Status == sdk.AttemptSucceeded && a.ID == p.CurrentAttemptID {
		p.CaptureFailedAt = nil // a later capture went through
	}
	if err := e.flagDuplicates(ctx, tx, t, c, a, fresh); err != nil {
		return out, err
	}
	return out, e.commit(ctx, tx, c)
}

// currentStatus returns the status of the payment's current attempt.
func (p *Payment) currentStatus(atts []*Attempt) sdk.AttemptState {
	for _, a := range atts {
		if a.ID == p.CurrentAttemptID {
			return a.Status
		}
	}
	return ""
}

// onSuccess handles an attempt that succeeded: payment success, late success or a duplicate
// capture (REQ-SM-003).
func (e *Engine) onSuccess(ctx context.Context, tx db.Tx, t *tenant.Tenant, c *change, atts []*Attempt, a *Attempt, others, verified bool, out *applyOutcome) error {
	p := c.p
	for _, x := range atts {
		if x.ID != a.ID && x.Status == sdk.AttemptSucceeded && !x.DuplicateCapture {
			a.DuplicateCapture = true
			if err := saveAttempt(ctx, tx, a); err != nil {
				return err
			}
			p.DuplicateDetected = true
			if !others {
				p.OutcomeUncertain = false // the duplicate was the last uncertain attempt
			}
			c.event(sm.EvPaymentDuplicate, map[string]any{"attempts": []AttemptObject{x.Object(), a.Object()}})
			e.Log.Warn("duplicate capture detected", "payment_id", p.ID, "first_attempt", x.ID, "duplicate_attempt", a.ID)
			if t.Settings.AutoRefundDuplicates {
				rid, err := e.createDuplicateRefund(ctx, tx, p, a, "")
				if _, refused := apierr.As(err); err != nil && !refused {
					return err
				} else if refused { // the second charge is recorded all the same, for the merchant to refund
					e.Log.Warn("duplicate capture not refunded automatically", "payment_id", p.ID, "attempt_id", a.ID, "error", err)
				}
				out.RefundID = rid
			}
			return nil
		}
	}
	from := p.Status
	if from == sm.PaymentSucceeded {
		return nil
	}
	if err := c.move(sm.PaymentSucceeded, sm.PaymentGuard{VerifiedProvider: verified, AnyAttemptUnknown: others}); err != nil {
		e.Log.Error("payment success transition rejected", "payment_id", p.ID, "from", from, "error", err)
		return nil
	}
	p.LateSuccess = p.LateSuccess || sm.LateSuccess(from)
	if e.Plans != nil {
		if err := e.Plans.ReopenPlan(ctx, tx, p.Scope(), p.ID); err != nil {
			return err
		}
	}
	if from == sm.PaymentCancelled {
		e.Log.Warn("late success after cancellation (P25): merchant must refund or fulfil", "payment_id", p.ID, "attempt_id", a.ID)
	}
	captured := a.AmountCaptured
	if captured == 0 {
		captured = p.Amount
		a.AmountCaptured = captured
		if err := saveAttempt(ctx, tx, a); err != nil {
			return err
		}
	}
	p.AmountCaptured, p.AmountCapturable = captured, 0
	p.NextAction, p.FailureCode, p.FailureMessage, p.ExpiredWithoutConfirmation = nil, "", "", false
	p.CurrentAttemptID, p.SelectedConnectionID, p.OutcomeUncertain = a.ID, a.ConnectionID, others
	if p.CustomerID != "" && p.MethodType() != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO sticky_routes (tenant_id, environment, customer_id, method_type, connection_id) VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (tenant_id, environment, customer_id, method_type) DO UPDATE SET connection_id = EXCLUDED.connection_id, updated_at = now()`,
			p.TenantID, p.Environment, p.CustomerID, string(p.MethodType()), a.ConnectionID); err != nil {
			return err
		}
	}
	return nil
}

// onDefinitiveFailure runs the state-aware failover procedure (06 §6.9.3) for the current
// attempt's definitive non-success.
func (e *Engine) onDefinitiveFailure(ctx context.Context, tx db.Tx, t *tenant.Tenant, c *change, atts []*Attempt, a *Attempt, in applyInput,
	op failover.Operation, idem sdk.IdempotencyStrength, others bool, out *applyOutcome) error {
	p := c.p
	rec, pol, err := e.decisionPolicy(ctx, tx, a)
	if err != nil {
		return err
	}
	res := in.Res
	res.State = a.Status
	if res.Failure == nil {
		res.Failure = sdk.NewFailure(sdk.FailureCode(a.FailureCode), a.FailureCodeProvider, a.FailureMessage)
		if a.FailureCode == "" {
			res.Failure.Code = sdk.FailUnknown
		}
	}
	fi := failover.Input{Operation: op, IsMandateExecution: p.MandateRole == "execution", OtherAttemptUncertain: others,
		Result: res, Idempotency: idem, SameOpRetries: in.SameOpRetries, ReachedCustomer: a.ReachedCustomer,
		InteractiveSession: e.interactive(ctx, tx, p), FailoverEnabled: true, OnCodes: failover.DefaultOnCodes(),
		Attempts: failoverAttemptCount(p, atts), MaxAttempts: rec.MaxAttempts, Now: e.now(), ExpiresAt: p.ExpiresAt,
		MinRemaining: failover.MinRemainingTime(p.MethodType())}
	if pol != nil {
		fi.FailoverEnabled, fi.OnCodes, fi.AfterCustomerAction = pol.Defaults.Failover.IsEnabled(), pol.Defaults.Failover.Codes(), pol.Defaults.Failover.AfterCustomerAction
	}
	if p.RoutingOverride != nil && p.RoutingOverride.ConnectionID != "" {
		fi.FailoverEnabled = false // the merchant forced one connection
	}
	d := failover.Decide(fi)
	if d.Outcome == failover.NoFailover && d.Step == 7 {
		alt, _, err := e.alternate(ctx, tx, p, atts, a, t)
		if err != nil {
			return err
		}
		fi.Alternate = alt
		d = failover.Decide(fi)
	}
	out.Decision = &d
	e.Log.Info("failover decision", "payment_id", p.ID, "attempt_id", a.ID, "outcome", d.Outcome, "reason", d.Reason, "step", d.Step)
	countFailoverBlocked(tx, a, blockedReason(a, d))
	switch d.Outcome {
	case failover.FailoverTo:
		conn, err := e.Registry.Get(ctx, p.Scope(), d.Connection)
		if err != nil {
			return err
		}
		dd, err := e.details(ctx, tx, p)
		if err != nil {
			return err
		}
		rc, err := e.routingContext(ctx, tx, p, dd, t)
		if err != nil {
			return err
		}
		failed := a.Object()
		na, err := e.newAttempt(ctx, tx, p, dd, conn, rec.ID, d.Reason, rc)
		if err != nil {
			return err
		}
		out.NewAttempt = na.ID
		countFailover(tx, a, conn, d)
		p.FailureCode, p.FailureMessage = "", ""
		// P11 / P18 / P3-with-failover all emit payment.attempt_failed (with data.attempt).
		if err := c.move(sm.PaymentProcessing, sm.PaymentGuard{Failover: true}); err != nil {
			return err
		}
		c.extra[sm.EvPaymentAttemptFailed] = map[string]any{"attempt": failed}
	case failover.WaitAndResolve:
		if p.Status != sm.PaymentProcessing {
			if err := c.move(sm.PaymentProcessing, sm.PaymentGuard{}); err != nil {
				return err
			}
		}
		if !p.OutcomeUncertain {
			p.OutcomeUncertain = true
			c.event(sm.EvPaymentProcessing, nil)
		}
		p.NextAction = nil
	case failover.Wait, failover.Succeeded:
	default: // NoFailover, RetrySameConnection (not used for payment creation)
		f := d.Failure
		if f == nil {
			f = res.Failure
		}
		p.FailureCode, p.FailureMessage = string(f.Code), f.Message
		if p.FailureMessage == "" {
			p.FailureMessage = failureMessage(f.Code)
		}
		to := sm.PaymentFailed
		if a.Status == sdk.AttemptExpired {
			to = sm.PaymentExpired
		}
		p.NextAction, p.OutcomeUncertain = nil, false
		if err := c.move(to, sm.PaymentGuard{ExpiryConfirmed: true, AnyAttemptUnknown: others}); err != nil {
			return err
		}
	}
	return nil
}

// parallelOnUnknown starts a parallel attempt on another connection while the current
// attempt's outcome is unknown, when the policy allows it (06 §6.9.4
// allow_parallel_on_unknown). Duplicates must be safe: manual capture, or the tenant's
// auto_refund_duplicates (a second capture is then refunded automatically, REQ-SM-003).
func (e *Engine) parallelOnUnknown(ctx context.Context, tx db.Tx, t *tenant.Tenant, c *change, atts []*Attempt, a *Attempt, in applyInput,
	op failover.Operation, idem sdk.IdempotencyStrength, others bool, out *applyOutcome) error {
	p := c.p
	if others || a.ID != p.CurrentAttemptID || op != failover.OpCreatePayment || p.MandateRole == "execution" ||
		(p.RoutingOverride != nil && p.RoutingOverride.ConnectionID != "") {
		return nil
	}
	rec, pol, err := e.decisionPolicy(ctx, tx, a)
	if err != nil || pol == nil || !pol.Defaults.Failover.AllowParallelOnUnknown {
		return err
	}
	if p.CaptureMethod != sdk.CaptureManual && !t.Settings.AutoRefundDuplicates {
		e.Log.Warn("allow_parallel_on_unknown ignored: automatic capture needs auto_refund_duplicates", "payment_id", p.ID)
		return nil
	}
	alt, _, err := e.alternate(ctx, tx, p, atts, a, t)
	if err != nil || alt == "" {
		return err
	}
	d := failover.Decide(failover.Input{Operation: op, Result: in.Res, Idempotency: idem, SameOpRetries: len(failover.SameOpBackoff),
		ReachedCustomer: a.ReachedCustomer, InteractiveSession: e.interactive(ctx, tx, p), FailoverEnabled: pol.Defaults.Failover.IsEnabled(),
		AfterCustomerAction: pol.Defaults.Failover.AfterCustomerAction, Attempts: failoverAttemptCount(p, atts), MaxAttempts: rec.MaxAttempts,
		Now: e.now(), ExpiresAt: p.ExpiresAt, MinRemaining: failover.MinRemainingTime(p.MethodType()), Alternate: alt,
		AllowParallelOnUnknown: true})
	if d.Outcome != failover.FailoverTo {
		return nil
	}
	conn, err := e.Registry.Get(ctx, p.Scope(), d.Connection)
	if err != nil {
		return err
	}
	dd, err := e.details(ctx, tx, p)
	if err != nil {
		return err
	}
	rc, err := e.routingContext(ctx, tx, p, dd, t)
	if err != nil {
		return err
	}
	na, err := e.newAttempt(ctx, tx, p, dd, conn, rec.ID, d.Reason, rc)
	if err != nil {
		return err
	}
	e.Log.Warn("parallel attempt started while an attempt is unknown", "payment_id", p.ID, "unknown_attempt", a.ID, "attempt_id", na.ID)
	out.NewAttempt, out.Decision = na.ID, &d
	countFailover(tx, a, conn, d)
	return nil
}

// failureMessage is a safe default message per code.
func failureMessage(c sdk.FailureCode) string {
	switch c.Category() {
	case sdk.CatDeclined:
		return "the payment was declined"
	case sdk.CatCustomerAbandoned:
		return "the customer did not complete the payment"
	case sdk.CatAuthenticationFailed:
		return "customer authentication failed"
	case sdk.CatConfigurationError:
		return "the provider connection is misconfigured"
	case sdk.CatRiskRejected:
		return "the payment was rejected by a risk check"
	case sdk.CatExpired:
		return "the payment expired"
	}
	return "the provider could not process the payment"
}
