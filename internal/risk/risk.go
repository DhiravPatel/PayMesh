// Package risk implements the rules-based risk engine evaluated before routing (spec 02
// §2.3.11, 06 §6.10). PayMesh does not claim fraud-detection quality: it gives merchants a place
// to apply their own policy. Evaluation is bounded (default 50 ms); on timeout or error the
// tenant's fail_mode decides (open → allow, closed → block).
package risk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/routing"
)

// Outcomes.
const (
	Allow  = "allow"
	Review = "review"
	Block  = "block"
)

func severity(o string) int {
	switch o {
	case Block:
		return 2
	case Review:
		return 1
	}
	return 0
}

// Fail modes.
const (
	FailOpen   = "open"
	FailClosed = "closed"
)

// Rule is one risk rule.
type Rule struct {
	ID      string             `json:"id"`
	When    *routing.Condition `json:"when"`
	Action  string             `json:"action"`
	Reason  string             `json:"reason,omitempty"`
	Enabled *bool              `json:"enabled,omitempty"`
	// Score is added to the outcome score when the rule matches (0–100 scale, informational).
	Score int `json:"score,omitempty"`
}

// RuleSet is the tenant/environment's risk configuration.
type RuleSet struct {
	Rules    []Rule `json:"rules"`
	FailMode string `json:"fail_mode,omitempty"`
	// TimeoutMS bounds evaluation including fact lookups and the external provider.
	TimeoutMS int `json:"timeout_ms,omitempty"`
	// ExposeRuleID controls whether the matched rule ID is returned to API callers in
	// risk_blocked error details (04 §4.12).
	ExposeRuleID bool `json:"expose_rule_id,omitempty"`
}

// Parse decodes a rule set strictly.
func Parse(b []byte) (*RuleSet, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var rs RuleSet
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("risk rules: %w", err)
	}
	return &rs, nil
}

// Timeout returns the evaluation bound.
func (rs *RuleSet) Timeout() time.Duration {
	if rs == nil || rs.TimeoutMS <= 0 {
		return 50 * time.Millisecond
	}
	return time.Duration(min(rs.TimeoutMS, 2000)) * time.Millisecond
}

// Mode returns the fail mode (default open).
func (rs *RuleSet) Mode() string {
	if rs != nil && rs.FailMode == FailClosed {
		return FailClosed
	}
	return FailOpen
}

// WithDefaultMode returns rs with the tenant's risk_fail_mode when rs names none of its own
// (02 §2.3.1).
func (rs *RuleSet) WithDefaultMode(mode string) *RuleSet {
	if mode == "" || (rs != nil && rs.FailMode != "") {
		return rs
	}
	out := RuleSet{}
	if rs != nil {
		out = *rs
	}
	out.FailMode = mode
	return &out
}

// Validate lists every problem in a rule set.
func Validate(rs *RuleSet) []routing.Issue {
	var issues []routing.Issue
	if rs == nil {
		return []routing.Issue{{Code: "invalid_document", Message: "rule set required"}}
	}
	if rs.FailMode != "" && rs.FailMode != FailOpen && rs.FailMode != FailClosed {
		issues = append(issues, routing.Issue{Path: "fail_mode", Code: "invalid_value", Message: "fail_mode must be open or closed"})
	}
	if rs.TimeoutMS < 0 || rs.TimeoutMS > 2000 {
		issues = append(issues, routing.Issue{Path: "timeout_ms", Code: "out_of_range", Message: "timeout_ms must be within 0..2000"})
	}
	if len(rs.Rules) > 500 {
		issues = append(issues, routing.Issue{Path: "rules", Code: "too_many_rules", Message: "at most 500 risk rules"})
	}
	seen := map[string]bool{}
	for i, r := range rs.Rules {
		p := fmt.Sprintf("rules[%d]", i)
		if r.ID == "" {
			issues = append(issues, routing.Issue{Path: p + ".id", Code: "required", Message: "rule id is required"})
		} else if seen[r.ID] {
			issues = append(issues, routing.Issue{Path: p + ".id", Code: "duplicate", Message: fmt.Sprintf("duplicate rule id %q", r.ID)})
		}
		seen[r.ID] = true
		switch r.Action {
		case Allow, Review, Block:
		default:
			issues = append(issues, routing.Issue{Path: p + ".action", Code: "invalid_value", Message: "action must be allow, review or block"})
		}
		issues = append(issues, routing.ValidateRiskCondition(p+".when", r.When)...)
		r.When.Walk(func(l *routing.Condition) {
			if strings.HasPrefix(l.Field, "velocity.") {
				if _, err := ParseVelocityField(l.Field); err != nil {
					issues = append(issues, routing.Issue{Path: p + ".when", Code: "unknown_field", Message: err.Error()})
				}
			}
		})
	}
	return issues
}

