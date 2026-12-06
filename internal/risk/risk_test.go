package risk

import (
	"context"
	"errors"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/routing"
)

const specRules = `{
  "rules": [
    { "id": "upi-cap", "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "upi" },
        { "field": "amount", "op": "gt", "value": 10000000 } ] },
      "action": "block", "reason": "upi_amount_over_merchant_cap" },
    { "id": "velocity-customer", "when": { "all": [
        { "field": "velocity.attempts.customer.10m", "op": "gt", "value": 5 } ] },
      "action": "review" },
    { "id": "blocked-vpa", "when": { "all": [
        { "field": "upi.vpa", "op": "in_list", "value": "blocked_vpas" } ] },
      "action": "block" }
  ],
  "fail_mode": "open"
}`

func input(amount int64, vpa string) Input {
	return Input{TenantID: "ten_1", Environment: sdk.EnvTest, PaymentID: "pay_1", VPA: vpa,
		Routing: routing.Context{Amount: amount, Currency: "INR", MethodType: sdk.MethodUPI, CustomerID: "cus_1"}}
}

func TestSpecRules(t *testing.T) {
	rs, err := Parse([]byte(specRules))
	if err != nil {
		t.Fatal(err)
	}
	if issues := Validate(rs); len(issues) != 0 {
		t.Fatalf("spec rules must validate: %+v", issues)
	}
	facts := NewMemoryFacts(nil)
	if err := facts.AddList("blocked_vpas", KindVPA, "fraud@okaxis"); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Facts: facts}
	ctx := context.Background()

	if d := e.Assess(ctx, rs, input(10_000_001, "a@upi")); d.Outcome != Block || d.RuleID != "upi-cap" {
		t.Fatalf("TST-PAY-025 amount cap: %+v", d)
	}
	if d := e.Assess(ctx, rs, input(10_000_000, "a@upi")); d.Outcome != Allow {
		t.Fatalf("at cap must allow: %+v", d)
	}
	if d := e.Assess(ctx, rs, input(100, "FRAUD@okaxis")); d.Outcome != Block || d.RuleID != "blocked-vpa" {
		t.Fatalf("blocklist: %+v", d)
	}
	for i := 0; i < 6; i++ {
		facts.RecordAttempt(input(100, "a@upi"))
	}
	if d := e.Assess(ctx, rs, input(100, "a@upi")); d.Outcome != Review || d.RulesEvaluated != 3 {
		t.Fatalf("velocity: %+v", d)
	}
}

type slowFacts struct{ MemoryFacts }

func (s *slowFacts) Velocity(ctx context.Context, _ string, _ sdk.Environment, _ VelocityField, _, _ string) (int64, error) {
	select {
	case <-time.After(time.Second):
		return 0, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestFailModes(t *testing.T) {
	rs, _ := Parse([]byte(specRules))
	e := &Engine{Facts: &slowFacts{}}
	start := time.Now()
	d := e.Assess(context.Background(), rs, input(100, "a@upi"))
	if d.Outcome != Allow || !d.FailedOpen || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("fail open: %+v", d)
	}
	rs.FailMode = FailClosed
	if d := e.Assess(context.Background(), rs, input(100, "a@upi")); d.Outcome != Block || !d.FailedClosed {
		t.Fatalf("fail closed: %+v", d)
	}
}

type extProvider struct {
	out ProviderOutcome
	err error
}

func (p extProvider) Assess(context.Context, ProviderInput) (ProviderOutcome, error) {
	return p.out, p.err
}

func TestExternalProvider(t *testing.T) {
	rs := &RuleSet{}
	e := &Engine{Provider: extProvider{out: ProviderOutcome{Outcome: Review, Score: 70, Reasons: []string{"new_device"}}}}
	if d := e.Assess(context.Background(), rs, input(100, "")); d.Outcome != Review || d.Score != 70 || !d.ProviderUsed {
		t.Fatalf("%+v", d)
	}
	e.Provider = extProvider{err: errors.New("down")}
	if d := e.Assess(context.Background(), rs, input(100, "")); d.Outcome != Allow || !d.FailedOpen {
		t.Fatalf("%+v", d)
	}
	e.Provider = extProvider{out: ProviderOutcome{Outcome: "maybe"}}
	if d := e.Assess(context.Background(), rs, input(100, "")); !d.FailedOpen {
		t.Fatalf("invalid provider outcome must be treated as failure: %+v", d)
	}
}

func TestValidation(t *testing.T) {
	rs, err := Parse([]byte(`{"rules":[{"id":"a","when":{"field":"velocity.attempts.galaxy.10m","op":"gt","value":1},"action":"nuke"},
	  {"id":"a","when":{"field":"amount","op":"in_list","value":""},"action":"block"}],"fail_mode":"sideways"}`))
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]int{}
	for _, i := range Validate(rs) {
		codes[i.Code]++
	}
	for _, c := range []string{"invalid_value", "duplicate", "unknown_field"} {
		if codes[c] == 0 {
			t.Errorf("missing %s in %v", c, codes)
		}
	}
}

func TestListEntries(t *testing.T) {
	cases := []struct {
		kind, entry, value string
		match              bool
	}{
		{KindIP, "10.0.0.0/8", "10.20.30.40", true},
		{KindIP, "10.0.0.0/8", "11.0.0.1", false},
		{KindIP, "2001:db8::/32", "2001:db8::1", true},
		{KindIP, "192.0.2.7", "192.0.2.7", true},
		{KindBIN, "411111", "41111122", true},
		{KindEmailDomain, "example.com", "x@mail.example.com", true},
		{KindEmailDomain, "example.com", "x@badexample.com", false},
		{KindPhone, "+919800000000", "+91 98000-00000", true},
	}
	for _, c := range cases {
		n, err := NormalizeEntry(c.kind, c.entry)
		if err != nil {
			t.Fatalf("%s %s: %v", c.kind, c.entry, err)
		}
		if EntryMatches(c.kind, n, c.value) != c.match {
			t.Errorf("%s %s vs %s want %v", c.kind, n, c.value, c.match)
		}
	}
	if _, err := NormalizeEntry(KindBIN, "4111111111111111"); err == nil {
		t.Fatal("full PAN accepted as BIN")
	}
	if _, err := NormalizeEntry(KindCustomer, "4111 1111 1111 1111"); err == nil {
		t.Fatal("PAN accepted in list")
	}
}

func TestGeoMismatch(t *testing.T) {
	rs, _ := Parse([]byte(`{"rules":[{"id":"geo","when":{"field":"geo_mismatch","op":"eq","value":true},"action":"review"}]}`))
	in := input(100, "")
	in.IPCountry, in.Billing = "IN", "US"
	if d := (&Engine{}).Assess(context.Background(), rs, in); d.Outcome != Review {
		t.Fatalf("%+v", d)
	}
	in.Billing = "in"
	if d := (&Engine{}).Assess(context.Background(), rs, in); d.Outcome != Allow {
		t.Fatalf("%+v", d)
	}
}
