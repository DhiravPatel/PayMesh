package health

import (
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/routing"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newMon() (*Monitor, *clock) {
	c := &clock{time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)}
	return New(Config{}, c.now), c
}
func state(m *Monitor, conn string) string {
	for _, s := range m.For(conn) {
		return s.State
	}
	return ""
}

func rec(m *Monitor, c *clock, kind OutcomeKind, n int) {
	for i := 0; i < n; i++ {
		m.Record(Outcome{ConnectionID: "conn_a", Method: sdk.MethodUPI, Kind: kind, At: c.t, Latency: 100 * time.Millisecond})
		c.add(100 * time.Millisecond)
	}
}

// TST-RTE-004: opens at threshold, half-open admits limited traffic, closes after successes.
func TestBreakerLifecycle(t *testing.T) {
	m, c := newMon()
	var seen []string
	m.OnChange(func(k Key, tr Transition) { seen = append(seen, tr.To) })
	rec(m, c, Success, 10)
	rec(m, c, ProviderFailure, 9) // 19 requests: below minimum
	if s := state(m, "conn_a"); s != routing.HealthClosed {
		t.Fatalf("below minimum requests must stay closed, got %s", s)
	}
	rec(m, c, ProviderFailure, 1) // 20 requests, 10 failures = 0.5
	if s := state(m, "conn_a"); s != routing.HealthOpen {
		t.Fatalf("ratio 0.5 at 20 requests must open, got %s", s)
	}
	if m.Admit("conn_a", sdk.MethodUPI) {
		t.Fatal("open breaker admitted traffic")
	}
	c.add(30 * time.Second)
	if s := state(m, "conn_a"); s != routing.HealthHalfOpen {
		t.Fatalf("after 30 s expected half_open, got %s", s)
	}
	admitted := 0
	for i := 0; i < 400; i++ {
		if m.Admit("conn_a", sdk.MethodUPI) {
			admitted++
		}
	}
	if admitted != 10 {
		t.Fatalf("half-open admitted %d of 400, want max 10 per window", admitted)
	}
	rec(m, c, Success, 4)
	if s := state(m, "conn_a"); s != routing.HealthHalfOpen {
		t.Fatalf("4 successes must not close, got %s", s)
	}
	rec(m, c, Success, 1)
	if s := state(m, "conn_a"); s != routing.HealthClosed {
		t.Fatalf("5 successes must close, got %s", s)
	}
	if len(seen) != 3 || seen[0] != routing.HealthOpen || seen[1] != routing.HealthHalfOpen || seen[2] != routing.HealthClosed {
		t.Fatalf("transitions %v", seen)
	}
}

func TestReopenDoublesAndCaps(t *testing.T) {
	m, c := newMon()
	rec(m, c, ProviderFailure, 20)
	want := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 300 * time.Second, 300 * time.Second}
	for i, d := range want {
		st := m.For("conn_a")[0]
		if st.State != routing.HealthOpen || st.OpenUntil == nil || st.OpenUntil.Sub(st.Since) != d {
			t.Fatalf("reopen %d: %+v want %v", i, st, d)
		}
		c.add(d)
		rec(m, c, ProviderFailure, 1) // half-open probe fails → reopen
	}
}

func TestHalfOpenMinimumOne(t *testing.T) {
	m, c := newMon()
	rec(m, c, ProviderFailure, 20)
	c.add(31 * time.Second)
	if !m.Admit("conn_a", sdk.MethodUPI) {
		t.Fatal("half-open must admit at least one request per window")
	}
	if m.Admit("conn_a", sdk.MethodUPI) {
		t.Fatal("second request of 2 exceeds 5% share (min 1)")
	}
}

// TST-RTE-005: customer declines do not affect the breaker.
func TestDeclinesDoNotOpen(t *testing.T) {
	m, c := newMon()
	rec(m, c, CustomerFailure, 200)
	rec(m, c, Abandoned, 200)
	if s := state(m, "conn_a"); s != routing.HealthClosed {
		t.Fatalf("declines opened breaker: %s", s)
	}
	k, conn := Classify(nil, sdk.FailureCode("insufficient_funds"))
	if k != CustomerFailure || conn {
		t.Fatalf("insufficient_funds classified %v", k)
	}
	k, conn = Classify(&sdk.AdapterError{Class: sdk.ErrConnect}, "")
	if k != ProviderFailure || !conn {
		t.Fatal("connect error must be a provider failure")
	}
	if k, _ := Classify(&sdk.AdapterError{Class: sdk.ErrAuthentication}, ""); k == ProviderFailure {
		t.Fatal("authentication errors are configuration, not provider health")
	}
}

func TestConsecutiveConnectErrors(t *testing.T) {
	m, c := newMon()
	for i := 0; i < 5; i++ {
		m.Record(Outcome{ConnectionID: "conn_a", Method: sdk.MethodUPI, Kind: ProviderFailure, ConnectError: true, At: c.t})
	}
	if s := state(m, "conn_a"); s != routing.HealthOpen {
		t.Fatalf("5 consecutive connect errors must open even below min requests, got %s", s)
	}
}

func TestLatencyDegrade(t *testing.T) {
	m, c := newMon()
	for w := 0; w < 15; w++ { // baseline windows at 100 ms
		for i := 0; i < 30; i++ {
			m.Record(Outcome{ConnectionID: "conn_a", Method: sdk.MethodUPI, Kind: Success, Latency: 100 * time.Millisecond, At: c.t})
			c.add(2 * time.Second)
		}
	}
	for w := 0; w < 3; w++ {
		for i := 0; i < 30; i++ {
			m.Record(Outcome{ConnectionID: "conn_a", Method: sdk.MethodUPI, Kind: Success, Latency: 500 * time.Millisecond, At: c.t})
			c.add(2 * time.Second)
		}
	}
	if s := state(m, "conn_a"); s != routing.HealthDegraded {
		t.Fatalf("p95 > 3x baseline for 2 windows must degrade, got %s", s)
	}
}

func TestOverrideAndMerge(t *testing.T) {
	m, c := newMon()
	rec(m, c, Success, 1)
	m.Override("conn_a", sdk.MethodUPI, routing.HealthForcedOpen)
	if m.Admit("conn_a", sdk.MethodUPI) || state(m, "conn_a") != routing.HealthForcedOpen {
		t.Fatal("forced open must exclude")
	}
	m.Override("conn_a", sdk.MethodUPI, "")
	other, _ := newMon()
	until := c.t.Add(20 * time.Second)
	other.Merge([]State{{ConnectionID: "conn_a", Method: sdk.MethodUPI, State: routing.HealthOpen, Since: c.t.Add(time.Second), OpenUntil: &until}})
	if state(other, "conn_a") != routing.HealthOpen {
		t.Fatal("shared snapshot open must converge")
	}
	h, stats := m.RoutingSnapshot()
	if h["conn_a"][sdk.MethodUPI].State != routing.HealthClosed || stats["conn_a|upi"].Successes < 0.99 {
		t.Fatalf("routing snapshot %+v %+v", h, stats)
	}
}
