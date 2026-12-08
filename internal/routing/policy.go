// Package routing implements the routing policy language, hard eligibility filter, health
// filter, strategies, caps/stickiness and the routing decision record (spec chapter 06).
// Evaluate is a pure function of its inputs (REQ-RTE-001): no I/O inside evaluation.
package routing

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Policy is a routing policy document (06 §6.3).
type Policy struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Defaults    Defaults  `json:"defaults"`
	Rules       []Rule    `json:"rules"`
	Fallback    *Strategy `json:"fallback,omitempty"`
}

// Defaults apply to every rule.
type Defaults struct {
	MaxAttempts   int            `json:"max_attempts,omitempty"`
	Failover      FailoverPolicy `json:"failover"`
	StickyBy      string         `json:"sticky_by,omitempty"`  // "customer.id"
	StickyTTL     string         `json:"sticky_ttl,omitempty"` // e.g. "720h"
	HalfOpenShare float64        `json:"half_open_share,omitempty"`
}

// FailoverPolicy configures failover. Routing never enables an unsafe failover: these knobs
// only restrict what the state-aware procedure allows (06 §6.1).
type FailoverPolicy struct {
	Enabled                *bool    `json:"enabled,omitempty"`
	OnCodes                []string `json:"on_codes,omitempty"`
	AfterCustomerAction    bool     `json:"after_customer_action,omitempty"`
	AllowParallelOnUnknown bool     `json:"allow_parallel_on_unknown,omitempty"`
	SameConnectionRetry    bool     `json:"same_connection_retry,omitempty"`
}

// IsEnabled defaults to true.
func (f FailoverPolicy) IsEnabled() bool { return f.Enabled == nil || *f.Enabled }

// Codes returns the failover-eligible codes (default set when empty).
func (f FailoverPolicy) Codes() map[sdk.FailureCode]bool {
	out := map[sdk.FailureCode]bool{}
	if len(f.OnCodes) == 0 {
		for _, c := range []sdk.FailureCode{sdk.FailProviderUnavailable, sdk.FailProviderRateLimited,
			sdk.FailUPIBankUnavailable, sdk.FailNetbankingBankUnavailable, sdk.FailAmountLimitExceeded,
			sdk.FailNotFoundAtProvider, sdk.FailProviderConfiguration} {
			out[c] = true
		}
		return out
	}
	for _, c := range f.OnCodes {
		out[sdk.FailureCode(c)] = true
	}
	return out
}

// Rule is one policy rule: first matching rule wins.
type Rule struct {
	ID       string     `json:"id"`
	When     *Condition `json:"when,omitempty"`
	Strategy Strategy   `json:"strategy"`
}

// Strategy types (06 §6.3.2).
const (
	StrategyPriority        = "priority"
	StrategyWeighted        = "weighted"
	StrategyLowestCost      = "lowest_cost"
	StrategyBestSuccessRate = "best_success_rate"
	StrategyHybrid          = "hybrid"
	StrategyFixed           = "fixed"
)

// Strategy orders the candidate set.
type Strategy struct {
	Type        string         `json:"type"`
	Connections ConnectionSet  `json:"connections,omitempty"`
	Weights     map[string]int `json:"weights,omitempty"`
	Ramp        []RampStep     `json:"ramp,omitempty"`
	// Hybrid (Enterprise): score = w_success·sr − w_cost·cost_norm − w_latency·latency_norm.
	HybridWeights *HybridWeights `json:"hybrid_weights,omitempty"`
	// Cap limits daily amount/count (06 §6.5): one cap for every connection, or a cap per
	// connection id. Caps is the per-connection form under its older name; it wins where both
	// name a connection.
	Cap  CapSet         `json:"cap,omitzero"`
	Caps map[string]Cap `json:"caps,omitempty"`
	// StickyBy and StickyTTL override the policy's defaults for this strategy (06 §6.5).
	StickyBy  string `json:"sticky_by,omitempty"`
	StickyTTL string `json:"sticky_ttl,omitempty"`
}

// CapSet is a strategy's cap field: {"daily_amount": …, "daily_count": …} for every
// connection, or {"conn_a": {"daily_amount": …}}.
type CapSet struct {
	All  *Cap
	ByID map[string]Cap
}

// IsZero reports an absent cap (omitzero).
func (c CapSet) IsZero() bool { return c.All == nil && c.ByID == nil }

// UnmarshalJSON implements json.Unmarshaler.
func (c *CapSet) UnmarshalJSON(b []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return fmt.Errorf("cap must be an object: %w", err)
	}
	*c = CapSet{}
	if keys == nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	_, amount := keys["daily_amount"]
	_, count := keys["daily_count"]
	if amount || count {
		return dec.Decode(&c.All)
	}
	return dec.Decode(&c.ByID)
}

// MarshalJSON implements json.Marshaler.
func (c CapSet) MarshalJSON() ([]byte, error) {
	if c.All != nil {
		return json.Marshal(c.All)
	}
	return json.Marshal(c.ByID)
}

// CapFor returns the cap of a connection under this strategy.
func (s *Strategy) CapFor(connectionID string) Cap {
	if s == nil {
		return Cap{}
	}
	if c, ok := s.Caps[connectionID]; ok {
		return c
	}
	if c, ok := s.Cap.ByID[connectionID]; ok {
		return c
	}
	if s.Cap.All != nil {
		return *s.Cap.All
	}
	return Cap{}
}

