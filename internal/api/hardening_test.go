package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
)

// echoModule registers JSON echo handlers on the given patterns.
func echoModule(patterns ...string) Module {
	return moduleFunc(func(m httpx.Mux) {
		for _, p := range patterns {
			httpx.Route(m, p, func(w http.ResponseWriter, r *http.Request) error {
				var v map[string]any
				if err := httpx.Decode(w, r, &v); err != nil {
					return err
				}
				httpx.OK(w, v)
				return nil
			})
		}
	})
}

func send(h http.Handler, method, target, body string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestAPIBodiesMustBeJSON: a /v1 body declared as anything but JSON is refused with 415 before
// a handler decodes it (B-2: the handlers parse JSON whatever the header says, so an XML or
// octet-stream body used to slip card numbers past the scan; A-10/B-3: a cross-site text/plain
// form reached the login decoder).
func TestAPIBodiesMustBeJSON(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) {
		c.RoutePolicies = map[string]RoutePolicy{"POST /v1/test/echo": {Auth: AuthNone, Idempotency: IdemNone}}
		c.Modules = []Module{echoModule("POST /v1/test/echo")}
	})
	h := s.Handler()
	body := `{"customer":{"note":"4242424242424242"}}`
	for _, ct := range []string{"application/xml", "application/octet-stream", "image/png", "text/plain",
		"application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		w := send(h, "POST", "/v1/test/echo", body, "Content-Type", ct)
		if w.Code != http.StatusUnsupportedMediaType || errCode(t, w).Error.Code != "unsupported_media_type" {
			t.Fatalf("%s: %d %s", ct, w.Code, w.Body)
		}
	}
	// JSON (with parameters or a +json suffix) passes, and the card number is still caught.
	for _, ct := range []string{"application/json", "application/json; charset=utf-8", "application/merge-patch+json", ""} {
		w := send(h, "POST", "/v1/test/echo", body, "Content-Type", ct)
		if w.Code != http.StatusBadRequest || errCode(t, w).Error.Param != "customer.note" {
			t.Fatalf("%q: %d %s", ct, w.Code, w.Body)
		}
		if w := send(h, "POST", "/v1/test/echo", `{"a":"b"}`, "Content-Type", ct); w.Code != 200 {
			t.Fatalf("%q clean body: %d %s", ct, w.Code, w.Body)
		}
	}
	// A body-less POST with a stray header is fine (curl -X POST -H ...).
	if w := send(h, "POST", "/v1/test/echo", "", "Content-Type", "application/x-www-form-urlencoded"); w.Code != 200 {
		t.Fatalf("empty form body: %d %s", w.Code, w.Body)
	}
	// Without a Content-Type every body is scanned as text.
	if w := send(h, "POST", "/v1/test/echo", `<x>4242424242424242</x>`); w.Code != http.StatusBadRequest {
		t.Fatalf("untyped body: %d %s", w.Code, w.Body)
	}
}