// Input is everything a risk evaluation may look at. Personal fields are used only in memory;
// decisions record rule IDs, never values.
type Input struct {
	TenantID    string
	Environment sdk.Environment
	PaymentID   string
	Routing     routing.Context // amount, currency, method, card, customer.id, metadata, ...
	VPA         string
	Email       string
	Phone       string
	IP          string
	IPCountry   string
	Billing     string // billing country
	CardFP      string // provider-supplied card fingerprint only
}

// Velocity metrics, dimensions and windows (06 §6.10).
var (
	velocityMetrics    = map[string]bool{"attempts": true, "amount": true}
	velocityDimensions = map[string]bool{"customer": true, "email": true, "phone": true, "vpa": true, "ip": true, "card": true}
	velocityWindows    = map[string]time.Duration{"10m": 10 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour}
)

// MaxVelocityWindow is the longest window a velocity rule may use. During a pepper rotation the
// previous pepper must stay configured at least this long, or counters lose the events
// recorded under it (PGFacts.PreviousPepper).
func MaxVelocityWindow() time.Duration {
	var longest time.Duration
	for _, w := range velocityWindows {
		longest = max(longest, w)
	}
	return longest
}

// VelocityField is a parsed velocity.<metric>.<dimension>.<window> field.
type VelocityField struct {
	Metric    string
	Dimension string
	Window    time.Duration
	Raw       string
}

// ParseVelocityField parses e.g. "velocity.attempts.customer.10m".
func ParseVelocityField(f string) (VelocityField, error) {
	parts := strings.Split(f, ".")
	if len(parts) != 4 || parts[0] != "velocity" {
		return VelocityField{}, fmt.Errorf("velocity field %q must be velocity.<attempts|amount>.<dimension>.<10m|1h|24h>", f)
	}
	w, ok := velocityWindows[parts[3]]
	if !velocityMetrics[parts[1]] || !velocityDimensions[parts[2]] || !ok {
		return VelocityField{}, fmt.Errorf("unknown velocity field %q", f)
	}
	return VelocityField{Metric: parts[1], Dimension: parts[2], Window: w, Raw: f}, nil
}

// DimensionValue returns the raw value of a velocity dimension for an input ("" if absent).
func (in *Input) DimensionValue(dim string) string {
	switch dim {
	case "customer":
		return in.Routing.CustomerID
	case "email":
		return strings.ToLower(strings.TrimSpace(in.Email))
	case "phone":
		return normalizePhone(in.Phone)
	case "vpa":
		return strings.ToLower(strings.TrimSpace(in.VPA))
	case "ip":
		return strings.TrimSpace(in.IP)
	case "card":
		return in.CardFP
	}
	return ""
}

func normalizePhone(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= '0' && r <= '9' || (r == '+' && b.Len() == 0) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// KeyHash hashes a dimension value for storage in velocity counters: counters never hold raw
// personal data. pepper is the deployment secret pepper.
func KeyHash(pepper []byte, dim, value string) string {
	h := sha256.New()
	h.Write(pepper)
	h.Write([]byte{0})
	h.Write([]byte(dim))
	h.Write([]byte{0})
	h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))
}

// ListRef is an in_list lookup a rule set needs.
type ListRef struct {
	List  string
	Field string
	Value string
}

// Facts supplies velocity counts and list membership (PostgreSQL in production).
type Facts interface {
	// Velocity returns the attempt count or amount sum for (dimension, value) over window,
	// in the given currency for amounts.
	Velocity(ctx context.Context, tenantID string, env sdk.Environment, f VelocityField, value, currency string) (int64, error)
	// InList reports membership; ok=false if the list does not exist.
	InList(ctx context.Context, tenantID string, env sdk.Environment, list, field, value string) (member, ok bool, err error)
}

