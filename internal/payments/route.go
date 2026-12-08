package payments

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
	sm "github.com/paymesh/paymesh/internal/statemachine"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/internal/tracing"
)

// DecisionRecord is the stored routing decision (06 §6.11).
type DecisionRecord struct {
	ID        string `json:"id"`
	Object    string `json:"object"`
	PaymentID string `json:"payment_id"`
	routing.Decision
	Risk         *RiskSummary `json:"risk,omitempty"`
	Selected     string       `json:"selected_connection_id,omitempty"`
	EvaluatedAt  stamp.Time   `json:"evaluated_at"`
	EvaluationMS float64      `json:"evaluation_ms"`
	Livemode     bool         `json:"livemode"`
}

// RiskSummary is the risk part of a decision record.
type RiskSummary struct {
	Outcome        string `json:"outcome"`
	RulesEvaluated int    `json:"rules_evaluated"`
	FailedOpen     bool   `json:"failed_open,omitempty"`
}

// DecisionInputs are the stored inputs sufficient for replay (REQ-RTE-001). They contain no
// personal data (customer fields are recorded as matched/not matched in the result).
type DecisionInputs struct {
	Context  routing.Context  `json:"context"`
	Snapshot routing.Snapshot `json:"snapshot"`
}

func (e *Engine) riskInput(p *Payment, d *Details, rc routing.Context) risk.Input {
	in := risk.Input{TenantID: p.TenantID, Environment: sdk.Environment(p.Environment), PaymentID: p.ID, Routing: rc,
		VPA: d.VPA, IP: d.IP, IPCountry: d.IPCountry}
	if d.Customer != nil {
		in.Email, in.Phone = d.Customer.Email, d.Customer.Phone
	}
	if d.Billing != nil {
		in.Billing = d.Billing.Country
	}
	if b := d.BrowserInfo; b != nil {
		// A server-to-server request comes from the merchant's server: the customer is where
		// browser_info says (04 §4.3.1).
		if ip, err := netip.ParseAddr(b.IP); err == nil {
			in.IP = ip.Unmap().String()
		}
		if in.IPCountry == "" {
			in.IPCountry = b.IPCountry
		}
	}
	return in
}

// customerSegment is the "segment" metadata value of the payment's customer (06 §6.3.1), read
// only when a condition asks for it.
func customerSegment(ctx context.Context, tx db.Tx, p *Payment) (string, error) {
	if p.CustomerID == "" {
		return "", nil
	}
	var seg string
	err := tx.QueryRow(ctx, `SELECT coalesce(metadata->>'segment','') FROM customers WHERE id=$1 AND tenant_id=$2 AND environment=$3`,
		p.CustomerID, p.TenantID, p.Environment).Scan(&seg)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return "", nil
	}
	return seg, err
}

// routingContext builds the routing context of a payment.
func (e *Engine) routingContext(ctx context.Context, tx db.Tx, p *Payment, d *Details, t *tenant.Tenant) (routing.Context, error) {
	rc := routing.Context{PaymentID: p.ID, Environment: sdk.Environment(p.Environment), Amount: p.Amount, Currency: p.Currency,
		MethodType: p.MethodType(), Now: e.now(), TimeZone: t.Timezone, Channel: p.Channel,
		CaptureManual: p.CaptureMethod == sdk.CaptureManual, NeedsSaveMethod: p.SetupFutureUsage != "", NeedsMandate: d.Mandate != nil,
		IsMandateExec: p.MandateRole == "execution", IsRecurring: p.MandateRole != "", CustomerID: p.CustomerID, Metadata: p.Metadata}
	if p.Method != nil {
		rc.Flow = p.Method.Flow()
		switch {
		case p.Method.Netbanking != nil:
			rc.BankCode = p.Method.Netbanking.BankCode
		case p.Method.Wallet != nil:
			rc.WalletProvider = p.Method.Wallet.Provider
		case p.Method.EMI != nil:
			rc.BankCode = p.Method.EMI.BankCode
		case p.Method.Card != nil:
			rc.CardNetwork = strings.ToLower(p.Method.Card.NetworkPreference)
		}
	}
	if p.TokenID != "" {
		tok, err := e.Customers.ResolveToken(ctx, tx, p.Scope(), p.TokenID)
		if err != nil && !errors.Is(err, customers.ErrNotFound) {
			return rc, err
		}
		if tok != nil {
			if !tok.Portable {
				rc.TokenConnectionID = tok.ConnectionID
			}
			if tok.Display.Brand != "" {
				rc.CardNetwork = strings.ToLower(tok.Display.Brand)
			}
			rc.CardCountry, rc.CardType = tok.Display.IssuerCountry, tok.Display.Type
		}
	}
	if p.MandateRole == "execution" && p.MandateID != "" {
		if err := tx.QueryRow(ctx, `SELECT connection_id FROM mandates WHERE id=$1 AND tenant_id=$2`, p.MandateID, p.TenantID).
			Scan(&rc.MandateConnectionID); err != nil {
			return rc, fmt.Errorf("mandate connection: %w", err)
		}
	}
	if o := p.RoutingOverride; o != nil {
		rc.ForcedConnectionID = o.ConnectionID
		rc.Exclude = o.Exclude
	}
	return rc, nil
}

