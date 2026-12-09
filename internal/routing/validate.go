package routing

import (
	"fmt"
	"sort"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Issue is one validation problem.
type Issue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidationInput gives validation the tenant/environment's connections.
type ValidationInput struct {
	Connections []ConnectionInfo
	Enterprise  bool
}

// Validate checks a policy for activation (06 §6.3.3). It lists every issue.
func Validate(p *Policy, in ValidationInput) []Issue {
	var issues []Issue
	add := func(path, code, format string, a ...any) {
		issues = append(issues, Issue{Path: path, Code: code, Message: fmt.Sprintf(format, a...)})
	}
	if p == nil {
		return []Issue{{Path: "", Code: "invalid_document", Message: "policy document required"}}
	}
	if strings.TrimSpace(p.Name) == "" {
		add("name", "required", "name is required")
	}
	if len(p.Rules) > 200 {
		add("rules", "too_many_rules", "at most 200 rules per policy, got %d", len(p.Rules))
	}
	if p.Defaults.MaxAttempts < 0 || p.Defaults.MaxAttempts > 10 {
		add("defaults.max_attempts", "out_of_range", "max_attempts must be between 1 and 10")
	}
	for i, c := range p.Defaults.Failover.OnCodes {
		if !sdk.FailureCode(c).Known() {
			add(fmt.Sprintf("defaults.failover.on_codes[%d]", i), "unknown_failure_code", "unknown failure code %q", c)
		}
		if sdk.FailureCode(c) == sdk.FailUnknown {
			add(fmt.Sprintf("defaults.failover.on_codes[%d]", i), "unsafe_failover_code", "unmapped codes are never failover-eligible (REQ-ERR-002)")
		}
	}
	validateSticky("defaults", p.Defaults.StickyBy, p.Defaults.StickyTTL, add)
	if p.Defaults.HalfOpenShare < 0 || p.Defaults.HalfOpenShare > 0.5 {
		add("defaults.half_open_share", "out_of_range", "half_open_share must be within [0, 0.5]")
	}

	byID := map[string]ConnectionInfo{}
	for _, c := range in.Connections {
		byID[c.ID] = c
	}
	seenRule := map[string]bool{}
	for i := range p.Rules {
		r := &p.Rules[i]
		path := fmt.Sprintf("rules[%d]", i)
		if r.ID == "" {
			add(path+".id", "required", "rule id is required")
		} else if seenRule[r.ID] {
			add(path+".id", "duplicate", "duplicate rule id %q", r.ID)
		}
		seenRule[r.ID] = true
		if r.When != nil {
			if r.When.depth() > 5 { // depth counts leaves as 1: max nesting 4 combinators
				add(path+".when", "too_deep", "maximum condition nesting depth is 4")
			}
			r.When.checkNodes(path+".when", add)
			r.When.leaves(path+".when", func(lp string, leaf *Condition) {
				validateLeaf(lp, leaf, add, false)
			})
			if neverMatches(r.When) {
				add(path+".when", "rule_never_matches", "rule %q can never match", r.ID)
			}
		}
		validateStrategy(path+".strategy", &r.Strategy, byID, in.Enterprise, add)
	}
	if p.Fallback != nil {
		validateStrategy("fallback", p.Fallback, byID, in.Enterprise, add)
	} else {
		// Static coverage: every (method, currency) enabled on the tenant must be matched by
		// some rule (three-valued: rules depending on other fields count as possibly matching).
		pairs := map[[2]string]bool{}
		for _, c := range in.Connections {
			if c.Status != "active" {
				continue
			}
			for m := range c.EnabledMethods {
				for _, cur := range c.Currencies {
					pairs[[2]string{string(m), cur}] = true
				}
			}
		}
		keys := make([][2]string, 0, len(pairs))
		for k := range pairs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
		for _, k := range keys {
			covered := false
			for i := range p.Rules {
				if p.Rules[i].When == nil || p.Rules[i].When.eval(&evalCtx{r: pairResolver{k[0], k[1]}}, "") != triFalse {
					covered = true
					break
				}
			}
			if !covered {
				add("fallback", "uncovered_method_currency", "no rule and no fallback for method %s in %s", k[0], k[1])
			}
		}
	}
	return issues
}

func validateLeaf(path string, leaf *Condition, add func(string, string, string, ...any), risk bool) {
	if leaf.Field == "" || leaf.Op == "" {
		add(path, "invalid_condition", "a condition needs field and op (or all/any/not)")
		return
	}
	known := routingFields[leaf.Field] || strings.HasPrefix(leaf.Field, "metadata.")
	if risk {
		known = known || riskFields[leaf.Field] || strings.HasPrefix(leaf.Field, "velocity.")
	}
	if !known {
		add(path+".field", "unknown_field", "unknown condition field %q", leaf.Field)
	}
	if !operators[leaf.Op] || (leaf.Op == "in_list" && !risk) {
		add(path+".op", "unknown_operator", "unknown operator %q", leaf.Op)
	}
	switch leaf.Op {
	case "eq", "neq":
		if !canEqual(leaf.Field, leaf.Value) {
			add(path+".value", "invalid_value", "%s can never equal this value", leaf.Field)
		}
	case "in", "not_in":
		if asList(leaf.Value) == nil {
			add(path+".value", "invalid_value", "%s needs a list value", leaf.Op)
		}
		for i, v := range asList(leaf.Value) {
			if !canEqual(leaf.Field, v) {
				add(fmt.Sprintf("%s.value[%d]", path, i), "invalid_value", "%s can never equal this value", leaf.Field)
			}
		}
	case "between":
		if b := asList(leaf.Value); len(b) != 2 {
			add(path+".value", "invalid_value", "between needs [low, high]")
		} else if cmp, ok := compare(b[0], b[1]); !ok || cmp > 0 || !canEqual(leaf.Field, b[0]) || !canEqual(leaf.Field, b[1]) {
			add(path+".value", "invalid_value", "between needs [low, high] with low not above high")
		}
	case "prefix":
		if s, ok := leaf.Value.(string); !ok || s == "" || numericField(leaf.Field) || boolField[leaf.Field] {
			add(path+".value", "invalid_value", "prefix needs a text field and a text value")
		}
	case "gt", "gte", "lt", "lte":
		if _, ok := number(leaf.Value); !ok {
			add(path+".value", "invalid_value", "%s needs a numeric value", leaf.Op)
		}
	case "in_list":
		if s, ok := leaf.Value.(string); !ok || s == "" {
			add(path+".value", "invalid_value", "in_list needs a list name")
		}
	}
}

var boolField = map[string]bool{"is_recurring": true, "is_mandate_execution": true, "geo_mismatch": true}

func numericField(f string) bool {
	return f == "amount" || strings.HasPrefix(f, "time.") || strings.HasPrefix(f, "velocity.")
}

// canEqual reports whether a field can equal v.
func canEqual(field string, v any) bool {
	if boolField[field] {
		_, ok := v.(bool)
		return ok
	}
	if _, ok := number(v); ok {
		return true
	}
	_, ok := v.(string)
	return ok && !numericField(field)
}

// riskFields are additional fields available to risk rules (06 §6.10).
var riskFields = map[string]bool{
	"upi.vpa": true, "customer.email": true, "customer.email_domain": true, "customer.phone": true,
	"ip": true, "ip_country": true, "billing.country": true, "card.fingerprint": true,
	"geo_mismatch": true,
}

func validateStrategy(path string, s *Strategy, byID map[string]ConnectionInfo, enterprise bool, add func(string, string, string, ...any)) {
	switch s.Type {
	case StrategyPriority, StrategyWeighted, StrategyLowestCost, StrategyBestSuccessRate, StrategyFixed:
	case StrategyHybrid:
		if !enterprise {
			add(path+".type", "enterprise_only", "the hybrid strategy requires the Enterprise edition")
		}
	default:
		add(path+".type", "unknown_strategy", "unknown strategy %q", s.Type)
		return
	}
	ids := s.ConnectionIDs()
	if !s.Connections.All && len(ids) == 0 {
		add(path+".connections", "no_connections", "strategy has no connections")
	}
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			add(path, "unknown_connection", "connection %q does not exist in this tenant and environment", id)
		}
	}
	if s.Type == StrategyWeighted {
		sum := 0
		for id, w := range s.Weights {
			if w < 0 {
				add(path+".weights."+id, "invalid_weight", "weights must be non-negative")
			}
			sum += w
		}
		if sum <= 0 {
			add(path+".weights", "weights_sum_zero", "weights must sum to more than 0")
		}
		for i, r := range s.Ramp {
			if _, err := parseRampTime(r.At); err != nil {
				add(fmt.Sprintf("%s.ramp[%d].at", path, i), "invalid_time", "ramp time must be RFC 3339 or YYYY-MM-DD")
			}
		}
	}
	if s.Type == StrategyFixed && len(ids) != 1 && !s.Connections.All {
		add(path+".connections", "fixed_requires_one", "fixed strategy takes exactly one connection")
	}
	validateSticky(path, s.StickyBy, s.StickyTTL, add)
	checkCap := func(at string, c Cap) {
		if c.DailyAmount < 0 || c.DailyCount < 0 {
			add(at, "invalid_cap", "caps must be non-negative")
		}
	}
	for id, c := range s.Caps {
		checkCap(path+".caps."+id, c)
	}
	for id, c := range s.Cap.ByID {
		checkCap(path+".cap."+id, c)
		if _, ok := byID[id]; !ok {
			add(path+".cap."+id, "unknown_connection", "connection %q does not exist in this tenant and environment", id)
		}
	}
	if s.Cap.All != nil {
		checkCap(path+".cap", *s.Cap.All)
	}
}

