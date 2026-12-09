package routing_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/routing"
)

// sim sends one payment every step to the connection that routing prefers: primary, then backup.
type sim struct {
	now     time.Time
	m       *health.Monitor
	latency time.Duration // of primary
	primary int           // payments it got
	n       int
}

func newSim() *sim {
	s := &sim{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), latency: 200 * time.Millisecond}
	s.m = health.New(health.Config{}, func() time.Time { return s.now })
	return s
}

func (s *sim) pay(step time.Duration) {
	var conns []routing.ConnectionInfo
	for i, id := range []string{"primary", "backup"} {
		conns = append(conns, routing.ConnectionInfo{ID: id, Environment: "test", Status: "active", Order: i,
			EnabledMethods: map[sdk.MethodType][]string{"card": {}}, Currencies: []string{"INR"},
			Caps: sdk.Capabilities{Currencies: []string{"INR"}, Methods: []sdk.MethodCapability{{Type: "card"}}}})
	}
	s.n++
	h, st := s.m.RoutingSnapshot()
	d := routing.Evaluate(routing.Context{PaymentID: fmt.Sprint("pay_", s.n), Environment: "test", Amount: 100, Currency: "INR", MethodType: "card",
		Now: s.now}, nil, "", 0, routing.Snapshot{Connections: conns, Health: h, Stats: st}, nil)
	for _, c := range d.Candidates {
		if c.Health == routing.HealthHalfOpen && !s.m.Admit(c.ConnectionID, "card") {
			continue
		}
		l := 200 * time.Millisecond
		if c.ConnectionID == "primary" {
			l = s.latency
			s.primary++
		}
		s.m.Record(health.Outcome{ConnectionID: c.ConnectionID, Method: "card", Kind: health.Success, Latency: l, At: s.now})
		break
	}
	s.now = s.now.Add(step)
}

func (s *sim) state() string { h, _ := s.m.RoutingSnapshot(); return h["primary"]["card"].State }

// A merchant with a payment every half hour gets the primary back after 5 payments, not 5% of 100.
func TestHalfOpenRecoversWithLittleTraffic(t *testing.T) {
	s := newSim()
	for range 5 {
		s.m.Record(health.Outcome{ConnectionID: "primary", Method: "card", Kind: health.ProviderFailure, ConnectError: true, At: s.now})
	}
	s.now = s.now.Add(time.Hour)
	for range 5 {
		s.pay(30 * time.Minute)
	}
	if s.state() != routing.HealthClosed {
		t.Fatalf("state %s after 5 good payments", s.state())
	}
}

// With a lot of traffic a half-open connection still gets only a few payments a minute.
func TestHalfOpenStaysLimited(t *testing.T) {
	s := newSim()
	for range 5 {
		s.m.Record(health.Outcome{ConnectionID: "primary", Method: "card", Kind: health.ProviderFailure, ConnectError: true, At: s.now})
	}
	s.now = s.now.Add(31 * time.Second)
	for range 590 {
		s.pay(100 * time.Millisecond)
	}
	if s.primary < 1 || s.primary > 10 {
		t.Fatalf("%d of 590 payments went to the half-open connection", s.primary)
	}
}

func TestDegradedConnectionRecovers(t *testing.T) {
	for _, step := range []time.Duration{6 * time.Second, 30 * time.Minute} {
		s := newSim()
		for range 600 { // the hour the baseline covers
			s.pay(6 * time.Second)
		}
		s.latency = 2 * time.Second
		for range 50 {
			s.pay(6 * time.Second)
		}
		if s.state() != routing.HealthDegraded {
			t.Fatalf("state %s while slow", s.state())
		}
		s.primary = 0
		for range 100 { // 10 minutes, still slow: about one payment a minute finds out
			s.pay(6 * time.Second)
		}
		if s.primary < 5 || s.primary > 11 || s.state() != routing.HealthDegraded {
			t.Fatalf("%d of 100 payments went to the slow connection, state %s", s.primary, s.state())
		}
		s.latency = 200 * time.Millisecond
		for range 30 {
			s.pay(step)
		}
		if s.state() != routing.HealthClosed {
			t.Fatalf("a payment every %s: still %s", step, s.state())
		}
	}
}

func TestFeeRuleOfTheCurrencyWins(t *testing.T) {
	rules := []routing.FeeRule{{Method: "card", PercentBPS: 200, Fixed: 300}, {Method: "card", PercentBPS: 290, Fixed: 30, Currency: "usd"}}
	if fee, _ := routing.EstimateFee(rules, routing.Context{Amount: 10000, Currency: "USD", MethodType: "card"}); fee != 320 {
		t.Fatalf("fee %d, want 320", fee)
	}
}

func TestConditionsThatCannotWorkAreRefused(t *testing.T) {
	for when, ok := range map[string]bool{
		`{"all":[{"field":"currency","op":"eq","value":"INR"}],"any":[{"field":"amount","op":"gt","value":1}]}`: false,
		`{"not":{"field":"currency","op":"eq","value":"INR"},"field":"amount","op":"gt","value":1}`:             false,
		`{"field":"card.bin","op":"prefix","value":411111}`:                                                     false,
		`{"field":"amount","op":"prefix","value":"1"}`:                                                          false,
		`{"field":"amount","op":"between","value":[10,1]}`:                                                      false,
		`{"field":"amount","op":"eq","value":"big"}`:                                                            false,
		`{"field":"is_recurring","op":"eq","value":"true"}`:                                                     false,
		`{"field":"metadata.vip","op":"eq","value":true}`:                                                       false,
		`{"field":"amount","op":"between","value":[1,10]}`:                                                      true,
		`{"field":"card.bin","op":"between","value":["400000","499999"]}`:                                       true,
		`{"field":"card.bin","op":"prefix","value":"411111"}`:                                                   true,
		`{"field":"metadata.n","op":"in","value":[1,"2"]}`:                                                      true,
		`{"field":"is_recurring","op":"eq","value":true}`:                                                       true,
		`{"all":[{"any":[{"field":"currency","op":"eq","value":"INR"}]}]}`:                                      true,
	} {
		p, err := routing.ParsePolicy([]byte(`{"name":"p","rules":[{"id":"r","when":` + when + `,"strategy":{"type":"priority","connections":"all_eligible"}}]}`))
		if err != nil {
			t.Fatal(err) // stored documents must load
		}
		issues := routing.Validate(p, routing.ValidationInput{})
		if (len(issues) == 0) != ok {
			t.Errorf("%s: %s", when, strings.TrimSpace(fmt.Sprint(issues)))
		}
	}
}
