package routing

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Condition is a node of the condition language (06 §6.3.1): a leaf {field, op, value} or a
// combinator {all|any|not}.
type Condition struct {
	All   []Condition `json:"all,omitempty"`
	Any   []Condition `json:"any,omitempty"`
	Not   *Condition  `json:"not,omitempty"`
	Field string      `json:"field,omitempty"`
	Op    string      `json:"op,omitempty"`
	Value any         `json:"value,omitempty"`
}

// Operators.
var operators = map[string]bool{"eq": true, "neq": true, "in": true, "not_in": true, "gt": true, "gte": true,
	"lt": true, "lte": true, "between": true, "prefix": true, "exists": true, "in_list": true}

// routingFields are the condition fields available to routing (06 §6.3.1).
var routingFields = map[string]bool{
	"amount": true, "currency": true, "payment_method.type": true, "payment_method.flow": true,
	"card.network": true, "card.issuer_country": true, "card.type": true, "card.bin": true,
	"netbanking.bank_code": true, "wallet.provider": true, "customer.id": true, "customer.segment": true,
	"time.hour_local": true, "time.weekday": true, "is_recurring": true, "is_mandate_execution": true,
	"channel": true,
}

// personalField reports fields whose values are personal data: decisions record only whether
// leaves on them matched (REQ-RTE-003).
func personalField(f string) bool {
	return strings.HasPrefix(f, "customer.") || strings.HasPrefix(f, "metadata.") ||
		f == "upi.vpa" || f == "customer.email" || f == "customer.phone" || f == "ip"
}

// tri is a three-valued boolean for static analysis.
type tri int8

const (
	triFalse tri = iota
	triTrue
	triUnknown
)

func triOf(b bool) tri {
	if b {
		return triTrue
	}
	return triFalse
}

// Resolver resolves field values. ok=false means the field is absent; unknown=true means the
// value cannot be known (static analysis only).
type Resolver interface {
	Field(name string) (value any, ok bool, unknown bool)
	// InList reports membership of value in a named list (risk blocklists). ok=false if the
	// list does not exist.
	InList(list string, value any) (member bool, ok bool)
}

// evalCtx carries recorded/recording results for personal leaves (deterministic replay).
type evalCtx struct {
	r        Resolver
	recorded map[string]bool // replay: results for personal leaves
	record   map[string]bool // live: results to store
}

func (c *Condition) eval(ec *evalCtx, path string) tri {
	switch {
	case len(c.All) > 0:
		res := triTrue
		for i := range c.All {
			switch c.All[i].eval(ec, fmt.Sprintf("%s.all[%d]", path, i)) {
			case triFalse:
				return triFalse
			case triUnknown:
				res = triUnknown
			}
		}
		return res
	case len(c.Any) > 0:
		res := triFalse
		for i := range c.Any {
			switch c.Any[i].eval(ec, fmt.Sprintf("%s.any[%d]", path, i)) {
			case triTrue:
				return triTrue
			case triUnknown:
				res = triUnknown
			}
		}
		return res
	case c.Not != nil:
		switch c.Not.eval(ec, path+".not") {
		case triTrue:
			return triFalse
		case triFalse:
			return triTrue
		}
		return triUnknown
	}
	if personalField(c.Field) {
		if ec.recorded != nil {
			if v, ok := ec.recorded[path]; ok {
				return triOf(v)
			}
		}
	}
	res := c.leaf(ec.r)
	if personalField(c.Field) && ec.record != nil && res != triUnknown {
		ec.record[path] = res == triTrue
	}
	return res
}

func (c *Condition) leaf(r Resolver) tri {
	v, ok, unknown := r.Field(c.Field)
	if unknown {
		return triUnknown
	}
	if c.Op == "exists" {
		want := true
		if b, isBool := c.Value.(bool); isBool {
			want = b
		}
		return triOf(ok == want)
	}
	if !ok {
		// Absent fields match only negative operators.
		return triOf(c.Op == "neq" || c.Op == "not_in")
	}
	switch c.Op {
	case "eq":
		return triOf(equal(v, c.Value))
	case "neq":
		return triOf(!equal(v, c.Value))
	case "in", "not_in":
		found := false
		for _, item := range asList(c.Value) {
			if equal(v, item) {
				found = true
				break
			}
		}
		return triOf(found == (c.Op == "in"))
	case "gt", "gte", "lt", "lte":
		cmp, okc := compare(v, c.Value)
		if !okc {
			return triFalse
		}
		switch c.Op {
		case "gt":
			return triOf(cmp > 0)
		case "gte":
			return triOf(cmp >= 0)
		case "lt":
			return triOf(cmp < 0)
		default:
			return triOf(cmp <= 0)
		}
	case "between":
		bounds := asList(c.Value)
		if len(bounds) != 2 {
			return triFalse
		}
		lo, ok1 := compare(v, bounds[0])
		hi, ok2 := compare(v, bounds[1])
		return triOf(ok1 && ok2 && lo >= 0 && hi <= 0)
	case "prefix":
		s, sok := v.(string)
		p, pok := c.Value.(string)
		return triOf(sok && pok && strings.HasPrefix(s, p))
	case "in_list":
		name, _ := c.Value.(string)
		member, okl := r.InList(name, v)
		return triOf(okl && member)
	}
	return triFalse
}

