package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/ratelimit"
	"github.com/paymesh/paymesh/internal/testdb"
)

// The decision of both stores is rendered from the bucket state after the request: tokens left
// and whether one was taken (decide). The values are those of the in-memory limiter's test
// scenario (burst 3 at 2 tokens/s).
func TestDecide(t *testing.T) {
	lim := RateLimit{Rate: 2, Burst: 3}
	cases := []struct {
		tokens    float64
		allowed   bool
		remaining int
		reset     time.Duration
		retry     time.Duration
	}{
		{2, true, 2, 500 * time.Millisecond, 0},  // first request of a full bucket
		{0, true, 0, 1500 * time.Millisecond, 0}, // last token
		{0, false, 0, 1500 * time.Millisecond, 500 * time.Millisecond},
		{0.5, false, 0, 1250 * time.Millisecond, 250 * time.Millisecond},
		{1.75, true, 1, 625 * time.Millisecond, 0},
	}
	for _, c := range cases {
		d := decide(c.tokens, c.allowed, lim)
		if d.allowed != c.allowed || d.limit != 3 || d.remaining != c.remaining || d.reset != c.reset || d.retryAfter != c.retry {
			t.Errorf("decide(%v, %v) = %+v", c.tokens, c.allowed, d)
		}
	}
	w := httptest.NewRecorder()
	setRateHeaders(w, decide(0.5, false, lim))
	if w.Header().Get("RateLimit-Limit") != "3" || w.Header().Get("RateLimit-Remaining") != "0" || w.Header().Get("RateLimit-Reset") != "2" {
		t.Fatalf("headers %v", w.Header())
	}
}

func TestRateLimitStoreConfig(t *testing.T) {
	if _, err := New(Config{Logger: quietLogger(), Metrics: metrics.NewRegistry(), DisableRequestLogs: true,
		RateLimits: RateLimits{Store: RateLimitStorePostgres}}); err == nil || !strings.Contains(err.Error(), "needs a database") {
		t.Fatalf("postgres store without a database: %v", err)
	}
	if _, err := New(Config{Logger: quietLogger(), Metrics: metrics.NewRegistry(), DisableRequestLogs: true,
		RateLimits: RateLimits{Store: "redis"}}); err == nil {
		t.Fatal("unknown store accepted")
	}
	s, _ := newTestServer(t)
	if s.cfg.RateLimits.Store != RateLimitStoreMemory || s.limiter.shared != nil || s.loginLimiter.shared != nil {
		t.Fatalf("default store %q", s.cfg.RateLimits.Store)
	}
}

// The operator's limits (PAYMESH_RATE_LIMIT_{WRITE,READ}_{RPS,BURST}) reach the server; the
// sign-in limit is not configurable.
func TestApplyConfigRateLimits(t *testing.T) {
	var c Config
	c.ApplyConfig(&config.Config{RateLimitStore: "postgres",
		RateLimitWrite: config.RateLimit{RPS: 250, Burst: 500}, RateLimitRead: config.RateLimit{RPS: 1000, Burst: 2000}})
	if c.RateLimits.Store != RateLimitStorePostgres || c.RateLimits.Write != (RateLimit{Rate: 250, Burst: 500}) ||
		c.RateLimits.Read != (RateLimit{Rate: 1000, Burst: 2000}) || c.RateLimits.Login != (RateLimit{}) {
		t.Fatalf("rate limits %+v", c.RateLimits)
	}
	c = Config{}
	c.ApplyConfig(&config.Config{}) // zero values keep New's defaults
	if c.RateLimits.Write != (RateLimit{}) || c.RateLimits.Read != (RateLimit{}) {
		t.Fatalf("zero config set limits: %+v", c.RateLimits)
	}
}