// TestCookieRoutesRefuseCrossSite: login, invitation acceptance and logout refuse cross-site
// browser requests (login CSRF), while same-origin pages, the vite dev proxy and non-browser
// clients pass.
func TestCookieRoutesRefuseCrossSite(t *testing.T) {
	pol := builtinPolicies()
	for _, p := range []string{"POST /v1/auth/login", "POST /v1/auth/invitations/accept", "POST /v1/auth/logout"} {
		if !pol[normalizePattern(p)].SameOrigin {
			t.Fatalf("%s must refuse cross-site requests", p)
		}
	}
	s, _ := newTestServer(t, func(c *Config) {
		c.BaseURL = "https://pay.example.com"
		c.RoutePolicies = map[string]RoutePolicy{"POST /v1/test/login": {Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true, SameOrigin: true}}
		c.Modules = []Module{echoModule("POST /v1/test/login")}
	})
	h := s.Handler()
	cases := []struct {
		name string
		hdr  []string
		ok   bool
	}{
		{"cross-site fetch", []string{"Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example"}, false},
		{"sibling site", []string{"Sec-Fetch-Site", "same-site", "Origin", "https://evil.example.com"}, false},
		{"foreign origin, no fetch metadata", []string{"Origin", "https://evil.example"}, false},
		{"same origin", []string{"Sec-Fetch-Site", "same-origin", "Origin", "https://pay.example.com"}, true},
		{"vite proxy", []string{"Sec-Fetch-Site", "same-origin", "Origin", "http://localhost:5173"}, true},
		{"no-referrer page", []string{"Origin", "null"}, true},
		{"configured base URL", []string{"Origin", "https://pay.example.com"}, true},
		{"non-browser client", nil, true},
	}
	for _, c := range cases {
		hdr := append([]string{"Content-Type", "application/json"}, c.hdr...)
		w := send(h, "POST", "/v1/test/login", `{"email":"a@example.com"}`, hdr...)
		if (w.Code == 200) != c.ok {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
}

// TestPublicPageLimits: unauthenticated routes that create rows or call providers are bounded
// per client address and per object (B-4, B-5, C-1, C-4, C-5).
func TestPublicPageLimits(t *testing.T) {
	ok := func(w http.ResponseWriter, _ *http.Request) error { httpx.OK(w, map[string]string{}); return nil }
	s, _ := newTestServer(t, func(c *Config) {
		c.Modules = []Module{moduleFunc(func(m httpx.Mux) {
			httpx.Route(m, "POST /pay/{token}", ok)
			httpx.Route(m, "GET /checkout/return/{attempt_id}", ok)
			httpx.Route(m, "POST /checkout/return/{attempt_id}/done", ok)
			httpx.Route(m, "POST /hooks/{provider_code}/{connection_id}", ok)
		})}
	})
	h := s.Handler()
	call := func(method, target, ip string) int {
		r := httptest.NewRequest(method, target, strings.NewReader(""))
		r.RemoteAddr = net.JoinHostPort(ip, "40000")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	// Payment link: 20 sessions from one address, then 429; another address still gets in.
	for i := 0; i < 20; i++ {
		if c := call("POST", "/pay/plink_a", "198.51.100.7"); c != 200 {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	if c := call("POST", "/pay/plink_a", "198.51.100.7"); c != http.StatusTooManyRequests {
		t.Fatalf("21st session from one address: %d", c)
	}
	if c := call("POST", "/pay/plink_a", "198.51.100.8"); c != 200 {
		t.Fatalf("other address: %d", c)
	}
	// One link driven from many addresses is bounded by its own bucket (burst 30).
	n := 0
	for i := 0; i < 40; i++ {
		if call("POST", "/pay/plink_b", "203.0.113."+strconv.Itoa(i+1)) == 200 {
			n++
		}
	}
	if n != 30 {
		t.Fatalf("link bucket let %d of 40 through, want 30", n)
	}
	// IPv6 clients share a /64.
	for i := 0; i < 20; i++ {
		call("POST", "/pay/plink_c", "2001:db8:1:2::"+strconv.Itoa(i+1))
	}
	if c := call("POST", "/pay/plink_c", "2001:db8:1:2::ffff"); c != http.StatusTooManyRequests {
		t.Fatalf("same /64: %d", c)
	}
	// Provider return: at most 5 status checks of one attempt in a burst.
	n = 0
	for i := 0; i < 10; i++ {
		if call("GET", "/checkout/return/att_1", "198.51.100.9") == 200 {
			n++
		}
	}
	if n != 5 {
		t.Fatalf("return bucket let %d of 10 through, want 5", n)
	}
	// PayU returns the customer with a cross-site form post that names the masked card.
	r := httptest.NewRequest("POST", "/checkout/return/att_2/done", strings.NewReader("status=success&cardnum=4111111111111111"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://secure.payu.in")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != 200 {
		t.Fatalf("posted provider return: %d %s", w.Code, w.Body)
	}
	// Webhooks are bounded per connection, far above provider delivery rates.
	n = 0
	for i := 0; i < 1100; i++ {
		if call("POST", "/hooks/razorpay/conn_1", "198.51.100.10") == 200 {
			n++
		}
	}
	if n < 1000 || n > 1010 {
		t.Fatalf("webhook bucket let %d of 1100 through", n)
	}
	if c := call("POST", "/hooks/razorpay/conn_2", "198.51.100.10"); c != 200 {
		t.Fatalf("other connection: %d", c)
	}
}

// recordingIdem is an IdempotencyStore that records the keys it is asked about.
type recordingIdem struct {
	mu   sync.Mutex
	keys []string
}

func (r *recordingIdem) Begin(_ context.Context, _ db.Scope, key, _, _ string, _ []byte, _ ...string) (idempotency.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
	return idempotency.Result{Outcome: idempotency.Proceed}, nil
}
func (r *recordingIdem) Complete(context.Context, db.Scope, string, int, []byte, string) error {
	return nil
}
func (r *recordingIdem) Release(context.Context, db.Scope, string) error { return nil }
func (r *recordingIdem) Unlock(context.Context, db.Scope, string) error  { return nil }

// TestCheckoutIdempotencyNamespace: a checkout client secret's Idempotency-Keys live in a
// namespace of their own session (B-1), so an anonymous payment-link visitor can neither take
// a key the merchant's server will use nor probe which keys it has used.
func TestCheckoutIdempotencyNamespace(t *testing.T) {
	store := &recordingIdem{}
	s, _ := newTestServer(t, func(c *Config) {
		c.Idempotency = store
		c.AuthenticateClientSecret = func(_ context.Context, sessionID, secret string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.KindCheckout, TenantID: "ten_1", Environment: "test", CheckoutSessionID: sessionID}, nil
		}
		c.Modules = []Module{echoModule("POST /v1/checkout/sessions/{id}/pay")}
	})
	w := send(s.Handler(), "POST", "/v1/checkout/sessions/cs_A/pay", `{}`, "Content-Type", "application/json",
		"PayMesh-Client-Secret", "cs_A_secret_x", "Idempotency-Key", "order-42")
	if w.Code != 200 {
		t.Fatalf("pay: %d %s", w.Code, w.Body)
	}
	if len(store.keys) != 1 || store.keys[0] != "cs:cs_A:order-42" {
		t.Fatalf("keys %q, want the session namespace", store.keys)
	}
}

// TestScrubStoredCheckoutSecret: replays never carry a checkout client secret (the session
// keeps only its hash), neither as a field nor inside the hosted page URL (D-3).
func TestScrubStoredCheckoutSecret(t *testing.T) {
	in := `{"id":"cs_1","object":"checkout_session","client_secret":"cs_1_secret_abc","url":"https://pay.example/checkout/cs_1?client_secret=cs_1_secret_abc","amount":5}`
	out := string(scrubStored([]byte(in)))
	if strings.Contains(out, "secret_abc") {
		t.Fatalf("secret kept: %s", out)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if m["url"] != "https://pay.example/checkout/cs_1" || m["id"] != "cs_1" || m["amount"] != float64(5) {
		t.Fatalf("scrubbed object %v", m)
	}
	// A payment link's public URL is not a secret and stays.
	link := `{"id":"plink_1","url":"https://pay.example/pay/tok"}`
	if got := string(scrubStored([]byte(link))); got != link {
		t.Fatalf("link changed: %s", got)
	}
}

// TestSlowBodyIsCutOff: a client that trickles its request body is disconnected once the body
// read deadline passes instead of holding the connection (C-8). Not parallel: it shortens the
// package-level deadline.
func TestSlowBodyIsCutOff(t *testing.T) {
	old := bodyReadTimeout
	bodyReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { bodyReadTimeout = old })
	s, _ := newTestServer(t, func(c *Config) {
		c.RoutePolicies = map[string]RoutePolicy{"POST /v1/test/echo": {Auth: AuthNone, Idempotency: IdemNone}}
		c.Modules = []Module{echoModule("POST /v1/test/echo")}
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	_, _ = conn.Write([]byte("POST /v1/test/echo HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 64\r\n\r\n{\"a\":"))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 512)
	n, _ := conn.Read(buf) // the server answers (400) or closes once the deadline passes
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("connection held for %s", el)
	}
	if n > 0 && !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 400") {
		t.Fatalf("unexpected answer %q", buf[:n])
	}
}

// A replay of a request with a query (for example ?expand=customer) is bound to whether the
// caller may read personal data, so a caller without customers:read_pii cannot replay a key
// whose stored response shows it. Requests without a query keep the old hash.
func TestHashTargetBindsPIIScope(t *testing.T) {
	withPII := &auth.Principal{Kind: auth.KindAPIKey, Environment: "live", KeyKind: "restricted",
		Scopes: []string{auth.ScopeCustomersPII}}
	without := &auth.Principal{Kind: auth.KindAPIKey, Environment: "live", KeyKind: "restricted"}
	if !withPII.Can(auth.ScopeCustomersPII) || without.Can(auth.ScopeCustomersPII) {
		t.Fatal("test principals do not differ in customers:read_pii")
	}

	plain := httptest.NewRequest(http.MethodPost, "/v1/payments", nil)
	if a, b := hashTarget(plain, withPII), hashTarget(plain, without); a != "/v1/payments" || b != a {
		t.Errorf("no query: got %q and %q, want both %q", a, b, "/v1/payments")
	}

	q := httptest.NewRequest(http.MethodPost, "/v1/payments?expand=customer", nil)
	a, b := hashTarget(q, withPII), hashTarget(q, without)
	if a == b {
		t.Errorf("with a query the PII scope must change the target: both %q", a)
	}
	body := []byte(`{"amount":100}`)
	if bytes.Equal(idempotency.RequestHash(q.Method, a, body), idempotency.RequestHash(q.Method, b, body)) {
		t.Error("request hashes match across PII scopes")
	}
}

// A proxy on a private address that forwards requests without being named in
// PAYMESH_TRUSTED_PROXIES is reported once: all clients then share its rate limits.
func TestUntrustedProxyWarnedOnce(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{log: slog.New(slog.NewTextHandler(&logs, nil))}
	r := httptest.NewRequest("GET", "/page/x", nil)
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	s.warnUntrustedProxy(r, netip.MustParseAddr("10.1.2.3"))
	s.warnUntrustedProxy(r, netip.MustParseAddr("10.1.2.3"))
	if n := strings.Count(logs.String(), "requests come through a proxy"); n != 1 {
		t.Fatalf("%d warnings: %s", n, logs.String())
	}
	quiet := &Server{log: slog.New(slog.NewTextHandler(&logs, nil))}
	quiet.warnUntrustedProxy(r, netip.MustParseAddr("198.51.100.4")) // a public client: no proxy
	quiet.cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	quiet.warnUntrustedProxy(r, netip.MustParseAddr("10.1.2.3"))
	if n := strings.Count(logs.String(), "requests come through a proxy"); n != 1 {
		t.Fatalf("warned without reason: %s", logs.String())
	}
}