// Provider is an external risk provider (06 §6.10).
type Provider interface {
	Assess(ctx context.Context, in ProviderInput) (ProviderOutcome, error)
}

// ProviderInput is what PayMesh sends to an external provider (no PAN, no secrets).
type ProviderInput struct {
	PaymentID   string          `json:"payment_id"`
	Environment sdk.Environment `json:"environment"`
	Amount      int64           `json:"amount"`
	Currency    string          `json:"currency"`
	Method      sdk.MethodType  `json:"payment_method_type"`
	CardBIN     string          `json:"card_bin,omitempty"`
	CardCountry string          `json:"card_issuer_country,omitempty"`
	CustomerID  string          `json:"customer_id,omitempty"`
	Email       string          `json:"email,omitempty"`
	Phone       string          `json:"phone,omitempty"`
	IP          string          `json:"ip,omitempty"`
	Metadata    map[string]any  `json:"metadata,omitempty"`
}

// ProviderOutcome is the provider's answer.
type ProviderOutcome struct {
	Outcome string   `json:"outcome"`
	Score   int      `json:"score"`
	Reasons []string `json:"reasons,omitempty"`
}

// Decision is the result stored with the payment and the routing decision.
type Decision struct {
	Outcome        string   `json:"outcome"`
	Score          int      `json:"score"`
	RuleID         string   `json:"rule_id,omitempty"` // most severe matched rule
	Reason         string   `json:"reason,omitempty"`
	MatchedRules   []string `json:"matched_rules,omitempty"`
	RulesEvaluated int      `json:"rules_evaluated"`
	ProviderUsed   bool     `json:"provider_used,omitempty"`
	FailedOpen     bool     `json:"failed_open,omitempty"`
	FailedClosed   bool     `json:"failed_closed,omitempty"`
	Error          string   `json:"error,omitempty"`
	DurationMS     float64  `json:"duration_ms"`
}

// Engine evaluates rule sets.
type Engine struct {
	Facts    Facts
	Provider Provider // optional
	Now      func() time.Time
}

// ErrTimeout is reported when evaluation exceeds the bound.
var ErrTimeout = errors.New("risk evaluation timed out")

// Assess evaluates rules (and the external provider when configured). It never returns an
// error: failures are converted per fail_mode and recorded in the decision.
func (e *Engine) Assess(ctx context.Context, rs *RuleSet, in Input) Decision {
	start := time.Now()
	d, err := e.assess(ctx, rs, in)
	if err != nil {
		mode := rs.Mode()
		d = Decision{Outcome: Allow, RulesEvaluated: d.RulesEvaluated, Error: err.Error()}
		if mode == FailClosed {
			d.Outcome, d.FailedClosed, d.Reason = Block, true, "risk_unavailable"
		} else {
			d.FailedOpen = true
		}
	}
	d.DurationMS = float64(time.Since(start).Microseconds()) / 1000
	return d
}

