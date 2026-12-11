package routing

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const examplePolicy = `{
  "name": "default-india",
  "description": "UPI to Cashfree, domestic cards to Razorpay, international cards to Stripe",
  "defaults": {
    "max_attempts": 3,
    "failover": { "enabled": true, "on_codes": ["provider_unavailable", "provider_rate_limited",
                  "upi_bank_unavailable", "netbanking_bank_unavailable", "amount_limit_exceeded",
                  "not_found_at_provider", "provider_configuration_error"] }
  },
  "rules": [
    { "id": "upi", "when": { "all": [ { "field": "payment_method.type", "op": "eq", "value": "upi" } ] },
      "strategy": { "type": "priority", "connections": ["conn_cashfree", "conn_razorpay", "conn_payu"] } },
    { "id": "domestic-cards", "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "card" },
        { "field": "card.issuer_country", "op": "eq", "value": "IN" } ] },
      "strategy": { "type": "priority", "connections": ["conn_razorpay", "conn_cashfree"] } },
    { "id": "international-cards", "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "card" },
        { "field": "card.issuer_country", "op": "neq", "value": "IN" } ] },
      "strategy": { "type": "priority", "connections": ["conn_stripe", "conn_razorpay"] } },
    { "id": "big-netbanking-split", "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "netbanking" },
        { "field": "amount", "op": "gte", "value": 1000000 } ] },
      "strategy": { "type": "weighted", "weights": { "conn_razorpay": 70, "conn_payu": 30 } } }
  ],
  "fallback": { "type": "lowest_cost", "connections": "all_eligible" }
}`

func caps(methods ...sdk.MethodType) sdk.Capabilities {
	c := sdk.Capabilities{Currencies: []string{"INR", "USD"}}
	for _, m := range methods {
		c.Methods = append(c.Methods, sdk.MethodCapability{Type: m, Verified: sdk.MaturityTestAccountVerified})
	}
	c.Payment.ManualCapture = true
	return c
}

func conn(id, adapter string, order int, methods ...sdk.MethodType) ConnectionInfo {
	em := map[sdk.MethodType][]string{}
	for _, m := range methods {
		em[m] = nil
	}
	return ConnectionInfo{ID: id, AdapterCode: adapter, Environment: sdk.EnvTest, Status: "active",
		EnabledMethods: em, Currencies: []string{"INR"}, Caps: caps(methods...), Order: order}
}

func snapshot() Snapshot {
	return Snapshot{Connections: []ConnectionInfo{
		conn("conn_cashfree", "cashfree", 1, sdk.MethodUPI, sdk.MethodCard, sdk.MethodNetbanking),
		conn("conn_razorpay", "razorpay", 2, sdk.MethodUPI, sdk.MethodCard, sdk.MethodNetbanking),
		conn("conn_payu", "payu", 3, sdk.MethodUPI, sdk.MethodNetbanking),
		conn("conn_stripe", "stripe", 4, sdk.MethodCard),
	}}
}

func ctx(id string, m sdk.MethodType, amount int64) Context {
	return Context{PaymentID: id, Environment: sdk.EnvTest, Amount: amount, Currency: "INR", MethodType: m,
		Now: time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)}
}

