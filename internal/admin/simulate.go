package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/policies"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/tenant"
)

// SamplePayment is the payment of a routing or risk simulation. The first six fields are the
// SDK's RoutingSimulatePayment; the rest are optional facts a real payment would carry (card
// details come from tokens/providers in production, so a simulation supplies them directly).
type SamplePayment struct {
	Amount           int64              `json:"amount"`
	Currency         string             `json:"currency"`
	PaymentMethod    *sdk.PaymentMethod `json:"payment_method"`
	Customer         *SampleCustomer    `json:"customer,omitempty"`
	Metadata         map[string]string  `json:"metadata,omitempty"`
	Channel          string             `json:"channel,omitempty"`
	CaptureMethod    string             `json:"capture_method,omitempty"`
	SetupFutureUsage string             `json:"setup_future_usage,omitempty"`
	Card             *SampleCard        `json:"card,omitempty"`
	IP               string             `json:"ip,omitempty"`
	IPCountry        string             `json:"ip_country,omitempty"`
	BillingCountry   string             `json:"billing_country,omitempty"`
}

// SampleCustomer is the customer of a sample payment.
type SampleCustomer struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	Phone     string `json:"phone,omitempty"`
	Reference string `json:"reference,omitempty"`
	Segment   string `json:"segment,omitempty"`
}

// SampleCard carries card facts for card conditions (never a card number).
type SampleCard struct {
	BIN           string `json:"bin,omitempty"`
	Network       string `json:"network,omitempty"`
	IssuerCountry string `json:"issuer_country,omitempty"`
	Type          string `json:"type,omitempty"`
	Fingerprint   string `json:"fingerprint,omitempty"`
}

// check validates a sample payment.
func (p *SamplePayment) check() error {
	if p.Amount <= 0 {
		return apierr.Invalid("payment.amount", "amount must be a positive integer in the currency's minor unit")
	}
	p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency))
	if !sdk.ValidCurrency(p.Currency) {
		return apierr.Invalid("payment.currency", "currency must be an ISO 4217 code")
	}
	if p.PaymentMethod == nil {
		return apierr.Invalid("payment.payment_method", "payment_method is required")
	}
	if err := payments.ValidateMethod(p.PaymentMethod); err != nil {
		if ae, ok := apierr.As(err); ok && ae.Param != "" {
			ae.Param = "payment." + ae.Param
		}
		return err
	}
	if p.Card != nil {
		if b := p.Card.BIN; b != "" && (len(b) < 6 || len(b) > 8 || strings.Trim(b, "0123456789") != "") {
			return apierr.Invalid("payment.card.bin", "card.bin must be 6–8 digits (never a card number)")
		}
	}
	switch p.CaptureMethod {
	case "", string(sdk.CaptureAutomatic), string(sdk.CaptureManual):
	default:
		return apierr.Invalid("payment.capture_method", "capture_method must be automatic or manual")
	}
	// REQ-PCI-001: free-text fields must never carry card numbers, even in a dry run.
	for k, v := range p.Metadata {
		if sdk.ContainsPAN(v) {
			return apierr.Invalid("payment.metadata."+k, "metadata must not contain card numbers")
		}
	}
	return nil
}

// routingContext builds the routing context the payment engine would build for this payment
// (payments.Engine.routingContext), minus saved-token and mandate bindings.
func (p *SamplePayment) routingContext(env string, now time.Time, tz string) routing.Context {
	m := p.PaymentMethod
	rc := routing.Context{PaymentID: ids.New(ids.Payment), Environment: sdk.Environment(env), Amount: p.Amount, Currency: p.Currency,
		MethodType: m.Type, Flow: m.Flow(), Now: now, TimeZone: tz, Channel: p.Channel, Metadata: p.Metadata,
		CaptureManual: p.CaptureMethod == string(sdk.CaptureManual), NeedsSaveMethod: p.SetupFutureUsage != ""}
	switch {
	case m.Netbanking != nil:
		rc.BankCode = m.Netbanking.BankCode
	case m.Wallet != nil:
		rc.WalletProvider = m.Wallet.Provider
	case m.EMI != nil:
		rc.BankCode = m.EMI.BankCode
	case m.Card != nil:
		rc.CardNetwork = strings.ToLower(m.Card.NetworkPreference)
	}
	if c := p.Card; c != nil {
		if c.Network != "" {
			rc.CardNetwork = strings.ToLower(c.Network)
		}
		rc.CardCountry, rc.CardType, rc.CardBIN = strings.ToUpper(c.IssuerCountry), strings.ToLower(c.Type), c.BIN
	}
	if c := p.Customer; c != nil {
		rc.CustomerID, rc.CustomerSegment = c.ID, c.Segment
	}
	return rc
}