// AllowTest lets a test payment use a connection that takes no new payments from customers yet.
func AllowTest(conns []routing.ConnectionInfo, id string) {
	for i := range conns {
		if conns[i].ID == id && conns[i].Status == "disabled_for_new_payments" {
			conns[i].Status = "active"
		}
	}
}

// snapshot builds the routing snapshot of the transaction's scope.
func (e *Engine) snapshot(ctx context.Context, tx db.Tx, p *Payment, pol *routing.Policy) (routing.Snapshot, map[string]*registry.Conn, error) {
	conns, err := e.Registry.ListScope(ctx, tx, p.Scope())
	if err != nil {
		return routing.Snapshot{}, nil, err
	}
	byID := map[string]*registry.Conn{}
	for _, c := range conns {
		byID[c.ID] = c
	}
	snap := routing.Snapshot{Connections: e.Registry.RoutingInfo(ctx, conns)}
	if o := p.RoutingOverride; o != nil && o.Test {
		AllowTest(snap.Connections, o.ConnectionID)
	}
	if e.Health != nil {
		h, st := e.Health.RoutingSnapshot()
		snap.Health, snap.Stats = map[string]map[sdk.MethodType]routing.HealthEntry{}, map[string]routing.SegmentStats{}
		for id := range byID {
			if v, ok := h[id]; ok {
				snap.Health[id] = v
			}
		}
		for k, v := range st {
			if id, _, _ := strings.Cut(k, "|"); byID[id] != nil {
				snap.Stats[k] = v
			}
		}
	}
	if snap.Counters, err = RoutingCounters(ctx, tx, p.Scope(), e.now()); err != nil {
		return snap, nil, err
	}
	if ttl := pol.MaxStickyTTL(); ttl > 0 && p.CustomerID != "" {
		_ = tx.QueryRow(ctx, `SELECT connection_id, updated_at FROM sticky_routes WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3 AND method_type=$4
			AND updated_at > $5`, p.TenantID, p.Environment, p.CustomerID, string(p.MethodType()), e.now().Add(-ttl)).
			Scan(&snap.StickyConnection, &snap.StickyAt)
	}
	if e.Enterprise != nil {
		snap.Enterprise = e.Enterprise()
	}
	return snap, byID, nil
}

// noEligible is returned (after the payment is marked failed) when routing finds nothing.
func noEligible(d routing.Decision, decisionID string) *apierr.Error {
	ex := make([]map[string]any, 0, len(d.Excluded))
	for _, x := range d.Excluded {
		m := map[string]any{"connection_id": x.ConnectionID, "reason": x.Reason}
		if x.Since != nil {
			m["since"] = x.Since
		}
		ex = append(ex, m)
	}
	return apierr.New("routing_no_eligible_provider", "no provider connection can process this payment").
		WithDetails(map[string]any{"exclusions": ex, "routing_decision_id": decisionID})
}