func mustPolicy(t testing.TB) *Policy {
	p, err := ParsePolicy([]byte(examplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ids(d Decision) []string {
	var out []string
	for _, c := range d.Candidates {
		out = append(out, c.ConnectionID)
	}
	return out
}

func TestExamplePolicy(t *testing.T) {
	p := mustPolicy(t)
	if issues := Validate(p, ValidationInput{Connections: snapshot().Connections}); len(issues) != 0 {
		t.Fatalf("example policy must validate: %+v", issues)
	}
	d := Evaluate(ctx("pay_1", sdk.MethodUPI, 250000), p, "rtp_1", 7, snapshot(), nil)
	if d.MatchedRule != "upi" || !reflect.DeepEqual(ids(d), []string{"conn_cashfree", "conn_razorpay", "conn_payu"}) {
		t.Fatalf("upi decision %+v", d)
	}
	// Cashfree breaker open → Razorpay first (brief row "Cashfree unavailable → Razorpay").
	s := snapshot()
	s.Health = map[string]map[sdk.MethodType]HealthEntry{"conn_cashfree": {sdk.MethodUPI: {State: HealthOpen}}}
	d = Evaluate(ctx("pay_1", sdk.MethodUPI, 250000), p, "rtp_1", 7, s, nil)
	if ids(d)[0] != "conn_razorpay" {
		t.Fatalf("breaker open: %v", ids(d))
	}
	foundBreaker := false
	for _, e := range d.Excluded {
		if e.ConnectionID == "conn_cashfree" && e.Reason == ReasonBreakerOpen {
			foundBreaker = true
		}
	}
	if !foundBreaker {
		t.Fatalf("missing breaker_open exclusion: %+v", d.Excluded)
	}
	// International card → Stripe.
	c := ctx("pay_2", sdk.MethodCard, 5000)
	c.CardCountry = "US"
	d = Evaluate(c, p, "rtp_1", 7, snapshot(), nil)
	if d.MatchedRule != "international-cards" || ids(d)[0] != "conn_stripe" {
		t.Fatalf("intl card %+v", d)
	}
}

// TST-RTE-001: a disabled connection is never selected (property over random policies).
func TestDisabledNeverSelected(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	types := []string{StrategyPriority, StrategyWeighted, StrategyLowestCost, StrategyFixed}
	for i := 0; i < 3000; i++ {
		s := snapshot()
		dis := r.Intn(len(s.Connections))
		s.Connections[dis].Status = []string{"disabled", "disabled_for_new_payments"}[r.Intn(2)]
		st := Strategy{Type: types[r.Intn(len(types))], Connections: ConnectionSet{All: r.Intn(2) == 0}}
		if !st.Connections.All {
			st.Connections.IDs = []string{"conn_stripe", "conn_payu", "conn_razorpay", "conn_cashfree"}
			r.Shuffle(len(st.Connections.IDs), func(a, b int) {
				st.Connections.IDs[a], st.Connections.IDs[b] = st.Connections.IDs[b], st.Connections.IDs[a]
			})
		}
		st.Weights = map[string]int{"conn_cashfree": r.Intn(5), "conn_razorpay": r.Intn(5) + 1, "conn_payu": r.Intn(5), "conn_stripe": r.Intn(5)}
		p := &Policy{Name: "x", Rules: []Rule{{ID: "r", Strategy: st}}}
		m := []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard, sdk.MethodNetbanking}[r.Intn(3)]
		d := Evaluate(ctx(fmt.Sprintf("pay_%d", i), m, int64(r.Intn(1_000_000)+1)), p, "rtp", 1, s, nil)
		for _, c := range d.Candidates {
			if c.ConnectionID == s.Connections[dis].ID {
				t.Fatalf("disabled connection selected: %+v", d)
			}
		}
	}
}

// TST-RTE-002: amount limits are exact at the boundaries.
func TestAmountBoundaries(t *testing.T) {
	s := snapshot()
	s.Connections[0].Limits = map[sdk.MethodType]AmountLimit{sdk.MethodUPI: {MinAmount: 100, MaxAmount: 10_000_000}}
	p := &Policy{Name: "x", Rules: []Rule{{ID: "r", Strategy: Strategy{Type: StrategyFixed, Connections: ConnectionSet{IDs: []string{"conn_cashfree"}}}}}}
	for amount, want := range map[int64]bool{99: false, 100: true, 10_000_000: true, 10_000_001: false} {
		d := Evaluate(ctx("pay_b", sdk.MethodUPI, amount), p, "rtp", 1, s, nil)
		if got := len(d.Candidates) == 1; got != want {
			t.Errorf("amount %d eligible=%v want %v (%+v)", amount, got, want, d.Excluded)
		}
	}
	c := ctx("pay_c", sdk.MethodUPI, 100)
	c.Currency = "USD"
	if d := Evaluate(c, p, "rtp", 1, s, nil); len(d.Candidates) != 0 || d.Excluded[len(d.Excluded)-1].Reason == "" {
		t.Fatal("currency not enabled on connection must be excluded")
	}
}

// TST-RTE-003: weighted selection converges to weights within ±1% over 100k draws and is
// deterministic per payment.
func TestWeightedConvergence(t *testing.T) {
	p := mustPolicy(t)
	counts := map[string]int{}
	const n = 100_000
	for i := 0; i < n; i++ {
		d := Evaluate(ctx(fmt.Sprintf("pay_%08d", i), sdk.MethodNetbanking, 2_000_000), p, "rtp", 7, snapshot(), nil)
		counts[d.Candidates[0].ConnectionID]++
	}
	share := float64(counts["conn_razorpay"]) / n
	if math.Abs(share-0.70) > 0.01 {
		t.Fatalf("razorpay share %.4f not within 1%% of 0.70", share)
	}
	a := Evaluate(ctx("pay_same", sdk.MethodNetbanking, 2_000_000), p, "rtp", 7, snapshot(), nil)
	b := Evaluate(ctx("pay_same", sdk.MethodNetbanking, 2_000_000), p, "rtp", 7, snapshot(), nil)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("weighted decision not deterministic for the same payment")
	}
}

// TST-RTE-006: activation rejects invalid policies with every issue listed.
func TestValidationRejects(t *testing.T) {
	bad := `{"name":"", "defaults":{"failover":{"on_codes":["unknown","nope"]}},
	  "rules":[
	    {"id":"a","when":{"all":[{"field":"payment_method.type","op":"eq","value":"upi"},{"field":"payment_method.type","op":"eq","value":"card"}]},
	     "strategy":{"type":"priority","connections":["conn_other_tenant"]}},
	    {"id":"a","when":{"field":"bogus","op":"zz","value":1},"strategy":{"type":"weighted","weights":{"conn_razorpay":0}}},
	    {"id":"h","strategy":{"type":"hybrid","connections":["conn_razorpay"]}}
	  ]}`
	p, err := ParsePolicy([]byte(bad))
	if err != nil {
		t.Fatal(err)
	}
	issues := Validate(p, ValidationInput{Connections: snapshot().Connections})
	codes := map[string]bool{}
	for _, i := range issues {
		codes[i.Code] = true
	}
	for _, want := range []string{"required", "unknown_failure_code", "unsafe_failover_code", "rule_never_matches",
		"unknown_connection", "duplicate", "unknown_field", "unknown_operator", "weights_sum_zero", "enterprise_only"} {
		if !codes[want] {
			t.Errorf("missing issue %q in %+v", want, issues)
		}
	}
	// Unknown JSON fields are rejected at parse time.
	if _, err := ParsePolicy([]byte(`{"name":"x","rulez":[]}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	// Coverage: no fallback and netbanking/INR not covered.
	p2, _ := ParsePolicy([]byte(`{"name":"x","rules":[{"id":"u","when":{"field":"payment_method.type","op":"eq","value":"upi"},"strategy":{"type":"priority","connections":["conn_cashfree"]}}]}`))
	found := false
	for _, i := range Validate(p2, ValidationInput{Connections: snapshot().Connections}) {
		if i.Code == "uncovered_method_currency" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected uncovered_method_currency")
	}
}

// TST-RTE-007: replaying stored inputs reproduces the decision (including personal-field
// conditions, which are stored only as matched/not matched).
func TestReplayReproduces(t *testing.T) {
	p, _ := ParsePolicy([]byte(`{"name":"vip","rules":[
	 {"id":"vip","when":{"all":[{"field":"customer.segment","op":"eq","value":"vip"},{"field":"payment_method.type","op":"eq","value":"upi"}]},
	  "strategy":{"type":"weighted","weights":{"conn_cashfree":50,"conn_razorpay":50}}}],
	 "fallback":{"type":"lowest_cost","connections":"all_eligible"}}`))
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 10000; i++ {
		c := ctx(fmt.Sprintf("pay_r%05d", i), []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard}[r.Intn(2)], int64(r.Intn(5_000_000)+1))
		c.CustomerSegment = []string{"vip", "regular"}[r.Intn(2)]
		live := Evaluate(c, p, "rtp", 3, snapshot(), nil)
		// Stored inputs omit personal fields (json:"-"); replay uses recorded results.
		raw, _ := json.Marshal(c)
		var stored Context
		_ = json.Unmarshal(raw, &stored)
		replayed := Evaluate(stored, p, "rtp", 3, snapshot(), live.ConditionResults)
		if !reflect.DeepEqual(live.Candidates, replayed.Candidates) || live.MatchedRule != replayed.MatchedRule {
			t.Fatalf("replay mismatch at %d: %+v vs %+v", i, live, replayed)
		}
	}
}

// TST-RTE-010: a non-portable token constrains routing to its connection.
func TestNonPortableToken(t *testing.T) {
	p := mustPolicy(t)
	c := ctx("pay_t", sdk.MethodCard, 5000)
	c.CardCountry = "IN"
	c.TokenConnectionID = "conn_razorpay"
	d := Evaluate(c, p, "rtp", 1, snapshot(), nil)
	if !reflect.DeepEqual(ids(d), []string{"conn_razorpay"}) {
		t.Fatalf("token constraint: %v", ids(d))
	}
	s := snapshot()
	s.Health = map[string]map[sdk.MethodType]HealthEntry{"conn_razorpay": {sdk.MethodCard: {State: HealthOpen}}}
	if d := Evaluate(c, p, "rtp", 1, s, nil); len(d.Candidates) != 0 {
		t.Fatalf("TST-FOV-011: breaker open on token connection must leave no candidate, got %v", ids(d))
	}
}

func TestLiveMaturityGate(t *testing.T) {
	s := snapshot()
	for i := range s.Connections {
		s.Connections[i].Environment = sdk.EnvLive
		s.Connections[i].Caps.Methods[0].Verified = sdk.MaturityExperimental
	}
	c := ctx("pay_l", sdk.MethodUPI, 1000)
	c.Environment = sdk.EnvLive
	d := Evaluate(c, nil, "", 0, s, nil)
	for _, e := range d.Excluded {
		if e.ConnectionID == "conn_cashfree" && e.Reason != ReasonCapabilityUnverified {
			t.Fatalf("REQ-ADP-003: %+v", e)
		}
	}
	s.Connections[0].AllowExperimental = true
	if d := Evaluate(c, nil, "", 0, s, nil); len(d.Candidates) == 0 || d.Candidates[0].ConnectionID != "conn_cashfree" {
		t.Fatalf("allow_experimental: %+v", d)
	}
}

func TestEstimateFee(t *testing.T) {
	rules := []FeeRule{
		{Method: sdk.MethodCard, PercentBPS: 200, Fixed: 0, TaxBPS: 1800},
		{Method: sdk.MethodCard, Network: "amex", PercentBPS: 300, TaxBPS: 1800},
		{Method: sdk.MethodUPI, PercentBPS: 0, Fixed: 0},
	}
	c := ctx("p", sdk.MethodCard, 250001)
	fee, ok := EstimateFee(rules, c)
	// floor(250001*200/10000)=5000; tax floor(5000*1800/10000)=900
	if !ok || fee != 5900 {
		t.Fatalf("fee %d", fee)
	}
	c.CardNetwork = "AMEX"
	if fee, _ := EstimateFee(rules, c); fee != 7500+1350 {
		t.Fatalf("specific rule fee %d", fee)
	}
	big := ctx("p", sdk.MethodCard, 1_000_000_000_000_000)
	if fee, _ := EstimateFee(rules, big); fee != 20_000_000_000_000+3_600_000_000_000 {
		t.Fatalf("large amount fee %d", fee)
	}
}

func TestWilson(t *testing.T) {
	lo, hi := WilsonInterval(90, 100)
	if math.Abs(lo-0.8256) > 0.001 || math.Abs(hi-0.9448) > 0.001 {
		t.Fatalf("wilson %f %f", lo, hi)
	}
}

func BenchmarkEvaluate200Rules(b *testing.B) {
	p := &Policy{Name: "big"}
	for i := 0; i < 199; i++ {
		p.Rules = append(p.Rules, Rule{ID: fmt.Sprint(i), When: &Condition{All: []Condition{
			{Field: "metadata.k", Op: "eq", Value: fmt.Sprint(i)}, {Field: "amount", Op: "gte", Value: json.Number("100")}}},
			Strategy: Strategy{Type: StrategyPriority, Connections: ConnectionSet{All: true}}})
	}
	p.Fallback = &Strategy{Type: StrategyLowestCost, Connections: ConnectionSet{All: true}}
	s := snapshot()
	for i := 0; i < 16; i++ {
		s.Connections = append(s.Connections, conn(fmt.Sprintf("conn_x%d", i), "sandbox", 10+i, sdk.MethodUPI))
	}
	c := ctx("pay_bench", sdk.MethodUPI, 5000)
	c.Metadata = map[string]string{"k": "none"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Evaluate(c, p, "rtp", 1, s, nil)
	}
}

// A mandate debit goes to the mandate's connection even when the rule that matches it lists other
// connections: the example policy sends UPI to Cashfree, Razorpay and PayU, and a subscription
// approved earlier at PhonePe used to fail every renewal with no eligible provider. A saved card
// that only its own connection can charge is treated the same way.
func TestBoundConnectionOutsideTheStrategy(t *testing.T) {
	p := mustPolicy(t)
	s := snapshot()
	s.Connections = append(s.Connections, conn("conn_phonepe", "phonepe", 5, sdk.MethodUPI, sdk.MethodCard))
	c := ctx("pay_m", sdk.MethodUPI, 49900)
	c.IsMandateExec, c.IsRecurring, c.MandateConnectionID = true, true, "conn_phonepe"
	d := Evaluate(c, p, "rtp", 1, s, nil)
	if d.MatchedRule != "upi" || !reflect.DeepEqual(ids(d), []string{"conn_phonepe"}) {
		t.Fatalf("mandate debit: rule %q, candidates %v, excluded %+v", d.MatchedRule, ids(d), d.Excluded)
	}
	for _, x := range d.Excluded {
		if x.ConnectionID != "conn_phonepe" && x.Reason != ReasonMandateBound && x.Reason != ReasonNotInStrategy && x.Reason != ReasonMethodNotSupported {
			t.Fatalf("unexpected exclusion %+v", x)
		}
	}

	c = ctx("pay_t", sdk.MethodCard, 5000)
	c.CardCountry, c.TokenConnectionID = "IN", "conn_phonepe" // domestic cards go to Razorpay and Cashfree
	if d := Evaluate(c, p, "rtp", 1, s, nil); !reflect.DeepEqual(ids(d), []string{"conn_phonepe"}) {
		t.Fatalf("saved card: candidates %v, excluded %+v", ids(d), d.Excluded)
	}

	// A connection forced by the request still wins, and the binding then leaves nothing.
	c = ctx("pay_f", sdk.MethodUPI, 49900)
	c.MandateConnectionID, c.ForcedConnectionID = "conn_phonepe", "conn_cashfree"
	if d := Evaluate(c, p, "rtp", 1, s, nil); len(d.Candidates) != 0 {
		t.Fatalf("forced elsewhere: candidates %v", ids(d))
	}
}