func (e *Engine) assess(parent context.Context, rs *RuleSet, in Input) (Decision, error) {
	if rs == nil {
		rs = &RuleSet{}
	}
	ctx, cancel := context.WithTimeout(parent, rs.Timeout())
	defer cancel()

	type res struct {
		facts *factSet
		err   error
	}
	ch := make(chan res, 1)
	go func() {
		f, err := e.gather(ctx, rs, &in)
		ch <- res{f, err}
	}()
	var facts *factSet
	select {
	case r := <-ch:
		if r.err != nil {
			return Decision{}, r.err
		}
		facts = r.facts
	case <-ctx.Done():
		return Decision{}, ErrTimeout
	}

	d := Decision{Outcome: Allow}
	r := resolver{in: &in, facts: facts}
	for _, rule := range rs.Rules {
		if rule.Enabled != nil && !*rule.Enabled {
			continue
		}
		d.RulesEvaluated++
		if !routing.Match(rule.When, r) {
			continue
		}
		d.MatchedRules = append(d.MatchedRules, rule.ID)
		d.Score = min(100, d.Score+rule.Score)
		if severity(rule.Action) > severity(d.Outcome) {
			d.Outcome, d.RuleID, d.Reason = rule.Action, rule.ID, rule.Reason
		}
	}
	if e.Provider != nil && d.Outcome != Block {
		po, err := e.Provider.Assess(ctx, ProviderInput{PaymentID: in.PaymentID, Environment: in.Environment,
			Amount: in.Routing.Amount, Currency: in.Routing.Currency, Method: in.Routing.MethodType,
			CardBIN: in.Routing.CardBIN, CardCountry: in.Routing.CardCountry, CustomerID: in.Routing.CustomerID,
			Email: in.Email, Phone: in.Phone, IP: in.IP})
		if err != nil {
			if ctx.Err() != nil {
				return d, ErrTimeout
			}
			return d, fmt.Errorf("risk provider: %w", err)
		}
		d.ProviderUsed = true
		switch po.Outcome {
		case Allow, Review, Block:
		default:
			return d, fmt.Errorf("risk provider returned invalid outcome %q", po.Outcome)
		}
		d.Score = max(d.Score, min(100, max(0, po.Score)))
		if severity(po.Outcome) > severity(d.Outcome) {
			d.Outcome, d.RuleID = po.Outcome, "external_provider"
			if len(po.Reasons) > 0 {
				d.Reason = po.Reasons[0]
			}
		}
	}
	return d, nil
}

type factSet struct {
	velocity map[string]int64
	lists    map[[2]string]listResult // (list, value) → membership
}

type listResult struct{ member, ok bool }

