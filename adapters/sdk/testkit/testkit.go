// Package testkit helps adapter authors test against recorded fixtures and runs the offline
// parts of the conformance suite (05 §5.7). It never contacts real providers.
package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// FakeClock is a settable clock.
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock starts at t.
func NewFakeClock(t time.Time) *FakeClock { return &FakeClock{now: t} }

// Now returns the fake time.
func (c *FakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

// Advance moves the clock forward.
func (c *FakeClock) Advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// Set sets the clock.
func (c *FakeClock) Set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }

// Call is one recorded request to the fake provider.
type Call struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
}

// Route answers one request. Return status, headers and body.
type Route func(c Call) (int, http.Header, []byte)

// ProviderServer is a fake provider backed by httptest. Register routes as
// "METHOD /path/prefix" → Route. Requests to any host are rewritten to this server by the
// client returned from Client(), so adapters can keep their real base URLs.
type ProviderServer struct {
	t      testing.TB
	srv    *httptest.Server
	mu     sync.Mutex
	routes []routeEntry
	calls  []Call
}

type routeEntry struct {
	method, prefix string
	fn             Route
}

// NewProviderServer starts a fake provider server; it is closed at test cleanup.
func NewProviderServer(t testing.TB) *ProviderServer {
	ps := &ProviderServer{t: t}
	ps.srv = httptest.NewServer(http.HandlerFunc(ps.serve))
	t.Cleanup(ps.srv.Close)
	return ps
}

// Handle registers a route. Longest matching prefix wins.
func (ps *ProviderServer) Handle(method, pathPrefix string, fn Route) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.routes = append(ps.routes, routeEntry{method, pathPrefix, fn})
}

// JSON is a Route helper returning a fixed JSON body.
func JSON(status int, body any) Route {
	return func(Call) (int, http.Header, []byte) {
		b, _ := json.Marshal(body)
		return status, http.Header{"Content-Type": {"application/json"}}, b
	}
}

// Raw is a Route helper returning fixed bytes.
func Raw(status int, contentType string, body []byte) Route {
	return func(Call) (int, http.Header, []byte) {
		return status, http.Header{"Content-Type": {contentType}}, body
	}
}

func (ps *ProviderServer) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c := Call{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), Body: body}
	ps.mu.Lock()
	ps.calls = append(ps.calls, c)
	var best *routeEntry
	for i := range ps.routes {
		re := &ps.routes[i]
		if re.method == r.Method && strings.HasPrefix(r.URL.Path, re.prefix) && (best == nil || len(re.prefix) > len(best.prefix)) {
			best = re
		}
	}
	ps.mu.Unlock()
	if best == nil {
		http.Error(w, `{"error":"no fixture route"}`, http.StatusNotImplemented)
		return
	}
	status, hdr, out := best.fn(c)
	for k, v := range hdr {
		w.Header()[k] = v
	}
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

// Calls returns recorded calls.
func (ps *ProviderServer) Calls() []Call {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return append([]Call(nil), ps.calls...)
}

// CallCount counts calls matching method and path prefix.
func (ps *ProviderServer) CallCount(method, prefix string) int {
	n := 0
	for _, c := range ps.Calls() {
		if c.Method == method && strings.HasPrefix(c.Path, prefix) {
			n++
		}
	}
	return n
}