// route runs routing for the payment's next first attempt and creates it. On no eligible
// provider it returns *apierr.Error after recording the decision (the caller fails the
// payment, P2).
func (e *Engine) route(ctx context.Context, tx db.Tx, p *Payment, d *Details, t *tenant.Tenant, rd *risk.Decision) (_ *Attempt, err error) {
	ctx, span := tracing.Start(ctx, "routing.evaluate", tracing.String(tracing.AttrPaymentID, p.ID))
	defer func() { endSpan(span, err) }()
	start := time.Now()
	rc, err := e.routingContext(ctx, tx, p, d, t)
	if err != nil {
		return nil, err
	}
	loaded, err := policies.Active(ctx, tx, p.Scope(), p.RoutingPolicyID)
	if errors.Is(err, policies.ErrNotFound) {
		return nil, apierr.Param("resource_missing", "routing.policy_id", "no active routing policy %q", p.RoutingPolicyID)
	}
	if err != nil {
		return nil, err
	}
	var pol *routing.Policy
	var polID string
	var polVer int
	if loaded != nil {
		pol, polID, polVer = loaded.Policy, loaded.ID, loaded.Version
	}
	if pol.UsesField("customer.segment") {
		if rc.CustomerSegment, err = customerSegment(ctx, tx, p); err != nil {
			return nil, err
		}
	}
	snap, conns, err := e.snapshot(ctx, tx, p, pol)
	if err != nil {
		return nil, err
	}
	dec := routing.Evaluate(rc, pol, polID, polVer, snap, nil)
	rec := DecisionRecord{ID: ids.New(ids.RoutingDecision), Object: "routing_decision", PaymentID: p.ID, Decision: dec,
		EvaluatedAt: stamp.At(e.now()), EvaluationMS: float64(time.Since(start).Microseconds()) / 1000, Livemode: p.Environment == "live"}
	if rd != nil {
		rec.Risk = &RiskSummary{Outcome: rd.Outcome, RulesEvaluated: rd.RulesEvaluated, FailedOpen: rd.FailedOpen}
	}
	// Half-open breakers admit a limited share (06 §6.7); others go to the next candidate.
	for _, c := range dec.Candidates {
		if c.Health == routing.HealthHalfOpen && e.Health != nil && !e.Health.Admit(c.ConnectionID, rc.MethodType) {
			continue
		}
		rec.Selected = c.ConnectionID
		break
	}
	if rec.Selected == "" && len(dec.Candidates) > 0 {
		rec.Selected = dec.Candidates[0].ConnectionID
	}
	span.SetAttr(tracing.String(tracing.AttrRoutingDecisionID, rec.ID), tracing.String(tracing.AttrRoutingPolicyID, polID),
		tracing.Int(tracing.AttrRoutingCandidates, len(dec.Candidates)), tracing.String(tracing.AttrRoutingSelected, rec.Selected))
	if err := storeDecision(ctx, tx, p, rec, DecisionInputs{Context: rc, Snapshot: snap}); err != nil {
		return nil, err
	}
	p.RoutingPolicyID = polID
	if rec.Selected == "" {
		return nil, noEligible(dec, rec.ID)
	}
	return e.newAttempt(ctx, tx, p, d, conns[rec.Selected], rec.ID, "", rc)
}