// gather fetches only the facts the enabled rules reference.
func (e *Engine) gather(ctx context.Context, rs *RuleSet, in *Input) (*factSet, error) {
	fs := &factSet{velocity: map[string]int64{}, lists: map[[2]string]listResult{}}
	r := resolver{in: in}
	for _, rule := range rs.Rules {
		if rule.Enabled != nil && !*rule.Enabled {
			continue
		}
		var err error
		rule.When.Walk(func(l *routing.Condition) {
			if err != nil {
				return
			}
			if vf, perr := ParseVelocityField(l.Field); perr == nil {
				if _, done := fs.velocity[vf.Raw]; done {
					return
				}
				v := in.DimensionValue(vf.Dimension)
				if v == "" {
					return // absent dimension: field absent
				}
				if e.Facts == nil {
					err = errors.New("velocity rules need a fact store")
					return
				}
				n, ferr := e.Facts.Velocity(ctx, in.TenantID, in.Environment, vf, v, in.Routing.Currency)
				if ferr != nil {
					err = ferr
					return
				}
				fs.velocity[vf.Raw] = n
				return
			}
			if l.Op == "in_list" {
				list, _ := l.Value.(string)
				val, ok, _ := r.Field(l.Field)
				s := fmt.Sprint(val)
				if !ok || s == "" {
					return
				}
				key := [2]string{list, l.Field + "\x00" + s}
				if _, done := fs.lists[key]; done {
					return
				}
				if e.Facts == nil {
					err = errors.New("list rules need a fact store")
					return
				}
				m, okl, ferr := e.Facts.InList(ctx, in.TenantID, in.Environment, list, l.Field, s)
				if ferr != nil {
					err = ferr
					return
				}
				fs.lists[key] = listResult{m, okl}
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return fs, nil
}

// resolver adds risk fields to routing fields.
type resolver struct {
	in    *Input
	facts *factSet
}

func (r resolver) Field(name string) (any, bool, bool) {
	s := func(v string) (any, bool, bool) { return v, v != "", false }
	switch name {
	case "upi.vpa":
		return s(strings.ToLower(r.in.VPA))
	case "customer.email":
		return s(strings.ToLower(r.in.Email))
	case "customer.email_domain":
		if _, dom, ok := strings.Cut(strings.ToLower(r.in.Email), "@"); ok {
			return dom, true, false
		}
		return nil, false, false
	case "customer.phone":
		return s(normalizePhone(r.in.Phone))
	case "ip":
		return s(r.in.IP)
	case "ip_country":
		return s(strings.ToUpper(r.in.IPCountry))
	case "billing.country":
		return s(strings.ToUpper(r.in.Billing))
	case "card.fingerprint":
		return s(r.in.CardFP)
	case "geo_mismatch":
		if r.in.IPCountry == "" || r.in.Billing == "" {
			return nil, false, false
		}
		return !strings.EqualFold(r.in.IPCountry, r.in.Billing), true, false
	}
	if strings.HasPrefix(name, "velocity.") {
		if r.facts == nil {
			return nil, false, false
		}
		v, ok := r.facts.velocity[name]
		return v, ok, false
	}
	return r.in.Routing.Field(name)
}

func (r resolver) InList(list string, value any) (bool, bool) {
	if r.facts == nil {
		return false, false
	}
	s := fmt.Sprint(value)
	for k, v := range r.facts.lists {
		if k[0] == list && strings.HasSuffix(k[1], "\x00"+s) {
			return v.member, v.ok
		}
	}
	return false, false
}

// Entry kinds for blocklists/allowlists (02 §2.3.11: VPAs, email domains, IP ranges, card BINs —
// BIN only, never PAN).
const (
	KindVPA         = "vpa"
	KindEmail       = "email"
	KindEmailDomain = "email_domain"
	KindPhone       = "phone"
	KindIP          = "ip" // single address or CIDR
	KindBIN         = "card_bin"
	KindCustomer    = "customer_id"
	KindCountry     = "country"
	KindFingerprint = "card_fingerprint"
)

// NormalizeEntry validates and canonicalises a list entry value for its kind.
func NormalizeEntry(kind, value string) (string, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", errors.New("value required")
	}
	if len(v) > 256 {
		return "", errors.New("value too long")
	}
	switch kind {
	case KindVPA:
		v = strings.ToLower(v)
		if !strings.Contains(v, "@") {
			return "", errors.New("vpa must look like name@handle")
		}
	case KindEmail:
		v = strings.ToLower(v)
		if !strings.Contains(v, "@") {
			return "", errors.New("invalid email")
		}
	case KindEmailDomain:
		v = strings.TrimPrefix(strings.ToLower(v), "@")
		if !strings.Contains(v, ".") {
			return "", errors.New("invalid domain")
		}
	case KindPhone:
		v = normalizePhone(v)
		if len(strings.TrimPrefix(v, "+")) < 6 {
			return "", errors.New("invalid phone")
		}
	case KindIP:
		if p, err := netip.ParsePrefix(v); err == nil {
			return p.Masked().String(), nil
		}
		a, err := netip.ParseAddr(v)
		if err != nil {
			return "", errors.New("invalid IP address or CIDR range")
		}
		return netip.PrefixFrom(a, a.BitLen()).String(), nil
	case KindBIN:
		if len(v) < 6 || len(v) > 8 {
			return "", errors.New("card BIN must be 6–8 digits (never a full card number)")
		}
		for _, r := range v {
			if r < '0' || r > '9' {
				return "", errors.New("card BIN must be digits")
			}
		}
	case KindCountry:
		v = strings.ToUpper(v)
		if len(v) != 2 {
			return "", errors.New("country must be ISO 3166-1 alpha-2")
		}
	case KindCustomer, KindFingerprint:
	default:
		return "", fmt.Errorf("unknown list kind %q", kind)
	}
	if sdk.ContainsPAN(v) {
		return "", errors.New("list entries must never contain card numbers")
	}
	return v, nil
}

// EntryMatches reports whether a normalised entry matches a value of the list's kind.
func EntryMatches(kind, entry, value string) bool {
	switch kind {
	case KindIP:
		p, err := netip.ParsePrefix(entry)
		if err != nil {
			return false
		}
		a, err := netip.ParseAddr(strings.TrimSpace(value))
		return err == nil && p.Contains(a.Unmap())
	case KindBIN:
		return strings.HasPrefix(value, entry)
	case KindEmailDomain:
		v := strings.ToLower(value)
		if _, d, ok := strings.Cut(v, "@"); ok {
			v = d
		}
		return v == entry || strings.HasSuffix(v, "."+entry)
	case KindPhone:
		return normalizePhone(value) == entry
	case KindCountry:
		return strings.EqualFold(value, entry)
	}
	return strings.EqualFold(strings.TrimSpace(value), entry)
}