type routingSimulateRequest struct {
	Payment  SamplePayment   `json:"payment"`
	PolicyID string          `json:"policy_id,omitempty"`
	Document json.RawMessage `json:"document,omitempty"`
}

// SimulatedDecision is the response of a routing simulation: a decision record that was not
// stored, with a plain-language explanation.
type SimulatedDecision struct {
	Object    string `json:"object"`
	Simulated bool   `json:"simulated"`
	routing.Decision
	Selected     string    `json:"selected_connection_id,omitempty"`
	EvaluatedAt  time.Time `json:"evaluated_at"`
	EvaluationMS float64   `json:"evaluation_ms"`
	Explanation  []string  `json:"explanation"`
	Livemode     bool      `json:"livemode"`
}

// simulateRouting evaluates routing for a sample payment exactly as payment creation would,
// against the live connection set, health and counters, but persists nothing: no decision
// record, no counters, no sticky route, and no half-open admission slot is consumed.
func (s *Service) simulateRouting(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeRoutingRead); err != nil {
		return err
	}
	var req routingSimulateRequest
	if err := httpx.DecodeLimit(w, r, &req, maxPolicyBody); err != nil {
		return err
	}
	if err := req.Payment.check(); err != nil {
		return err
	}
	if req.PolicyID != "" && !isNull(req.Document) {
		return apierr.Invalid("document", "pass either policy_id or document, not both")
	}
	sc := httpx.Scope(r)
	ctx := r.Context()
	out := SimulatedDecision{Object: "routing_decision", Simulated: true, Livemode: sc.Environment == "live"}
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		tz := ""
		if t, err := tenant.Get(ctx, tx, sc.TenantID); err == nil {
			tz = t.Timezone
		} else if !errors.Is(err, tenant.ErrNotFound) {
			return err
		}
		start := time.Now()
		rc := req.Payment.routingContext(sc.Environment, s.now(), tz)
		pol, polID, polVer, err := s.simulationPolicy(ctx, tx, sc, req.PolicyID, req.Document)
		if err != nil {
			return err
		}
		snap, err := s.snapshot(ctx, tx, sc, rc, pol)
		if err != nil {
			return err
		}
		out.Decision = routing.Evaluate(rc, pol, polID, polVer, snap, nil)
		// Personal-field results stay out of the response like they stay out of stored
		// decisions (REQ-RTE-003): the caller supplied the values and knows them.
		out.ConditionResults = nil
		out.EvaluatedAt, out.EvaluationMS = s.now(), float64(time.Since(start).Microseconds())/1000
		return nil
	})
	if err != nil {
		return err
	}
	if len(out.Candidates) > 0 {
		out.Selected = out.Candidates[0].ConnectionID
	}
	out.Explanation = explain(out.Decision)
	httpx.OK(w, out)
	return nil
}

// simulationPolicy resolves the policy to simulate: an inline document (validated like an
// activation), the active version of policy_id, or the tenant's default policy.
func (s *Service) simulationPolicy(ctx context.Context, tx db.Tx, sc db.Scope, policyID string, doc json.RawMessage) (*routing.Policy, string, int, error) {
	if !isNull(doc) {
		vin, err := s.validationInput(ctx, tx, sc)
		if err != nil {
			return nil, "", 0, err
		}
		if issues := validateDocument(doc, vin); len(issues) > 0 {
			return nil, "", 0, issuesError("routing_policy_invalid", issues)
		}
		p, _ := routing.ParsePolicy(doc)
		return p, "", 0, nil
	}
	if policyID != "" {
		if !strings.HasPrefix(policyID, ids.RoutingPolicy) {
			return nil, "", 0, apierr.Param("resource_missing", "policy_id", "no such routing policy: '%s'", policyID)
		}
		rec, err := policies.Get(ctx, tx, sc, policyID)
		if errors.Is(err, policies.ErrNotFound) {
			return nil, "", 0, apierr.Param("resource_missing", "policy_id", "no such routing policy: '%s'", policyID)
		}
		if err != nil {
			return nil, "", 0, err
		}
		if rec.ActiveVersion == nil {
			return nil, "", 0, apierr.Invalid("policy_id", "routing policy %s has no active version; pass its draft as document to simulate it", policyID)
		}
	}
	loaded, err := policies.Active(ctx, tx, sc, policyID)
	if err != nil || loaded == nil {
		return nil, "", 0, err
	}
	return loaded.Policy, loaded.ID, loaded.Version, nil
}