func storeDecision(ctx context.Context, tx db.Tx, p *Payment, rec DecisionRecord, in DecisionInputs) error {
	inputs, err := json.Marshal(in)
	if err != nil {
		return err
	}
	result, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	var polID any
	var polVer any
	if rec.PolicyID != "" {
		polID, polVer = rec.PolicyID, rec.PolicyVersion
	}
	return db.Later(ctx, tx, `INSERT INTO routing_decisions (id, tenant_id, environment, payment_id, policy_id, policy_version, inputs, result, evaluation_ms)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, rec.ID, p.TenantID, p.Environment, p.ID, polID, polVer, inputs, result, rec.EvaluationMS)
}

// ProviderReference derives the provider merchant reference from the attempt ID
// (REQ-DOM-002): the ID itself when it fits the provider's length and charset, else a
// deterministic derivative.
func ProviderReference(id string, caps sdk.PaymentCaps) string {
	ref := id
	fits := func(s string) bool {
		if caps.ProviderReferenceMaxLen > 0 && len(s) > caps.ProviderReferenceMaxLen {
			return false
		}
		if caps.ProviderReferenceCharset != "" {
			re, err := regexp.Compile(caps.ProviderReferenceCharset)
			if err == nil && !re.MatchString(s) {
				return false
			}
		}
		return true
	}
	if fits(ref) {
		return ref
	}
	if r := strings.ReplaceAll(ref, "_", ""); fits(r) {
		return r
	}
	if r := strings.ReplaceAll(ref, "_", "-"); fits(r) {
		return r
	}
	sum := sha256.Sum256([]byte(id))
	r := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))
	if caps.ProviderReferenceMaxLen > 0 && len(r) > caps.ProviderReferenceMaxLen {
		r = r[:caps.ProviderReferenceMaxLen]
	}
	return r
}

// newAttempt creates an attempt, its operation and the bookkeeping in the caller's
// transaction (REQ-OP-001: the provider is called only after this commits).
func (e *Engine) newAttempt(ctx context.Context, tx db.Tx, p *Payment, d *Details, conn *registry.Conn, decisionID, failoverReason string, rc routing.Context) (*Attempt, error) {
	a, err := e.insertAttempt(ctx, tx, p, conn, Attempt{RoutingDecisionID: decisionID, FailoverReason: failoverReason})
	if err != nil {
		return nil, err
	}
	if e.Facts != nil {
		if err := e.Facts.RecordAttempt(ctx, tx, e.riskInput(p, d, rc)); err != nil {
			return nil, err
		}
	}
	if d.Mandate != nil && p.MandateRole == "setup" && p.MandateID != "" {
		if _, err := tx.Exec(ctx, `UPDATE mandates SET connection_id=$2 WHERE id=$1 AND status='created' AND tenant_id=$3`,
			p.MandateID, conn.ID, p.TenantID); err != nil {
			return nil, err
		}
	}
	// Last, because the row stays locked until the commit.
	if err := countAttempt(ctx, tx, p.Scope(), conn.ID, e.now(), p.Amount); err != nil {
		return nil, err
	}
	return a, nil
}

// insertAttempt inserts the attempt row and its operation and points the payment at the new
// attempt. tpl carries what differs per caller: RoutingDecisionID, FailoverReason (routing and
// failover) or ThreeDSRequested and ReattemptReason (the 3DS re-attempt, threeds.go).
func (e *Engine) insertAttempt(ctx context.Context, tx db.Tx, p *Payment, conn *registry.Conn, tpl Attempt) (*Attempt, error) {
	if conn == nil {
		return nil, errors.New("routing selected an unknown connection")
	}
	caps, err := e.Registry.Capabilities(ctx, conn)
	if err != nil {
		return nil, err
	}
	a := &Attempt{ID: ids.New(ids.Attempt), PaymentID: p.ID, TenantID: p.TenantID, Environment: p.Environment,
		Sequence: p.AttemptCount + 1, ConnectionID: conn.ID, AdapterCode: conn.AdapterCode, RoutingDecisionID: tpl.RoutingDecisionID,
		Amount: p.Amount, Currency: p.Currency, MethodType: p.MethodType(), Status: sdk.AttemptInitialized,
		ReachedProvider: sdk.ReachNo, FailoverReason: tpl.FailoverReason, ThreeDSRequested: tpl.ThreeDSRequested,
		ReattemptReason: tpl.ReattemptReason, CreatedAt: e.now()}
	if conn.Adapter != nil {
		a.AdapterVersion = conn.Adapter.Info.Version
	}
	if p.Method != nil {
		a.Flow = p.Method.Flow()
	}
	a.ProviderReference = ProviderReference(a.ID, caps.Payment)
	if err := db.Later(ctx, tx, `INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code,
		adapter_version, routing_decision_id, provider_reference, amount, currency, method_type, flow, status, reached_provider, failover_reason,
		three_ds_requested, reattempt_reason, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13,''),NULLIF($14,''),'initialized','no',NULLIF($15,''),$16,NULLIF($17,''),$18)`,
		a.ID, a.PaymentID, a.TenantID, a.Environment, a.Sequence, a.ConnectionID, a.AdapterCode, a.AdapterVersion, a.RoutingDecisionID,
		a.ProviderReference, a.Amount, a.Currency, string(a.MethodType), a.Flow, a.FailoverReason,
		a.ThreeDSRequested, a.ReattemptReason, a.CreatedAt); err != nil {
		return nil, err
	}
	kind := opPaymentCreate
	idem := caps.Idempotency.CreatePayment
	if p.MandateRole == "execution" {
		kind, idem = opMandateExecute, caps.Idempotency.Mandate
	}
	parts := []any{kind, a.ProviderReference, p.Amount, p.Currency, string(p.MethodType()), a.Flow, string(p.CaptureMethod)}
	if a.ThreeDSRequested {
		parts = append(parts, "three_ds")
	}
	if _, err := insertOp(ctx, tx, p.Scope(), kind, a.ID, p.ID, conn.ID, idem, caps.Idempotency.KeyMaxLen, requestHash(parts...), nil); err != nil {
		return nil, err
	}
	p.CurrentAttemptID, p.AttemptCount, p.SelectedConnectionID, p.NextAction = a.ID, a.Sequence, conn.ID, nil
	return a, nil
}

func requestHash(parts ...any) []byte {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%v\x00", p)
	}
	return h.Sum(nil)
}

// confirm runs risk then routing for a payment in created / requires_customer_action /
// approved review, then sends the attempt.
func (e *Engine) confirm(ctx context.Context, s db.Scope, id string, t *tenant.Tenant) error {
	var p *Payment
	var d *Details
	var rs *risk.RuleSet
	var rc routing.Context
	err := e.DB.TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		if p, err = loadPayment(ctx, tx, s, id, false); err != nil {
			return err
		}
		if d, err = e.details(ctx, tx, p); err != nil {
			return err
		}
		if rc, err = e.routingContext(ctx, tx, p, d, t); err != nil {
			return err
		}
		if rs, _, err = risk.LoadRuleSet(ctx, tx, s); err != nil || rs == nil {
			return err
		}
		if slices.ContainsFunc(rs.Rules, func(r risk.Rule) bool { return r.When.UsesField("customer.segment") }) {
			rc.CustomerSegment, err = customerSegment(ctx, tx, p)
		}
		return err
	})
	if err != nil {
		return err
	}
	if p.Status != sm.PaymentCreated && p.Status != sm.PaymentRequiresCustomerAction {
		return nil
	}
	rd := risk.Decision{Outcome: risk.Allow}
	if rs != nil && e.Risk != nil {
		if rs.FailMode == "" && t != nil && t.Settings.RiskFailMode != "" {
			// The rule set's own fail_mode wins; the tenant setting is the default (02 §2.3.1).
			withMode := *rs
			withMode.FailMode = t.Settings.RiskFailMode
			rs = &withMode
		}
		rctx, span := tracing.Start(ctx, "risk.assess", tracing.String(tracing.AttrPaymentID, p.ID))
		rd = e.Risk.Assess(rctx, rs, e.riskInput(p, d, rc))
		span.SetAttr(tracing.String(tracing.AttrRiskOutcome, rd.Outcome), tracing.Int(tracing.AttrRiskRules, rd.RulesEvaluated),
			tracing.Bool(tracing.AttrRiskFailedOpen, rd.FailedOpen))
		span.End()
	}
	return e.routeAndSend(ctx, s, id, t, &rd, false)
}

// routeAndSend applies a risk decision, routes and sends. approved skips risk (review
// approval).
func (e *Engine) routeAndSend(ctx context.Context, s db.Scope, id string, t *tenant.Tenant, rd *risk.Decision, approved bool) error {
	var attemptID string
	var routeErr error
	err := e.DB.Tenant(ctx, s, func(tx db.Tx) error {
		p, err := loadPayment(ctx, tx, s, id, true)
		if err != nil {
			return err
		}
		switch p.Status {
		case sm.PaymentCreated, sm.PaymentRequiresCustomerAction:
		case sm.PaymentRequiresReview:
			if !approved {
				return nil
			}
		default:
			return nil // raced: another request already confirmed
		}
		atts, err := loadAttempts(ctx, tx, s, p.ID)
		if err != nil {
			return err
		}
		for _, a := range atts {
			if !sm.AttemptTerminal(a.Status) {
				return nil // an attempt is already in flight
			}
		}
		d, err := e.details(ctx, tx, p)
		if err != nil {
			return err
		}
		c := newChange(p)
		if !approved && rd != nil {
			p.Risk, _ = json.Marshal(rd)
			switch rd.Outcome {
			case risk.Block:
				p.FailureCode, p.FailureMessage = string(sdk.FailRiskBlocked), "blocked by risk rules"
				if rd.Reason != "" {
					p.FailureMessage = "blocked by risk rules: " + rd.Reason
				}
				if err := c.move(sm.PaymentFailed, sm.PaymentGuard{}); err != nil {
					return err
				}
				return e.commit(ctx, tx, c)
			case risk.Review:
				p.ExpiresAt = p.CreatedAt.Add(t.Settings.ReviewWindow())
				if err := c.move(sm.PaymentRequiresReview, sm.PaymentGuard{}); err != nil {
					return err
				}
				return e.commit(ctx, tx, c)
			}
		}
		if approved {
			if d.DebitWindow > 0 {
				p.ExpiresAt = maxTime(e.now(), d.DebitAt).Add(d.DebitWindow)
			} else if d.ExpiresIn > 0 {
				p.ExpiresAt = e.now().Add(time.Duration(d.ExpiresIn) * time.Second) // the review replaced it
			} else {
				p.ExpiresAt = maxTime(p.ExpiresAt, e.now().Add(t.Settings.DefaultExpiry(p.MethodType())))
			}
			if err := c.move(sm.PaymentProcessing, sm.PaymentGuard{}); err != nil { // P5
				return err
			}
		}
		a, err := e.route(ctx, tx, p, d, t, rd)
		if ae, ok := apierr.As(err); ok && ae.Code == "routing_no_eligible_provider" {
			routeErr = ae
			p.FailureCode, p.FailureMessage = "routing_no_eligible_provider", "no provider connection could process this payment"
			if p.Status != sm.PaymentFailed {
				if err := c.move(sm.PaymentFailed, sm.PaymentGuard{}); err != nil {
					return err
				}
			}
			return e.commit(ctx, tx, c)
		}
		if err != nil {
			return err
		}
		attemptID = a.ID
		return e.commit(ctx, tx, c)
	})
	if err != nil {
		return err
	}
	if routeErr != nil {
		if ae, ok := apierr.As(routeErr); ok {
			ae.Details["payment_id"] = id
		}
		return routeErr
	}
	if attemptID != "" {
		return e.send(ctx, s, attemptID)
	}
	return nil
}

// alternate finds the next eligible healthy candidate of the original routing decision,
// excluding connections of failed attempts (06 §6.9.3 step 7).
func (e *Engine) alternate(ctx context.Context, tx db.Tx, p *Payment, atts []*Attempt, current *Attempt, t *tenant.Tenant) (string, *routing.Policy, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT result FROM routing_decisions WHERE id=$1 AND tenant_id=$2`, current.RoutingDecisionID, p.TenantID).
		Scan(&raw); err != nil {
		return "", nil, err
	}
	var rec DecisionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", nil, err
	}
	var pol *routing.Policy
	if rec.PolicyID != "" {
		if l, err := policies.LoadVersion(ctx, tx, p.Scope(), rec.PolicyID, rec.PolicyVersion); err == nil {
			pol = l.Policy
		}
	}
	d, err := e.details(ctx, tx, p)
	if err != nil {
		return "", pol, err
	}
	rc, err := e.routingContext(ctx, tx, p, d, t)
	if err != nil {
		return "", pol, err
	}
	sameConn := pol != nil && pol.Defaults.Failover.SameConnectionRetry
	var inFlight []string // never a second attempt on a connection still working on one
	for _, a := range atts {
		if a.Status == sdk.AttemptFailed || a.Status == sdk.AttemptExpired || a.Status == sdk.AttemptCancelled {
			rc.PreviouslyFailed = append(rc.PreviouslyFailed, a.ConnectionID)
		} else if !sm.AttemptTerminal(a.Status) {
			inFlight = append(inFlight, a.ConnectionID)
		}
	}
	snap, _, err := e.snapshot(ctx, tx, p, pol)
	if err != nil {
		return "", pol, err
	}
	infos := map[string]routing.ConnectionInfo{}
	for _, ci := range snap.Connections {
		infos[ci.ID] = ci
	}
	strat := pol.StrategyOf(rec.MatchedRule)
	for _, c := range rec.Candidates {
		ci, ok := infos[c.ConnectionID]
		if !ok || (!sameConn && slices.Contains(rc.PreviouslyFailed, c.ConnectionID)) || slices.Contains(inFlight, c.ConnectionID) {
			continue
		}
		if routing.Eligible(ci, rc, strat, snap.Counters, sameConn) != "" {
			continue
		}
		if h, ok := snap.Health[c.ConnectionID][rc.MethodType]; ok && (h.State == routing.HealthOpen || h.State == routing.HealthForcedOpen) {
			continue
		}
		return c.ConnectionID, pol, nil
	}
	return "", pol, nil
}