func asList(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out
	}
	return nil
}

// number converts JSON numbers and Go integers to a big.Rat for exact comparison.
func number(v any) (*big.Rat, bool) {
	switch t := v.(type) {
	case json.Number:
		r, ok := new(big.Rat).SetString(t.String())
		return r, ok
	case int:
		return new(big.Rat).SetInt64(int64(t)), true
	case int64:
		return new(big.Rat).SetInt64(t), true
	case float64:
		r := new(big.Rat)
		if r.SetFloat64(t) == nil {
			return nil, false
		}
		return r, true
	case string:
		if _, err := strconv.ParseFloat(t, 64); err == nil {
			r, ok := new(big.Rat).SetString(t)
			return r, ok
		}
	}
	return nil, false
}

func compare(a, b any) (int, bool) {
	x, ok1 := number(a)
	y, ok2 := number(b)
	if ok1 && ok2 {
		return x.Cmp(y), true
	}
	sa, ok1 := a.(string)
	sb, ok2 := b.(string)
	if ok1 && ok2 {
		return strings.Compare(sa, sb), true
	}
	return 0, false
}

func equal(a, b any) bool {
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return x.Cmp(y) == 0
		}
	}
	switch t := a.(type) {
	case string:
		s, ok := b.(string)
		return ok && strings.EqualFold(t, s)
	case bool:
		s, ok := b.(bool)
		return ok && t == s
	}
	return false
}

// depth returns the nesting depth of a condition tree.
func (c *Condition) depth() int {
	d := 0
	for i := range c.All {
		d = max(d, c.All[i].depth())
	}
	for i := range c.Any {
		d = max(d, c.Any[i].depth())
	}
	if c.Not != nil {
		d = max(d, c.Not.depth())
	}
	if len(c.All) > 0 || len(c.Any) > 0 || c.Not != nil {
		return d + 1
	}
	return 1
}

// leaves calls fn for every leaf.
func (c *Condition) leaves(path string, fn func(path string, leaf *Condition)) {
	for i := range c.All {
		c.All[i].leaves(fmt.Sprintf("%s.all[%d]", path, i), fn)
	}
	for i := range c.Any {
		c.Any[i].leaves(fmt.Sprintf("%s.any[%d]", path, i), fn)
	}
	if c.Not != nil {
		c.Not.leaves(path+".not", fn)
	}
	if len(c.All) == 0 && len(c.Any) == 0 && c.Not == nil {
		fn(path, c)
	}
}

// checkNodes reports every node that says more than one thing: eval would only look at the first.
func (c *Condition) checkNodes(path string, add func(string, string, string, ...any)) {
	kinds := 0
	for _, set := range []bool{len(c.All) > 0, len(c.Any) > 0, c.Not != nil, c.Field != "" || c.Op != ""} {
		if set {
			kinds++
		}
	}
	if kinds > 1 {
		add(path, "ambiguous_condition", "a condition is one of all, any, not, or field with op; nest them to combine them")
	}
	for i := range c.All {
		c.All[i].checkNodes(fmt.Sprintf("%s.all[%d]", path, i), add)
	}
	for i := range c.Any {
		c.Any[i].checkNodes(fmt.Sprintf("%s.any[%d]", path, i), add)
	}
	if c.Not != nil {
		c.Not.checkNodes(path+".not", add)
	}
}

// Match evaluates a condition against a resolver (used by the risk engine as well).
func Match(c *Condition, r Resolver) bool {
	if c == nil {
		return true
	}
	return c.eval(&evalCtx{r: r}, "when") == triTrue
}

// Walk calls fn for every leaf condition (field, op, value).
func (c *Condition) Walk(fn func(leaf *Condition)) {
	if c == nil {
		return
	}
	c.leaves("", func(_ string, l *Condition) { fn(l) })
}