// With the shared store configured and its database unreachable, requests are decided by the
// process-local buckets: allowed (never a 500), with the usual headers, and refused with 429
// once the local bucket is empty.
func TestSharedStoreUnreachableFallsBackToMemory(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://paymesh@127.0.0.1:1/paymesh?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s, reg := newTestServer(t, func(c *Config) {
		c.DB = &db.DB{Pool: pool}
		c.RateLimits = RateLimits{Store: RateLimitStorePostgres, Write: RateLimit{Rate: 0.001, Burst: 2},
			Login: RateLimit{Rate: 0.001, Burst: 1}}
	})
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: "ten_rl", Environment: "test"}
	r := httptest.NewRequest("POST", "/v1/x", nil)
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		if err := s.rateLimit(w, r, p); err != nil {
			t.Fatalf("request %d refused while the store is down: %v", i, err)
		}
		if w.Header().Get("RateLimit-Limit") != "2" || w.Header().Get("RateLimit-Remaining") != strconv.Itoa(1-i) {
			t.Fatalf("request %d headers %v", i, w.Header())
		}
	}
	err = s.rateLimit(httptest.NewRecorder(), r, p)
	rec := httptest.NewRecorder()
	httpx.Error(rec, r, err)
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || errCode(t, rec).Error.Code != "rate_limited" {
		t.Fatalf("local bucket empty: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	if err := s.limitLogin(httptest.NewRecorder(), "ip|192.0.2.1"); err != nil {
		t.Fatalf("login refused while the store is down: %v", err)
	}
	if err := s.limitLogin(httptest.NewRecorder(), "ip|192.0.2.1"); err == nil {
		t.Fatal("local login bucket not applied")
	}
	// Six decisions (the first sign-in also takes from its network's bucket): the first failed
	// statement starts the back-off, the others skip the database (or fail again on a very slow
	// host); each is counted.
	fallbacks := reg.NewCounterVec(metrics.RateLimitFallbackTotal, "", "reason")
	errs, skipped := fallbacks.With("error").Value()+fallbacks.With("timeout").Value(), fallbacks.With("backoff").Value()
	if errs < 1 || errs+skipped != 6 {
		t.Fatalf("fallbacks counted: %v failed, %v skipped", errs, skipped)
	}
}

// sharedReplica is an API server on d with the postgres store, as one of several replicas.
// The store's timeout is raised: on a host running many test packages against one server a
// statement can exceed the production 50 ms, and the fallback would decide instead.
func sharedReplica(t *testing.T, d *db.DB, lim RateLimits) *Server {
	t.Helper()
	lim.Store = RateLimitStorePostgres
	s, reg := newTestServer(t, func(c *Config) {
		c.DB = d
		c.Keys = auth.NewKeys(d, []byte("api-test-pepper-0123456789abcdef"))
		c.Users = &auth.Users{DB: d}
		c.RateLimits = lim
	})
	shared := ratelimit.New(ratelimit.Config{DB: d, Logger: quietLogger(), Metrics: reg, Timeout: 10 * time.Second})
	s.limiter.shared, s.loginLimiter.shared = shared, shared
	return s
}