// snapshot builds the routing snapshot the payment engine would use (payments.Engine.snapshot).
func (s *Service) snapshot(ctx context.Context, tx db.Tx, sc db.Scope, rc routing.Context, pol *routing.Policy) (routing.Snapshot, error) {
	conns, err := s.reg.ListScope(ctx, tx, sc)
	if err != nil {
		return routing.Snapshot{}, err
	}
	known := map[string]bool{}
	for _, c := range conns {
		known[c.ID] = true
	}
	snap := routing.Snapshot{Connections: s.reg.RoutingInfo(ctx, conns), Counters: map[string]routing.Counter{},
		Enterprise: s.isEnterprise()}
	if s.mon != nil {
		h, st := s.mon.RoutingSnapshot()
		snap.Health, snap.Stats = map[string]map[sdk.MethodType]routing.HealthEntry{}, map[string]routing.SegmentStats{}
		for id, v := range h {
			if known[id] {
				snap.Health[id] = v
			}
		}
		for k, v := range st {
			if id, _, _ := strings.Cut(k, "|"); known[id] {
				snap.Stats[k] = v
			}
		}
	}
	rows, err := tx.Query(ctx, `SELECT connection_id, count, amount FROM routing_counters WHERE tenant_id=$1 AND environment=$2 AND day=$3`,
		sc.TenantID, sc.Environment, rc.Now.Format("2006-01-02"))
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var id string
		var c routing.Counter
		if err := rows.Scan(&id, &c.Count, &c.Amount); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Counters[id] = c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return snap, err
	}
	if pol != nil && pol.Defaults.StickyBy == "customer.id" && rc.CustomerID != "" {
		err := tx.QueryRow(ctx, `SELECT connection_id FROM sticky_routes WHERE tenant_id=$1 AND environment=$2 AND customer_id=$3
			AND method_type=$4 AND updated_at > $5`, sc.TenantID, sc.Environment, rc.CustomerID, string(rc.MethodType),
			rc.Now.Add(-pol.StickyTTL())).Scan(&snap.StickyConnection)
		if err != nil && !errors.Is(db.NotFound(err), db.ErrNotFound) {
			return snap, err
		}
	}
	return snap, nil
}

// explain renders a decision as short sentences for people (04 §4.11.2 "candidates and
// explanation").
func explain(d routing.Decision) []string {
	var out []string
	switch {
	case d.PolicyID != "":
		out = append(out, fmt.Sprintf("policy %s version %d: rule %q matched, strategy %s", d.PolicyID, d.PolicyVersion, d.MatchedRule, d.Strategy))
	case d.MatchedRule != "":
		out = append(out, fmt.Sprintf("inline policy document: rule %q matched, strategy %s", d.MatchedRule, d.Strategy))
	default:
		out = append(out, fmt.Sprintf("no routing policy applies: strategy %s over all eligible connections in creation order", d.Strategy))
	}
	if d.ForcedByRequest {
		out = append(out, "the connection was forced by the request")
	}
	for _, c := range d.Candidates {
		line := fmt.Sprintf("#%d %s (%s), breaker %s", c.Rank, c.ConnectionID, c.Provider, c.Health)
		if c.EstimatedFee != nil {
			line += fmt.Sprintf(", estimated fee %d", *c.EstimatedFee)
		}
		if c.Score != nil {
			line += fmt.Sprintf(", score %.4f", *c.Score)
		}
		out = append(out, line)
	}
	for _, x := range d.Excluded {
		out = append(out, fmt.Sprintf("%s excluded: %s", x.ConnectionID, x.Reason))
	}
	if len(d.Candidates) == 0 {
		out = append(out, "no eligible connection: a payment would fail with routing_no_eligible_provider")
	}
	if d.RandomDraw != nil {
		out = append(out, fmt.Sprintf("weighted draw %.6f (derived from the payment id)", *d.RandomDraw))
	}
	out = append(out, d.Notes...)
	return out
}