func validateSticky(path, by, ttl string, add func(string, string, string, ...any)) {
	if by != "" && by != "customer.id" {
		add(path+".sticky_by", "unsupported", "sticky_by supports only customer.id")
	}
	if ttl != "" {
		if d, err := time.ParseDuration(ttl); err != nil || d <= 0 {
			add(path+".sticky_ttl", "invalid_duration", "sticky_ttl must be a positive duration such as 720h")
		}
	}
}

// pairResolver knows only method type and currency; every other field is unknown.
type pairResolver struct{ method, currency string }

func (p pairResolver) Field(name string) (any, bool, bool) {
	switch name {
	case "payment_method.type":
		return p.method, true, false
	case "currency":
		return p.currency, true, false
	}
	return nil, false, true
}

func (pairResolver) InList(string, any) (bool, bool) { return false, false }

// neverMatches detects simple contradictions inside an `all`: eq on the same field with
// different values, eq vs neq of the same value, or an empty numeric range.
func neverMatches(c *Condition) bool {
	if len(c.All) == 0 {
		return false
	}
	eqs := map[string]any{}
	lo := map[string]*Condition{}
	hi := map[string]*Condition{}
	for i := range c.All {
		l := &c.All[i]
		if len(l.All) > 0 || len(l.Any) > 0 || l.Not != nil {
			if neverMatches(l) {
				return true
			}
			continue
		}
		switch l.Op {
		case "eq":
			if prev, ok := eqs[l.Field]; ok && !equal(prev, l.Value) {
				return true
			}
			eqs[l.Field] = l.Value
		case "gt", "gte":
			lo[l.Field] = l
		case "lt", "lte":
			hi[l.Field] = l
		}
	}
	for i := range c.All {
		l := &c.All[i]
		if l.Op == "neq" {
			if v, ok := eqs[l.Field]; ok && equal(v, l.Value) {
				return true
			}
		}
	}
	for f, a := range lo {
		b, ok := hi[f]
		if !ok {
			continue
		}
		cmp, ok := compare(a.Value, b.Value)
		if !ok {
			continue
		}
		if cmp > 0 || (cmp == 0 && (a.Op == "gt" || b.Op == "lt")) {
			return true
		}
	}
	return false
}

// ValidateRiskCondition validates a risk rule condition (same language plus velocity/list
// fields and in_list).
func ValidateRiskCondition(path string, c *Condition) []Issue {
	var issues []Issue
	add := func(p, code, format string, a ...any) {
		issues = append(issues, Issue{Path: p, Code: code, Message: fmt.Sprintf(format, a...)})
	}
	if c == nil {
		return []Issue{{Path: path, Code: "required", Message: "when is required"}}
	}
	if c.depth() > 5 {
		add(path, "too_deep", "maximum condition nesting depth is 4")
	}
	c.checkNodes(path, add)
	c.leaves(path, func(lp string, leaf *Condition) { validateLeaf(lp, leaf, add, true) })
	return issues
}