func secretKey(t *testing.T, s *Server, d *db.DB, tenantID string) string {
	t.Helper()
	var k *auth.APIKey
	ctx := context.Background()
	err := d.Tenant(ctx, db.Scope{TenantID: tenantID, Environment: "test"}, func(tx db.Tx) error {
		var err error
		k, err = s.cfg.Keys.Create(ctx, tx, auth.NewKeySpec{TenantID: tenantID, Environment: "test", Kind: "secret", Name: "rl"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return k.Secret
}

// With the postgres store the 429 and the RateLimit-* headers are exactly those of the memory
// store for the same sequence of requests (TestRateLimitResponse, on both stores).
func TestSharedRateLimitResponseMatchesMemory(t *testing.T) {
	d := testdb.New(t)
	lim := RateLimits{Write: RateLimit{Rate: 0.001, Burst: 2}, Read: RateLimit{Rate: 0.001, Burst: 3}}
	shared := sharedReplica(t, d, lim)
	mem, _ := newTestServer(t, func(c *Config) { c.RateLimits = lim })
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: "ten_rl", Environment: "test"}
	cs := &auth.Principal{Kind: auth.KindCheckout, TenantID: "ten_rl", Environment: "test", CheckoutSessionID: "cs_rl"}
	steps := []struct {
		method string
		p      *auth.Principal
	}{
		{"POST", p}, {"POST", p}, {"POST", p}, {"GET", p}, {"POST", cs}, {"GET", p}, {"GET", p}, {"GET", p}, {"POST", cs}, {"POST", cs},
	}
	for i, st := range steps {
		var got [2]http.Header
		var codes [2]int
		for j, s := range []*Server{mem, shared} {
			r := httptest.NewRequest(st.method, "/v1/x", nil)
			w := httptest.NewRecorder()
			if err := s.rateLimit(w, r, st.p); err != nil {
				httpx.Error(w, r, err)
			}
			got[j], codes[j] = w.Header(), w.Code
			if w.Code != 200 && (w.Code != 429 || errCode(t, w).Error.Code != "rate_limited") {
				t.Fatalf("step %d store %d: %d %s", i, j, w.Code, w.Body.String())
			}
		}
		if codes[0] != codes[1] {
			t.Fatalf("step %d: memory %d, postgres %d", i, codes[0], codes[1])
		}
		for _, h := range []string{"RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset", "Retry-After"} {
			if got[0].Get(h) != got[1].Get(h) {
				t.Fatalf("step %d %s: memory %q, postgres %q", i, h, got[0].Get(h), got[1].Get(h))
			}
		}
	}
}

// Two API replicas on one database share the tenant's budget and the sign-in budget, through
// the whole HTTP stack.
func TestSharedRateLimitsAcrossReplicas(t *testing.T) {
	d := testdb.New(t)
	tenantID := testdb.SeedTenant(t, d, "ten_rlshared")
	lim := RateLimits{Read: RateLimit{Rate: 0.001, Burst: 3}, Login: RateLimit{Rate: 0.001, Burst: 4}}
	a := sharedReplica(t, d, lim)
	b := sharedReplica(t, d, lim)
	sk := secretKey(t, a, d, tenantID)
	hdr := []string{"Authorization", "Bearer " + sk}

	// Reads: 3 shared tokens across both replicas, then 429 on either.
	for i, s := range []*Server{a, b, a} {
		w := do(t, s.Handler(), "GET", "/v1/admin/tenant", "", hdr...)
		if w.Code != 200 || w.Header().Get("RateLimit-Limit") != "3" || w.Header().Get("RateLimit-Remaining") != strconv.Itoa(2-i) {
			t.Fatalf("read %d: %d %v %s", i, w.Code, w.Header(), w.Body.String())
		}
	}
	for _, s := range []*Server{b, a} {
		w := do(t, s.Handler(), "GET", "/v1/admin/tenant", "", hdr...)
		if w.Code != 429 || errCode(t, w).Error.Code != "rate_limited" || w.Header().Get("Retry-After") == "" ||
			w.Header().Get("RateLimit-Limit") != "3" || w.Header().Get("RateLimit-Remaining") != "0" || w.Header().Get("RateLimit-Reset") == "0" {
			t.Fatalf("read over the shared budget: %d %v %s", w.Code, w.Header(), w.Body.String())
		}
	}

	// Sign-in: 4 attempts from one address across both replicas, then 429 on either.
	login := `{"email":"nobody@example.com","password":"wrong-password"}`
	for i := 0; i < 4; i++ {
		s := []*Server{a, b}[i%2]
		if w := do(t, s.Handler(), "POST", "/v1/auth/login", login); w.Code == 429 || w.Code >= 500 {
			t.Fatalf("attempt %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	for _, s := range []*Server{a, b} {
		w := do(t, s.Handler(), "POST", "/v1/auth/login", login)
		if w.Code != 429 || errCode(t, w).Error.Code != "rate_limited" || w.Header().Get("Retry-After") == "" ||
			w.Header().Get("RateLimit-Limit") != "4" {
			t.Fatalf("sign-in over the shared budget: %d %v %s", w.Code, w.Header(), w.Body.String())
		}
	}
}

// When the shared store fails (here: its table is gone, as when the migration was not applied)
// requests still succeed, decided by the process-local buckets.
func TestSharedStoreFailureServesRequests(t *testing.T) {
	d := testdb.New(t)
	tenantID := testdb.SeedTenant(t, d, "ten_rlfail")
	s := sharedReplica(t, d, RateLimits{Read: RateLimit{Rate: 0.001, Burst: 2}})
	sk := secretKey(t, s, d, tenantID)
	if _, err := d.Pool.Exec(context.Background(), `ALTER TABLE rate_limit_buckets RENAME TO rate_limit_buckets_gone`); err != nil {
		t.Fatal(err)
	}
	hdr := []string{"Authorization", "Bearer " + sk}
	for i := 0; i < 2; i++ {
		w := do(t, s.Handler(), "GET", "/v1/admin/tenant", "", hdr...)
		if w.Code != 200 || w.Header().Get("RateLimit-Remaining") != strconv.Itoa(1-i) {
			t.Fatalf("read %d with the store down: %d %v %s", i, w.Code, w.Header(), w.Body.String())
		}
	}
	if w := do(t, s.Handler(), "GET", "/v1/admin/tenant", "", hdr...); w.Code != 429 {
		t.Fatalf("local limit not applied: %d %s", w.Code, w.Body.String())
	}
}
