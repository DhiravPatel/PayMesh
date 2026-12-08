package routing

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

func strategyPolicy(t *testing.T, defaults, strategy string) *Policy {
	t.Helper()
	p, err := ParsePolicy([]byte(`{"name":"x","defaults":` + defaults + `,"rules":[{"id":"r","strategy":` + strategy + `}],
		"fallback":{"type":"priority","connections":"all_eligible"}}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// 06 §6.5 writes a strategy's caps as "cap", for every connection or per connection.
func TestStrategyCap(t *testing.T) {
	s := snapshot()
	s.Counters = map[string]Counter{"conn_cashfree": {Count: 10, Amount: 900}, "conn_razorpay": {Count: 3, Amount: 100}}
	for name, c := range map[string]struct{ strategy, want string }{
		"one cap for all":     {`"cap":{"daily_count":5}`, "conn_razorpay"},
		"per connection":      {`"cap":{"conn_cashfree":{"daily_amount":950}}`, "conn_razorpay"},
		"not reached":         {`"cap":{"daily_count":11,"daily_amount":100000}`, "conn_cashfree"},
		"caps wins over cap":  {`"cap":{"daily_count":5},"caps":{"conn_cashfree":{"daily_count":50}}`, "conn_cashfree"},
		"cap of another conn": {`"cap":{"conn_payu":{"daily_count":1}}`, "conn_cashfree"},
	} {
		p := strategyPolicy(t, `{}`, `{"type":"priority","connections":["conn_cashfree","conn_razorpay"],`+c.strategy+`}`)
		if issues := Validate(p, ValidationInput{Connections: s.Connections}); len(issues) != 0 {
			t.Errorf("%s: %+v", name, issues)
		}
		if d := Evaluate(ctx("pay_1", sdk.MethodUPI, 100), p, "rtp", 1, s, nil); len(d.Candidates) == 0 || d.Candidates[0].ConnectionID != c.want {
			t.Errorf("%s: candidates %v, want %s first", name, ids(d), c.want)
		}
		// The stored policy reads back as it was written.
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParsePolicy(b)
		if err != nil || again.Rules[0].Strategy.CapFor("conn_cashfree") != p.Rules[0].Strategy.CapFor("conn_cashfree") {
			t.Errorf("%s: after storing: %v %s", name, err, b)
		}
	}
	p := strategyPolicy(t, `{}`, `{"type":"priority","connections":"all_eligible","cap":{"conn_nope":{"daily_count":-1}}}`)
	var codes []string
	for _, i := range Validate(p, ValidationInput{Connections: s.Connections}) {
		codes = append(codes, i.Code)
	}
	if got := strings.Join(codes, " "); !strings.Contains(got, "invalid_cap") || !strings.Contains(got, "unknown_connection") {
		t.Errorf("issues %s", got)
	}
}

// The caps that apply on failover are those of the strategy that made the decision, the fallback
// included.
func TestStrategyOf(t *testing.T) {
	p := strategyPolicy(t, `{}`, `{"type":"priority","connections":["conn_cashfree"]}`)
	p.Fallback.Cap = CapSet{All: &Cap{DailyCount: 1}}
	if p.StrategyOf("r") != &p.Rules[0].Strategy || p.StrategyOf("fallback").CapFor("conn_x").DailyCount != 1 || p.StrategyOf("gone") != nil {
		t.Fatal("wrong strategy")
	}
	if (*Policy)(nil).StrategyOf("r").CapFor("conn_x") != (Cap{}) {
		t.Fatal("no policy has no caps")
	}
}

// sticky_by and sticky_ttl work in a strategy too, where they override the defaults.
func TestStrategySticky(t *testing.T) {
	now := ctx("", "", 0).Now
	s := snapshot()
	s.StickyConnection, s.StickyAt = "conn_razorpay", now.Add(-48*time.Hour)
	for name, c := range map[string]struct {
		defaults, strategy, want string
		lookback                 time.Duration
	}{
		"off":                   {`{}`, ``, "conn_cashfree", 0},
		"strategy":              {`{}`, `,"sticky_by":"customer.id"`, "conn_razorpay", 720 * time.Hour},
		"strategy, too old":     {`{}`, `,"sticky_by":"customer.id","sticky_ttl":"24h"`, "conn_cashfree", 24 * time.Hour},
		"defaults":              {`{"sticky_by":"customer.id","sticky_ttl":"72h"}`, ``, "conn_razorpay", 72 * time.Hour},
		"shorter than defaults": {`{"sticky_by":"customer.id","sticky_ttl":"72h"}`, `,"sticky_ttl":"24h"`, "conn_cashfree", 72 * time.Hour},
	} {
		p := strategyPolicy(t, c.defaults, `{"type":"priority","connections":["conn_cashfree","conn_razorpay"]`+c.strategy+`}`)
		if d := Evaluate(ctx("pay_1", sdk.MethodUPI, 100), p, "rtp", 1, s, nil); ids(d)[0] != c.want {
			t.Errorf("%s: %v, want %s first", name, ids(d), c.want)
		}
		if got := p.MaxStickyTTL(); got != c.lookback {
			t.Errorf("%s: looks back %s, want %s", name, got, c.lookback)
		}
	}
	for _, ttl := range []string{"30 days", "-1h", "0s"} {
		p := strategyPolicy(t, `{"sticky_by":"customer.id","sticky_ttl":"`+ttl+`"}`, `{"type":"priority","connections":"all_eligible","sticky_ttl":"`+ttl+`"}`)
		n := 0
		for _, i := range Validate(p, ValidationInput{Connections: s.Connections}) {
			if i.Code == "invalid_duration" {
				n++
			}
		}
		if n != 2 {
			t.Errorf("sticky_ttl %q: %d issues, want 2", ttl, n)
		}
	}
}

// Ramp steps apply in the order of their instants, whatever their offsets.
func TestRampOrder(t *testing.T) {
	s := Strategy{Ramp: []RampStep{
		{At: "2026-11-29T09:00:00+05:30", Weights: map[string]int{"first": 1}}, // 03:30Z
		{At: "2026-11-29T04:00:00Z", Weights: map[string]int{"second": 1}},
	}}
	if w := s.WeightsAt(time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)); w["second"] != 1 {
		t.Fatalf("weights %v, want the later step's", w)
	}
}

// Nothing supplies the country of a phone number, so a rule on it would never match: refuse it.
func TestRiskFieldWithoutData(t *testing.T) {
	if issues := ValidateRiskCondition("when", &Condition{Field: "customer.phone_country", Op: "eq", Value: "IN"}); len(issues) == 0 {
		t.Fatal("customer.phone_country accepted")
	}
}
