package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/metrics"
)

// A full bucket map forgets the fullest buckets first; an emptied one keeps its state, so filling the
// map with fresh keys does not reset a limit.
func TestMemoryLimiterEvictsFullestFirst(t *testing.T) {
	defer func(n int) { maxBuckets = n }(maxBuckets)
	maxBuckets = 8
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	l := newRateLimiter(func() time.Time { return now })
	lim := RateLimit{Rate: 0.001, Burst: 3}
	for range lim.Burst {
		l.take("drained", lim)
	}
	if l.take("drained", lim).allowed {
		t.Fatal("not drained")
	}
	l.take("half", lim)
	for i := range 50 {
		l.take(fmt.Sprintf("fresh%d", i), lim)
		l.take(fmt.Sprintf("fresh%d", i), lim) // partly used, fuller than "drained"
		if len(l.buckets) > maxBuckets {
			t.Fatalf("%d buckets", len(l.buckets))
		}
	}
	if l.take("drained", lim).allowed {
		t.Fatal("the emptied bucket was reset by the eviction")
	}
	// peek neither takes nor creates.
	if l.peek("drained", lim).allowed || !l.peek("unknown", lim).allowed {
		t.Fatal("peek")
	}
	if _, ok := l.buckets["unknown"]; ok {
		t.Fatal("peek created a bucket")
	}
}

func TestWideBlock(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.77":             "203.0.113.0/24",
		"2001:db8:1:2::/64":        "2001:db8:1::/48",
		"2001:db8:aaaa:bbbb::1":    "2001:db8:aaaa::/48",
		"":                         "",
		"not-an-address":           "",
		"2001:db8:1:2:3:4:5:6/128": "2001:db8:1::/48",
	} {
		if got := wideBlock(in); got != want {
			t.Errorf("wideBlock(%q) = %q, want %q", in, got, want)
		}
	}
}

// Many addresses of one network share a sign-in bucket besides their own.
func TestLoginNetworkBucket(t *testing.T) {
	s, err := New(Config{Logger: quietLogger(), Metrics: metrics.NewRegistry(), DisableRequestLogs: true,
		RateLimits: RateLimits{LoginNetwork: RateLimit{Rate: 0.001, Burst: 4}}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if err := s.limitLogin(httptest.NewRecorder(), fmt.Sprintf("ip|198.51.100.%d", i)); err != nil {
			t.Fatalf("address %d: %v", i, err)
		}
	}
	if err := s.limitLogin(httptest.NewRecorder(), "ip|198.51.100.200"); err == nil {
		t.Fatal("the network's budget was not shared")
	}
	if err := s.limitLogin(httptest.NewRecorder(), "ip|198.51.101.1"); err != nil {
		t.Fatalf("another network: %v", err)
	}
	if err := s.limitLogin(httptest.NewRecorder(), "reset-ip|198.51.100.1"); err != nil {
		t.Fatalf("password reset has a bucket of its own: %v", err)
	}
	for i := range 6 { // other keys (accounts, re-authentication) have no network bucket
		if err := s.limitLogin(httptest.NewRecorder(), fmt.Sprintf("email|a%d@example.com", i)); err != nil {
			t.Fatal(err)
		}
	}
}

// An address that keeps sending refused credentials is turned away before they are looked up;
// accepted credentials never use up its budget, and other addresses are not affected.
func TestAuthFailuresLimitedPerAddress(t *testing.T) {
	it := newITest(t)
	it.srv.cfg.RateLimits.AuthFailure = RateLimit{Rate: 0.001, Burst: 3}
	good := bearerH(it.key(it.s.TenantID, "test", "secret"))
	from := func(addr string, hdr ...string) resp {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/payments", nil)
		r.RemoteAddr = addr + ":5000"
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		it.h.ServeHTTP(w, r)
		return resp{code: w.Code, hdr: w.Header(), body: w.Body.Bytes(), raw: w}
	}
	const a, b = "203.0.113.10", "203.0.113.11"
	for i := range 10 {
		if r := from(a, good...); r.code != 200 {
			t.Fatalf("good key %d: %d %s", i, r.code, r.body)
		}
	}
	bad := bearerH("sk_test_" + strings.Repeat("x", 32))
	cookie := []string{"Cookie", auth.CookieName + "=forged-session"}
	for i, h := range [][]string{bad, cookie, bad} {
		if r := from(a, h...); r.code != http.StatusUnauthorized {
			t.Fatalf("refused credential %d: %d %s", i, r.code, r.body)
		}
	}
	// A key not seen yet is turned away with the unknown ones; one that authenticated lately (a
	// neighbour behind the same NAT spent the budget) still gets in.
	fresh := bearerH(it.key(it.s.TenantID, "test", "secret"))
	for _, h := range [][]string{bad, cookie, fresh} {
		r := from(a, h...)
		if r.code != http.StatusTooManyRequests || r.errCode() != "rate_limited" || r.hdr.Get("Retry-After") == "" {
			t.Fatalf("after the budget: %d %s", r.code, r.body)
		}
	}
	if r := from(a, good...); r.code != 200 {
		t.Fatalf("a key that authenticated lately, after the budget: %d %s", r.code, r.body)
	}
	if r := from(a); r.code != http.StatusUnauthorized { // no credential: nothing to look up
		t.Fatalf("without a credential: %d", r.code)
	}
	if r := from(b, good...); r.code != 200 {
		t.Fatalf("another address: %d %s", r.code, r.body)
	}
	if r := from(b, bad...); r.code != http.StatusUnauthorized {
		t.Fatalf("another address's first failure: %d", r.code)
	}
}