// RampStep switches weights at a time (gradual migration between providers).
type RampStep struct {
	At      string         `json:"at"` // RFC 3339 date or date-time
	Weights map[string]int `json:"weights"`
}

// HybridWeights are merchant-set weights for the hybrid strategy.
type HybridWeights struct {
	Success float64 `json:"success"`
	Cost    float64 `json:"cost"`
	Latency float64 `json:"latency"`
}

// Cap limits daily volume on a connection.
type Cap struct {
	DailyAmount int64 `json:"daily_amount,omitempty"`
	DailyCount  int64 `json:"daily_count,omitempty"`
}

// ConnectionSet is either an explicit ordered list or "all_eligible".
type ConnectionSet struct {
	All bool
	IDs []string
}

// UnmarshalJSON accepts ["conn_a", ...] or "all_eligible".
func (c *ConnectionSet) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s != "all_eligible" {
			return fmt.Errorf(`connections must be a list or "all_eligible", got %q`, s)
		}
		c.All = true
		return nil
	}
	return json.Unmarshal(b, &c.IDs)
}

// MarshalJSON renders the set.
func (c ConnectionSet) MarshalJSON() ([]byte, error) {
	if c.All {
		return []byte(`"all_eligible"`), nil
	}
	if c.IDs == nil {
		return []byte("[]"), nil
	}
	return json.Marshal(c.IDs)
}

// WeightsAt returns the effective weights at time now (ramp schedule).
func (s Strategy) WeightsAt(now time.Time) map[string]int {
	w := s.Weights
	steps := append([]RampStep(nil), s.Ramp...)
	sort.SliceStable(steps, func(i, j int) bool { // by instant: the offsets may differ
		a, _ := parseRampTime(steps[i].At)
		b, _ := parseRampTime(steps[j].At)
		return a.Before(b)
	})
	for _, st := range steps {
		t, err := parseRampTime(st.At)
		if err == nil && !now.Before(t) {
			w = st.Weights
		}
	}
	return w
}

func parseRampTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", s)
}

// ConnectionIDs returns the explicit connection IDs a strategy references.
func (s Strategy) ConnectionIDs() []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range s.Connections.IDs {
		add(id)
	}
	keys := make([]string, 0, len(s.Weights))
	for id := range s.Weights {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	for _, id := range keys {
		add(id)
	}
	for _, r := range s.Ramp {
		for id := range r.Weights {
			add(id)
		}
	}
	return out
}

// ParsePolicy decodes a policy document strictly (unknown fields rejected).
func ParsePolicy(b []byte) (*Policy, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("policy document: %w", err)
	}
	return &p, nil
}

// SHA256 returns the canonical document hash stored with each version.
func SHA256(doc []byte) []byte {
	var v any
	if err := json.Unmarshal(doc, &v); err == nil {
		if c, err := json.Marshal(v); err == nil { // encoding/json sorts map keys
			doc = c
		}
	}
	h := sha256.Sum256(doc)
	return h[:]
}

// MaxAttempts returns the effective attempt budget for a strategy.
func (p *Policy) MaxAttempts(strategyType string) int {
	if strategyType == StrategyFixed {
		return 1
	}
	if p == nil || p.Defaults.MaxAttempts <= 0 {
		return 3
	}
	return p.Defaults.MaxAttempts
}

// defaultStickyTTL applies when a sticky strategy names no sticky_ttl.
const defaultStickyTTL = 30 * 24 * time.Hour

// sticky returns the stickiness of a strategy: its own fields, then the policy's defaults.
func (p *Policy) sticky(s *Strategy) (on bool, ttl time.Duration) {
	if p == nil || s == nil {
		return false, 0
	}
	by, raw := p.Defaults.StickyBy, p.Defaults.StickyTTL
	if s.StickyBy != "" {
		by = s.StickyBy
	}
	if s.StickyTTL != "" {
		raw = s.StickyTTL
	}
	if by != "customer.id" {
		return false, 0
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return true, d
	}
	return true, defaultStickyTTL
}

// MaxStickyTTL is the longest stickiness any strategy of the policy uses, 0 when none is
// sticky: how far back the customer's last successful connection has to be looked up.
func (p *Policy) MaxStickyTTL() time.Duration {
	if p == nil {
		return 0
	}
	_, longest := p.sticky(p.Fallback)
	for i := range p.Rules {
		if _, ttl := p.sticky(&p.Rules[i].Strategy); ttl > longest {
			longest = ttl
		}
	}
	return longest
}

// StrategyOf returns the strategy of a decision's matched_rule (nil when the policy no longer
// has it).
func (p *Policy) StrategyOf(matchedRule string) *Strategy {
	if p == nil {
		return nil
	}
	for i := range p.Rules {
		if p.Rules[i].ID == matchedRule {
			return &p.Rules[i].Strategy
		}
	}
	if matchedRule == "fallback" {
		return p.Fallback
	}
	return nil
}

// UsesField reports whether a rule condition reads the field.
func (p *Policy) UsesField(name string) bool {
	if p == nil {
		return false
	}
	for i := range p.Rules {
		if p.Rules[i].When.UsesField(name) {
			return true
		}
	}
	return false
}

// UsesField reports whether the condition reads the field.
func (c *Condition) UsesField(name string) bool {
	found := false
	c.Walk(func(leaf *Condition) { found = found || leaf.Field == name })
	return found
}
