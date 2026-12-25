package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/metrics"
)

// moduleFunc adapts a function to Module.
type moduleFunc func(m httpx.Mux)

func (f moduleFunc) Routes(m httpx.Mux) { f(m) }

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newTestServer builds a server without a database: only routes that need no dependencies
// (health, metrics, static, modules) are registered.
func newTestServer(t *testing.T, mut ...func(*Config)) (*Server, *metrics.Registry) {
	t.Helper()
	reg := metrics.NewRegistry()
	cfg := Config{Logger: quietLogger(), Metrics: reg, DisableRequestLogs: true,
		Dashboard: fstest.MapFS{}, Checkout: fstest.MapFS{}}
	for _, f := range mut {
		f(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s, reg
}

func do(t *testing.T, h http.Handler, method, target string, body string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type envelope struct {
	Error struct {
		Type      string `json:"type"`
		Code      string `json:"code"`
		Param     string `json:"param"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) envelope {
	t.Helper()
	var e envelope
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("not an error envelope (%d): %s", w.Code, w.Body.String())
	}
	return e
}

func TestFindPAN(t *testing.T) {
	cases := []struct {
		name, ct, body, field string
		found                 bool
	}{
		{"nested string", "application/json", `{"metadata":{"note":"card 4242 4242 4242 4242 thanks"}}`, "metadata.note", true},
		{"number value", "application/json", `{"a":[1,{"b":4111111111111111}]}`, "a[1].b", true},
		{"in a key", "application/json", `{"metadata":{"4000056655665556":"x"}}`, "metadata", true},
		{"not luhn", "application/json", `{"order_id":"1234567812345678"}`, "", false},
		{"amount", "application/json", `{"amount":50000,"currency":"INR"}`, "", false},
		{"form", "application/x-www-form-urlencoded", `n=5555555555554444`, "n", true},
		// Every body that reaches the scan is checked, whatever its declared type: a handler
		// decoding it as JSON must never see a card number the scan skipped (B-2).
		{"other type", "application/octet-stream", `4242424242424242`, "", true},
		{"xml", "application/xml", `<p><d>4242424242424242</d></p>`, "", true},
		{"no type", "", `descriptor=4242424242424242`, "", true},
		{"other type clean", "application/octet-stream", `order 1234567812345678`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			field, found := FindPAN(c.ct, []byte(c.body))
			if found != c.found {
				t.Fatalf("found=%v (field %q), want %v", found, field, c.found)
			}
			if c.found && !strings.HasPrefix(field, c.field) {
				t.Fatalf("field %q, want prefix %q", field, c.field)
			}
		})
	}
}

func TestUnknownRouteAndWrongMethodUseEnvelope(t *testing.T) {
	s, _ := newTestServer(t)
	w := do(t, s.Handler(), "GET", "/v1/nope", "")
	if w.Code != 404 {
		t.Fatalf("status %d", w.Code)
	}
	e := errCode(t, w)
	if e.Error.Code != "resource_missing" || e.Error.RequestID == "" || e.Error.RequestID != w.Header().Get(HeaderRequestID) {
		t.Fatalf("envelope %+v, header %q", e, w.Header().Get(HeaderRequestID))
	}
	w = do(t, s.Handler(), "DELETE", "/health/live", "")
	if w.Code != 405 || errCode(t, w).Error.Code != "method_not_allowed" || !strings.Contains(w.Header().Get("Allow"), "GET") {
		t.Fatalf("405: %d %s allow=%q", w.Code, w.Body.String(), w.Header().Get("Allow"))
	}
}

func TestSecurityHeadersAndRequestID(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) {
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	})
	w := do(t, s.Handler(), "GET", "/health/live", "", "X-Request-Id", "client-abc_123")
	h := w.Header()
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers %v", h)
	}
	if h.Get("Content-Security-Policy") != cspAPI {
		t.Fatalf("csp %q", h.Get("Content-Security-Policy"))
	}
	if h.Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS over plain HTTP")
	}
	if !strings.HasPrefix(h.Get(HeaderRequestID), "req_") || h.Get(HeaderClientRequestID) != "client-abc_123" {
		t.Fatalf("ids %q %q", h.Get(HeaderRequestID), h.Get(HeaderClientRequestID))
	}
	// An X-Request-Id with unsafe characters is not echoed.
	w = do(t, s.Handler(), "GET", "/health/live", "", "X-Request-Id", "bad\x01id")
	if w.Header().Get(HeaderClientRequestID) != "" {
		t.Fatal("echoed an invalid client request id")
	}
	// HTTPS terminated at a trusted proxy enables HSTS.
	r := httptest.NewRequest("GET", "/health/live", nil)
	r.RemoteAddr = "10.1.2.3:4000"
	r.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("no HSTS behind a TLS-terminating proxy")
	}
	// The dashboard gets its own policy.
	w = do(t, s.Handler(), "GET", "/dashboard/", "")
	if w.Header().Get("Content-Security-Policy") != cspDashboard {
		t.Fatalf("dashboard csp %q", w.Header().Get("Content-Security-Policy"))
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	cases := []struct{ remote, xff, want string }{
		{"203.0.113.9:1", "", "203.0.113.9"},
		{"203.0.113.9:1", "198.51.100.1", "203.0.113.9"},                  // untrusted peer: header ignored
		{"10.0.0.2:1", "198.51.100.1", "198.51.100.1"},                    // trusted proxy
		{"10.0.0.2:1", "1.1.1.1, 198.51.100.1, 10.0.0.7", "198.51.100.1"}, // right-most untrusted
		{"10.0.0.2:1", "garbage", "10.0.0.2"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := clientIP(r, trusted).String(); got != c.want {
			t.Errorf("%s / %q: got %s want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestRateLimiter(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := newRateLimiter(func() time.Time { return now })
	lim := RateLimit{Rate: 2, Burst: 3}
	for i := 0; i < 3; i++ {
		if d := l.take("k", lim); !d.allowed || d.remaining != 2-i {
			t.Fatalf("take %d: %+v", i, d)
		}
	}
	d := l.take("k", lim)
	if d.allowed || d.retryAfter <= 0 || d.retryAfter > time.Second {
		t.Fatalf("over burst: %+v", d)
	}
	if l.take("other", lim).allowed != true {
		t.Fatal("buckets are not per key")
	}
	now = now.Add(500 * time.Millisecond) // one token at 2/s
	if !l.take("k", lim).allowed {
		t.Fatal("no refill")
	}
	if l.take("k", lim).allowed {
		t.Fatal("refilled too much")
	}
}

func TestRateLimitResponse(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.RateLimits.Write = RateLimit{Rate: 0.001, Burst: 1} })
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: "ten_rl", Environment: "test"}
	r := httptest.NewRequest("POST", "/v1/x", nil)
	w := httptest.NewRecorder()
	if err := s.rateLimit(w, r, p); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get("RateLimit-Limit") != "1" || w.Header().Get("RateLimit-Remaining") != "0" {
		t.Fatalf("headers %v", w.Header())
	}
	err := s.rateLimit(httptest.NewRecorder(), r, p)
	rec := httptest.NewRecorder()
	httpx.Error(rec, r, err)
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || errCode(t, rec).Error.Code != "rate_limited" {
		t.Fatalf("429: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	// Reads have their own bucket.
	if err := s.rateLimit(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/x", nil), p); err != nil {
		t.Fatalf("read limited by write bucket: %v", err)
	}
}

// fakeStore is an in-memory IdempotencyStore.
type fakeStore struct {
	mu       sync.Mutex
	next     idempotency.Result
	begins   int
	complete []string
	stored   []byte
	resource string
	released int
	unlocked int
}

func (f *fakeStore) Begin(ctx context.Context, sc db.Scope, key, method, path string, hash []byte, _ ...string) (idempotency.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begins++
	return f.next, nil
}
func (f *fakeStore) Complete(ctx context.Context, sc db.Scope, key string, status int, body []byte, resourceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.complete = append(f.complete, key)
	f.stored, f.resource = body, resourceID
	return nil
}
func (f *fakeStore) Release(ctx context.Context, sc db.Scope, key string) error {
	f.released++
	return nil
}
func (f *fakeStore) Unlock(ctx context.Context, sc db.Scope, key string) error {
	f.unlocked++
	return nil
}

func TestIdempotency(t *testing.T) {
	store := &fakeStore{}
	s, _ := newTestServer(t, func(c *Config) { c.Idempotency = store })
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: "ten_i", Environment: "test"}
	status := 200
	body := `{"id":"pay_1","object":"payment"}`
	var seenKey string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKey = IdempotencyKey(r.Context())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	run := func(key string, mode IdempotencyMode) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/payments", strings.NewReader(`{"amount":1}`))
		if key != "" {
			r.Header.Set(HeaderIdempotencyKey, key)
		}
		st := &reqState{}
		r = r.WithContext(context.WithValue(r.Context(), stateKey{}, st))
		w := httptest.NewRecorder()
		s.idempotent(w, r, st, p, mode, []byte(`{"amount":1}`), h)
		return w
	}

	if w := run("", IdemRequired); w.Code != 400 || errCode(t, w).Error.Code != "idempotency_key_required" {
		t.Fatalf("missing key: %d %s", w.Code, w.Body.String())
	}
	if w := run("", IdemOptional); w.Code != 200 || store.begins != 0 {
		t.Fatalf("optional without key: %d begins=%d", w.Code, store.begins)
	}
	if w := run("bad key\x7f", IdemRequired); w.Code != 400 {
		t.Fatalf("invalid key accepted: %d", w.Code)
	}

	// First use: handler runs, the response is stored with its resource id.
	store.next = idempotency.Result{Outcome: idempotency.Proceed}
	w := run("k1", IdemRequired)
	if w.Code != 200 || seenKey != "k1" || store.resource != "pay_1" || len(store.complete) != 1 {
		t.Fatalf("proceed: %d key=%q resource=%q", w.Code, seenKey, store.resource)
	}

	// Completed duplicate: replayed with the header, handler not run.
	seenKey = ""
	store.next = idempotency.Result{Outcome: idempotency.Replay, Status: 200, Body: []byte(body)}
	w = run("k1", IdemRequired)
	if w.Code != 200 || w.Header().Get(HeaderReplayed) != "true" || seenKey != "" || !strings.Contains(w.Body.String(), "pay_1") {
		t.Fatalf("replay: %d %v %s", w.Code, w.Header(), w.Body.String())
	}

	store.next = idempotency.Result{Outcome: idempotency.InProgress}
	w = run("k1", IdemRequired)
	if w.Code != 409 || w.Header().Get("Retry-After") != "1" || errCode(t, w).Error.Code != "idempotency_request_in_progress" {
		t.Fatalf("in progress: %d %v %s", w.Code, w.Header(), w.Body.String())
	}

	store.next = idempotency.Result{Outcome: idempotency.Mismatch}
	w = run("k1", IdemRequired)
	if w.Code != 422 || errCode(t, w).Error.Code != "idempotency_key_reused" {
		t.Fatalf("mismatch: %d %s", w.Code, w.Body.String())
	}

	// 5xx: the key is released (and unlocked) instead of stored.
	store.next = idempotency.Result{Outcome: idempotency.Proceed}
	status, body = 503, `{"error":{"code":"provider_unavailable"}}`
	completes := len(store.complete)
	w = run("k2", IdemRequired)
	if w.Code != 503 || store.released != 1 || store.unlocked != 1 || len(store.complete) != completes {
		t.Fatalf("5xx: released=%d unlocked=%d completes=%d", store.released, store.unlocked, len(store.complete))
	}

	// A refused request (400) is released too, so the client may fix it and reuse the key.
	status, body = 400, `{"error":{"code":"invalid_request"}}`
	run("k3", IdemRequired)
	if store.released != 2 {
		t.Fatalf("400 not released: %d", store.released)
	}

	// "In progress, retry shortly" must not become the answer to every retry.
	status, body = 409, `{"error":{"code":"idempotency_request_in_progress"}}`
	run("k3b", IdemRequired)
	if store.released != 3 || len(store.complete) != completes {
		t.Fatalf("in progress: released=%d completes=%d", store.released, len(store.complete))
	}

	// A deterministic business error (409) is stored.
	status, body = 409, `{"error":{"code":"state_transition_invalid"}}`
	run("k4", IdemRequired)
	if len(store.complete) != completes+1 || store.resource != "" {
		t.Fatalf("409 not stored: %v resource=%q", store.complete, store.resource)
	}

	// Secrets shown once are not kept for replay.
	status, body = 200, `{"id":"key_1","object":"api_key","secret":"sk_test_xyz"}`
	run("k5", IdemRequired)
	if bytes.Contains(store.stored, []byte("sk_test_xyz")) || !bytes.Contains(store.stored, []byte("key_1")) {
		t.Fatalf("stored %s", store.stored)
	}
}

func TestBodyLimitPANAndPanicThroughRoutes(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) {
		c.RoutePolicies = map[string]RoutePolicy{
			"POST /v1/test/echo":  {Auth: AuthNone, Idempotency: IdemNone},
			"POST /v1/test/panic": {Auth: AuthNone, Idempotency: IdemNone},
		}
		c.Modules = []Module{moduleFunc(func(m httpx.Mux) {
			httpx.Route(m, "POST /v1/test/echo", func(w http.ResponseWriter, r *http.Request) error {
				var v map[string]any
				if err := httpx.Decode(w, r, &v); err != nil {
					return err
				}
				httpx.OK(w, v)
				return nil
			})
			m.Handle("POST /v1/test/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
		})}
	})
	h := s.Handler()
	if w := do(t, h, "POST", "/v1/test/echo", `{"a":"b"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"a":"b"`) {
		t.Fatalf("echo: %d %s", w.Code, w.Body.String())
	}
	w := do(t, h, "POST", "/v1/test/echo", `{"customer":{"note":"4242424242424242"}}`)
	if e := errCode(t, w); w.Code != 400 || e.Error.Code != "invalid_request" || e.Error.Param != "customer.note" {
		t.Fatalf("pan: %d %+v", w.Code, e)
	}
	big := `{"a":"` + strings.Repeat("x", 300<<10) + `"}`
	if w := do(t, h, "POST", "/v1/test/echo", big); w.Code != 413 {
		t.Fatalf("body limit: %d %s", w.Code, w.Body.String())
	}
	w = do(t, h, "POST", "/v1/test/panic", `{}`)
	if w.Code != 500 || errCode(t, w).Error.Code != "internal_error" {
		t.Fatalf("panic: %d %s", w.Code, w.Body.String())
	}
}

func TestAuthRequiredWithoutCredentials(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) {
		c.Modules = []Module{moduleFunc(func(m httpx.Mux) {
			httpx.Route(m, "GET /v1/test/private", func(w http.ResponseWriter, r *http.Request) error { return nil })
		})}
	})
	w := do(t, s.Handler(), "GET", "/v1/test/private", "")
	if w.Code != 401 || errCode(t, w).Error.Code != "authentication_required" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// Bad bearer key.
	w = do(t, s.Handler(), "GET", "/v1/test/private", "", "Authorization", "Bearer sk_test_nope")
	if w.Code != 401 || errCode(t, w).Error.Code != "authentication_failed" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestCORSPreflightAndModuleOptionsDoNotConflict(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) {
		c.Modules = []Module{moduleFunc(func(m httpx.Mux) {
			m.Handle("GET /v1/checkout/sessions/{id}/public", http.NotFoundHandler())
			// A module may register its own preflight; the built-in one supersedes it.
			m.Handle("OPTIONS /v1/checkout/sessions/{cs}/public", http.NotFoundHandler())
		})}
	})
	r := httptest.NewRequest("OPTIONS", "/v1/checkout/sessions/cs_1/public", nil)
	r.Header.Set("Origin", "https://shop.example")
	r.Header.Set("Access-Control-Request-Method", "GET")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "PayMesh-Client-Secret") {
		t.Fatalf("preflight: %d %v", w.Code, w.Header())
	}
	// Errors on CORS routes are readable cross-origin.
	w = do(t, s.Handler(), "GET", "/v1/checkout/sessions/cs_1/public", "")
	if w.Code != 401 || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("cors error: %d %v", w.Code, w.Header())
	}
	// Other API routes send no CORS headers.
	w = do(t, s.Handler(), "GET", "/v1/nope", "")
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS on a non-browser route")
	}
}

func TestMetricsEndpoint(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.MetricsToken = "scrape-token" })
	h := s.Handler()
	do(t, h, "GET", "/health/live", "")
	do(t, h, "GET", "/v1/unknown/thing", "")
	if w := do(t, h, "GET", "/metrics", ""); w.Code != 401 {
		t.Fatalf("metrics without token: %d", w.Code)
	}
	w := do(t, h, "GET", "/metrics", "", "Authorization", "Bearer scrape-token")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("metrics: %d %v", w.Code, w.Header())
	}
	out := w.Body.String()
	for _, want := range []string{
		`paymesh_http_requests_total{route="/health/live",method="GET",status_class="2xx"} 1`,
		`paymesh_http_requests_total{route="unmatched",method="GET",status_class="4xx"} 1`,
		`paymesh_http_request_duration_seconds_count{route="/health/live"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}

func TestDashboardAndCheckoutJS(t *testing.T) {
	dash := fstest.MapFS{
		"index.html":          {Data: []byte("<!doctype html><title>PayMesh</title>")},
		"assets/app-abc12.js": {Data: []byte("console.log(1)")},
		"favicon.svg":         {Data: []byte("<svg/>")},
	}
	co := fstest.MapFS{"checkout.js": {Data: []byte("window.PayMesh={}")}, "checkout.js.sri": {Data: []byte("sha384-abc\n")}}
	s, _ := newTestServer(t, func(c *Config) { c.Dashboard, c.Checkout = dash, co })
	h := s.Handler()

	w := do(t, h, "GET", "/dashboard/", "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(w.Body.String(), "PayMesh") {
		t.Fatalf("index: %d %v", w.Code, w.Header())
	}
	if w := do(t, h, "GET", "/dashboard/payments/pay_123", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "<title>") {
		t.Fatalf("spa fallback: %d", w.Code)
	}
	w = do(t, h, "GET", "/dashboard/assets/app-abc12.js", "")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") || w.Header().Get("ETag") == "" {
		t.Fatalf("asset: %d %v", w.Code, w.Header())
	}
	etag := w.Header().Get("ETag")
	if w := do(t, h, "GET", "/dashboard/assets/app-abc12.js", "", "If-None-Match", etag); w.Code != 304 {
		t.Fatalf("conditional: %d", w.Code)
	}
	if w := do(t, h, "GET", "/dashboard/assets/missing.js", ""); w.Code != 404 {
		t.Fatalf("missing asset: %d", w.Code)
	}
	if w := do(t, h, "GET", "/dashboard", ""); w.Code != 301 || w.Header().Get("Location") != "/dashboard/" {
		t.Fatalf("redirect: %d %v", w.Code, w.Header())
	}
	// A build without the landing page sends the site root to the dashboard.
	if w := do(t, h, "GET", "/", ""); w.Code != 302 || w.Header().Get("Location") != "/dashboard/" {
		t.Fatalf("root without a landing page: %d %v", w.Code, w.Header())
	}
	// With the landing page built, the site root serves it: never cached, same-origin scripts
	// only, not frameable. Only the exact root path is the landing page.
	dash["landing.html"] = &fstest.MapFile{Data: []byte("<!doctype html><title>PayMesh landing</title>")}
	s3, _ := newTestServer(t, func(c *Config) { c.Dashboard, c.Checkout = dash, co })
	w = do(t, s3.Handler(), "GET", "/", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "PayMesh landing") ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("landing page: %d %v", w.Code, w.Header())
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") ||
		!strings.Contains(csp, "frame-ancestors 'none'") || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("landing page security headers: %v", w.Header())
	}
	if w := do(t, s3.Handler(), "GET", "/landing.html", ""); w.Code != 404 {
		t.Fatalf("only the root path is the landing page: %d", w.Code)
	}

	// The Help page is the third page of the build, at /help, with the same headers. A build
	// without it says so instead of serving the dashboard in its place.
	if w := do(t, s3.Handler(), "GET", "/help", ""); w.Code != 503 || !strings.Contains(w.Body.String(), "make web") {
		t.Fatalf("help without a help page: %d %s", w.Code, w.Body.String())
	}
	dash["help.html"] = &fstest.MapFile{Data: []byte("<!doctype html><title>PayMesh help</title>")}
	dash["paymesh-production-setup-guide.pdf"] = &fstest.MapFile{Data: []byte("%PDF-1.4\n%%EOF\n")}
	s4, _ := newTestServer(t, func(c *Config) { c.Dashboard, c.Checkout = dash, co })
	w = do(t, s4.Handler(), "GET", "/help", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "PayMesh help") ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("help page: %d %v", w.Code, w.Header())
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != cspDashboard || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("help page security headers: %v", w.Header())
	}
	if w := do(t, s4.Handler(), "GET", "/help/", ""); w.Code != 301 || w.Header().Get("Location") != "/help" {
		t.Fatalf("help with a trailing slash: %d %v", w.Code, w.Header())
	}
	if w := do(t, s4.Handler(), "GET", "/help.html", ""); w.Code != 404 {
		t.Fatalf("only /help is the help page: %d", w.Code)
	}
	// The setup guide it links to is one of the dashboard's files, served as a PDF.
	w = do(t, s4.Handler(), "GET", "/dashboard/paymesh-production-setup-guide.pdf", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(w.Body.String(), "%PDF-") ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("ETag") == "" {
		t.Fatalf("setup guide: %d %v", w.Code, w.Header())
	}

	w = do(t, h, "GET", "/checkout/v1/checkout.js", "")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") ||
		w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" ||
		w.Header().Get("Cache-Control") != "public, max-age=300" || w.Header().Get("PayMesh-Integrity") != "sha384-abc" {
		t.Fatalf("checkout.js: %d %v", w.Code, w.Header())
	}

	// Without a build both answer 503 instead of failing.
	s2, _ := newTestServer(t)
	if w := do(t, s2.Handler(), "GET", "/dashboard/", ""); w.Code != 503 {
		t.Fatalf("unbuilt dashboard: %d", w.Code)
	}
	if w := do(t, s2.Handler(), "GET", "/checkout/v1/checkout.js", ""); w.Code != 503 {
		t.Fatalf("unbuilt checkout.js: %d", w.Code)
	}
}

func TestHealth(t *testing.T) {
	fail := false
	s, _ := newTestServer(t, func(c *Config) {
		c.ReadyChecks = map[string]func(context.Context) error{"kek": func(context.Context) error {
			if fail {
				return io.ErrUnexpectedEOF
			}
			return nil
		}}
		c.Version = "1.2.3"
	})
	h := s.Handler()
	if w := do(t, h, "GET", "/health/live", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := do(t, h, "GET", "/health/ready", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	fail = true
	w := do(t, h, "GET", "/health/ready", "")
	if w.Code != 503 || strings.Contains(w.Body.String(), "kek") {
		t.Fatalf("ready must not leak details: %d %s", w.Code, w.Body.String())
	}
	if w := do(t, h, "GET", "/health/details", ""); w.Code != 401 {
		t.Fatalf("details without auth: %d", w.Code)
	}
	s2, _ := newTestServer(t, func(c *Config) { c.PublicHealthDetails = true; c.Version = "9.9.9" })
	w = do(t, s2.Handler(), "GET", "/health/details", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"version":"9.9.9"`) {
		t.Fatalf("public details: %d %s", w.Code, w.Body.String())
	}
}

func TestAdminAccess(t *testing.T) {
	req := func(p *auth.Principal) *http.Request {
		r := httptest.NewRequest("GET", "/v1/admin/x", nil)
		return r.WithContext(httpx.WithPrincipal(r.Context(), p))
	}
	secret := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: "t", Environment: "test"}
	restricted := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: "t", Environment: "test",
		Scopes: []string{auth.ScopeAuditRead, auth.ScopeAPIKeysWrite}}
	pk := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "publishable", TenantID: "t", Environment: "test"}
	dev := &auth.Principal{Kind: auth.KindUser, Role: auth.RoleDeveloper, TenantID: "t", Environment: "live"}
	owner := &auth.Principal{Kind: auth.KindUser, Role: auth.RoleOwner, TenantID: "t", Environment: "live"}

	check := func(name string, p *auth.Principal, scope string, restrictedOK bool, roles []string, want bool) {
		t.Helper()
		_, err := adminAccess(req(p), scope, restrictedOK, roles...)
		if (err == nil) != want {
			t.Errorf("%s: allowed=%v want %v (%v)", name, err == nil, want, err)
		}
	}
	check("secret key, no scope", secret, "", false, nil, true)
	check("secret key cannot act_as", secret, auth.ScopePlatformActAs, false, nil, false)
	check("restricted key on scope-less endpoint", restricted, auth.ScopeAPIKeysWrite, false, nil, false)
	check("restricted key with listed scope", restricted, auth.ScopeAuditRead, true, nil, true)
	check("publishable key", pk, "", false, nil, false)
	check("developer not in roles", dev, "", false, []string{auth.RoleOwner, auth.RoleAdmin}, false)
	check("owner", owner, auth.ScopeUsersWrite, false, []string{auth.RoleOwner, auth.RoleAdmin}, true)
}

func TestRollHoursAndScrubAndSettings(t *testing.T) {
	i := func(v int) *int { return &v }
	if h, err := (apiKeyRollRequest{OverlapHours: i(24)}).hours(); err != nil || h != 24 {
		t.Fatal(h, err)
	}
	if h, err := (apiKeyRollRequest{ExpiresInHours: i(5), OldKeyExpiresInHours: i(5)}).hours(); err != nil || h != 5 {
		t.Fatal(h, err)
	}
	if _, err := (apiKeyRollRequest{ExpiresInHours: i(5), OverlapHours: i(6)}).hours(); err == nil {
		t.Fatal("conflicting spellings accepted")
	}
	if _, err := (apiKeyRollRequest{OverlapHours: i(169)}).hours(); err == nil {
		t.Fatal("169 hours accepted")
	}
	if h, _ := (apiKeyRollRequest{}).hours(); h != 0 {
		t.Fatal("default must be immediate expiry")
	}

	merged, changed, err := mergeSettings([]byte(`{"decline_as_error":true,"review_window_hours":4}`),
		[]byte(`{"decline_as_error":null,"risk_fail_mode":"closed","review_window_hours":4}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(merged), "decline_as_error") || !strings.Contains(string(merged), "risk_fail_mode") {
		t.Fatalf("merged %s", merged)
	}
	if strings.Join(changed, ",") != "decline_as_error,risk_fail_mode" {
		t.Fatalf("changed %v", changed)
	}
	if _, _, err := mergeSettings(nil, []byte(`{"no_such_setting":1}`)); err == nil {
		t.Fatal("unknown setting accepted")
	}
	if _, _, err := mergeSettings(nil, []byte(`{"risk_fail_mode":"sometimes"}`)); err == nil {
		t.Fatal("invalid extra setting accepted")
	}
}

func TestSimulatorTokenAndCSP(t *testing.T) {
	s, _ := newTestServer(t)
	a, b := s.simToken("3ds", "sbx_pay_00aa11bb22cc"), s.simToken("upi", "sbx_pay_00aa11bb22cc")
	if a == b || a != s.simToken("3ds", "sbx_pay_00aa11bb22cc") {
		t.Fatal("token must be deterministic per kind and id")
	}
	w := httptest.NewRecorder()
	s.renderSim(w, 200, simView{Title: "T<script>", Message: "<b>x</b>"})
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "style-src 'nonce-") || strings.Contains(csp, "script-src") {
		t.Fatalf("csp %q", csp)
	}
	if strings.Contains(w.Body.String(), "<script>") || strings.Contains(w.Body.String(), "<b>x</b>") {
		t.Fatal("template did not escape")
	}
	if formatMinor(123456, "inr") != "INR 1234.56" || formatMinor(500, "JPY") != "JPY 500" {
		t.Fatal(formatMinor(123456, "inr"))
	}
}