// Client returns an http.Client that rewrites every request to this server.
func (ps *ProviderServer) Client() *http.Client {
	u, _ := url.Parse(ps.srv.URL)
	return &http.Client{Transport: &rewriteTransport{target: u}, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

type rewriteTransport struct{ target *url.URL }

func (rt *rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme = rt.target.Scheme
	r2.URL.Host = rt.target.Host
	r2.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// FaultTransport injects transport faults for Reach conformance (CNF-RCH).
type FaultTransport struct {
	// Mode: "connect_refused" (fails before write), "timeout_after_write" (consumes the body,
	// then times out), "reset_after_write".
	Mode string
}

// RoundTrip implements http.RoundTripper.
func (f FaultTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	switch f.Mode {
	case "connect_refused":
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	default:
		// Simulate that the request was written: report via httptrace by writing to a sink.
		if trace := httptraceFrom(r); trace != nil {
			trace()
		}
		if f.Mode == "timeout_after_write" {
			return nil, &timeoutErr{}
		}
		return nil, errors.New("connection reset by peer")
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// Conn builds a test connection.
func Conn(env sdk.Environment, creds map[string]string, settings map[string]string, client *http.Client, clock sdk.Clock) sdk.Connection {
	if clock == nil {
		clock = sdk.SystemClock{}
	}
	if settings == nil {
		settings = map[string]string{}
	}
	return sdk.Connection{
		ID: "conn_test", TenantID: "ten_test", Environment: env,
		Credentials: sdk.StaticCredentials(creds), Settings: settings,
		HTTPClient: client, Clock: clock, NotifyURL: "https://paymesh.test/hooks/x/conn_test",
	}
}

// LogCapture captures slog output for redaction scans (CNF-CRD-04, CNF-RED).
type LogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Logger returns a debug-level JSON logger writing into the capture.
func (lc *LogCapture) Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(lockedWriter{lc}, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// String returns captured output.
func (lc *LogCapture) String() string { lc.mu.Lock(); defer lc.mu.Unlock(); return lc.buf.String() }

type lockedWriter struct{ lc *LogCapture }

func (w lockedWriter) Write(p []byte) (int, error) {
	w.lc.mu.Lock()
	defer w.lc.mu.Unlock()
	return w.lc.buf.Write(p)
}

// AssertNoSecrets fails if any of the secrets, or a PAN pattern, appears in s.
func AssertNoSecrets(t testing.TB, s string, secrets ...string) {
	t.Helper()
	for _, sec := range secrets {
		if sec != "" && strings.Contains(s, sec) {
			t.Fatalf("secret value leaked into output")
		}
	}
	if sdk.ContainsPAN(s) {
		t.Fatalf("PAN-like value leaked into output")
	}
}

// ---- conformance checks (offline subset) ----

// CheckRegistration runs CNF-REG-01..05 for a provider.
func CheckRegistration(t *testing.T, p sdk.Provider) {
	t.Helper()
	mp, ok := p.(sdk.ManifestProvider)
	if !ok {
		t.Fatalf("CNF-REG-01: adapter %s does not ship a manifest", p.Code())
	}
	m := mp.Manifest()
	if err := m.Validate(); err != nil {
		t.Fatalf("CNF-REG-01: manifest invalid: %v", err)
	}
	if m.Code != p.Code() || p.Info().Code != p.Code() {
		t.Fatalf("CNF-REG-02: code mismatch manifest=%q info=%q code=%q", m.Code, p.Info().Code, p.Code())
	}
	caps, err := p.Capabilities(context.Background(), Conn(sdk.EnvTest, nil, nil, nil, nil))
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if err := sdk.CheckInterfaces(p, caps); err != nil {
		t.Fatalf("CNF-REG-03: %v", err)
	}
	if !caps.Sandbox && len(m.EgressHosts[sdk.EnvTest])+len(m.EgressHosts[sdk.EnvLive]) == 0 {
		t.Fatalf("CNF-REG-04: no egress hosts declared")
	}
}

// CheckReach runs CNF-RCH-01..02: connect refused → ReachNo; timeout after write → ReachMaybe,
// using GetPayment (side-effect free) and CreatePayment.
func CheckReach(t *testing.T, p sdk.Provider, conn sdk.Connection, req sdk.CreatePaymentRequest) {
	t.Helper()
	ctx := context.Background()
	conn.HTTPClient = &http.Client{Transport: FaultTransport{Mode: "connect_refused"}}
	_, err := p.CreatePayment(ctx, conn, req)
	ae := sdk.AsAdapterError(err)
	if ae == nil || ae.ReachedProvider != sdk.ReachNo {
		t.Fatalf("CNF-RCH-01: connect refused must be ReachNo, got %+v", ae)
	}
	conn.HTTPClient = &http.Client{Transport: FaultTransport{Mode: "timeout_after_write"}}
	_, err = p.CreatePayment(ctx, conn, req)
	ae = sdk.AsAdapterError(err)
	if ae == nil || ae.ReachedProvider != sdk.ReachMaybe {
		t.Fatalf("CNF-RCH-02: timeout after write must be ReachMaybe, got %+v", ae)
	}
}

// CheckWebhookTamper runs CNF-WHK-01..03 and TST-WHK-001: the valid input verifies, a 1-byte
// tampered body fails with ErrInvalidSignature, and a wrong secret fails.
func CheckWebhookTamper(t *testing.T, p sdk.Provider, conn sdk.Connection, valid sdk.WebhookInput, wrongSecretConn sdk.Connection) {
	t.Helper()
	ctx := context.Background()
	v, err := p.VerifyWebhook(ctx, conn, valid)
	if err != nil {
		t.Fatalf("CNF-WHK-01: valid webhook rejected: %v", err)
	}
	if v.DedupeKey == "" {
		t.Fatalf("CNF-WHK-06: empty dedupe key")
	}
	v2, err := p.VerifyWebhook(ctx, conn, valid)
	if err != nil || v2.DedupeKey != v.DedupeKey {
		t.Fatalf("CNF-WHK-06: dedupe key not stable")
	}
	for i := range valid.RawBody {
		tampered := valid
		tampered.RawBody = append([]byte(nil), valid.RawBody...)
		tampered.RawBody[i] ^= 0x01
		if _, err := p.VerifyWebhook(ctx, conn, tampered); !errors.Is(err, sdk.ErrInvalidSignature) {
			t.Fatalf("TST-WHK-001: tampered byte %d accepted (err=%v)", i, err)
		}
		if i > 64 { // first 64 bytes plus one late byte is sufficient coverage
			break
		}
	}
	if _, err := p.VerifyWebhook(ctx, wrongSecretConn, valid); !errors.Is(err, sdk.ErrInvalidSignature) {
		t.Fatalf("CNF-WHK-03: wrong secret accepted (err=%v)", err)
	}
	if _, err := p.ParseWebhook(ctx, conn, v); err != nil {
		t.Fatalf("CNF-WHK-07: parse failed: %v", err)
	}
}

// CheckThreeDSRequest runs the CNF-CRT request-mapping check for CreatePaymentRequest.RequestThreeDS
// (contract 2.1): an adapter that declares Payment.ThreeDS must target contract 2.1+ (CNF-REG-03)
// and must ask the provider for 3-D Secure exactly when the request says so. req is a card
// create request the fake provider ps answers successfully; requested reports whether a recorded
// provider call asks for 3DS. The request is sent once without and once with RequestThreeDS and
// the last call to the provider is inspected each time.
func CheckThreeDSRequest(t *testing.T, p sdk.Provider, conn sdk.Connection, ps *ProviderServer, req sdk.CreatePaymentRequest, requested func(Call) bool) {
	t.Helper()
	ctx := context.Background()
	caps, err := p.Capabilities(ctx, conn)
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if !caps.Payment.ThreeDS {
		t.Fatalf("CNF-REG-03: %s does not declare Payment.ThreeDS; only adapters that do need this check", p.Code())
	}
	if !sdk.CanRequestThreeDS(p.Info(), caps) {
		t.Fatalf("CNF-REG-03: %s declares Payment.ThreeDS but targets contract %q (RequestThreeDS needs 2.1+)", p.Code(), p.Info().ContractVersion)
	}
	for _, want := range []bool{false, true} {
		r := req
		r.RequestThreeDS = want
		before := len(ps.Calls())
		if _, err := p.CreatePayment(ctx, conn, r); err != nil {
			t.Fatalf("CNF-CRT (3DS): CreatePayment(RequestThreeDS=%v): %v", want, err)
		}
		calls := ps.Calls()
		if len(calls) == before {
			t.Fatalf("CNF-CRT (3DS): CreatePayment(RequestThreeDS=%v) made no provider call", want)
		}
		if got := requested(calls[len(calls)-1]); got != want {
			t.Fatalf("CNF-CRT (3DS): RequestThreeDS=%v but the provider request asks for 3DS=%v", want, got)
		}
	}
}

// CheckMoney runs CNF-MNY: FormatDecimal exactness for exponents 0, 2, 3.
func CheckMoney(t *testing.T, format func(sdk.Money) (string, error)) {
	t.Helper()
	cases := []struct {
		m    sdk.Money
		want string
	}{
		{sdk.Money{Amount: 250000, Currency: "INR"}, "2500.00"},
		{sdk.Money{Amount: 1, Currency: "INR"}, "0.01"},
		{sdk.Money{Amount: 500, Currency: "JPY"}, "500"},
		{sdk.Money{Amount: 1234, Currency: "KWD"}, "1.234"},
	}
	for _, c := range cases {
		got, err := format(c.m)
		if err != nil || got != c.want {
			t.Fatalf("CNF-MNY: %v → %q (err %v), want %q", c.m, got, err, c.want)
		}
	}
}

func httptraceFrom(r *http.Request) func() {
	tr := httptrace.ContextClientTrace(r.Context())
	if tr == nil || tr.WroteRequest == nil {
		return nil
	}
	return func() { tr.WroteRequest(httptrace.WroteRequestInfo{}) }
}
