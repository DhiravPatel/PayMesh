package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// collector is an httptest OTLP/HTTP JSON receiver.
type collector struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests []map[string]any
	ctypes   []string
	paths    []string
}

func newCollector(t *testing.T) *collector {
	t.Helper()
	c := &collector{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		c.mu.Lock()
		c.requests = append(c.requests, m)
		c.ctypes = append(c.ctypes, r.Header.Get("Content-Type"))
		c.paths = append(c.paths, r.Method+" "+r.URL.Path)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(c.srv.Close)
	return c
}

// spans returns every exported span, flattened.
func (c *collector) spans() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []map[string]any
	for _, r := range c.requests {
		for _, rs := range r["resourceSpans"].([]any) {
			for _, ss := range rs.(map[string]any)["scopeSpans"].([]any) {
				for _, s := range ss.(map[string]any)["spans"].([]any) {
					out = append(out, s.(map[string]any))
				}
			}
		}
	}
	return out
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newTestTracer(t *testing.T, c *collector, cfg Config) *Tracer {
	t.Helper()
	cfg.Endpoint = c.srv.URL
	cfg.Logger = quietLog()
	tr, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Shutdown(context.Background()) })
	return tr
}

func attrsOf(s map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	as, _ := s["attributes"].([]any)
	for _, a := range as {
		m := a.(map[string]any)
		out[m["key"].(string)] = m["value"].(map[string]any)
	}
	return out
}

func TestExportJSONShape(t *testing.T) {
	c := newCollector(t)
	tr := newTestTracer(t, c, Config{Resource: []Attr{String("service.name", "paymesh"), String("service.version", "1.2.3")}})
	ctx, root := tr.StartWith(context.Background(), "http.server", Options{Kind: KindServer},
		String(AttrHTTPMethod, "POST"), String(AttrHTTPRoute, "/v1/payments"))
	_, child := tr.Start(ctx, "payments.create", String(AttrPaymentID, "pay_1"), Int(AttrHTTPStatusCode, 201),
		Bool(AttrIdempotentReplayed, false), Float64(AttrRiskRules, 1.5))
	child.Fail("card_declined")
	child.End()
	root.End()
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(c.requests) != 1 || c.ctypes[0] != "application/json" || c.paths[0] != "POST /v1/traces" {
		t.Fatalf("requests %d %v %v", len(c.requests), c.ctypes, c.paths)
	}
	req := c.requests[0]
	rs := req["resourceSpans"].([]any)[0].(map[string]any)
	res := rs["resource"].(map[string]any)["attributes"].([]any)
	if kv := res[0].(map[string]any); kv["key"] != "service.name" || kv["value"].(map[string]any)["stringValue"] != "paymesh" {
		t.Fatalf("resource %v", res)
	}
	ss := rs["scopeSpans"].([]any)[0].(map[string]any)
	if ss["scope"].(map[string]any)["name"] != scopeName {
		t.Fatalf("scope %v", ss["scope"])
	}
	spans := c.spans()
	if len(spans) != 2 {
		t.Fatalf("spans %v", spans)
	}
	ch, rt := spans[0], spans[1]
	if ch["name"] != "payments.create" || rt["name"] != "http.server" {
		t.Fatalf("names %v %v", ch["name"], rt["name"])
	}
	for _, s := range spans {
		if tid, _ := s["traceId"].(string); len(tid) != 32 || strings.ToLower(tid) != tid {
			t.Fatalf("traceId %q", tid)
		}
		if sid, _ := s["spanId"].(string); len(sid) != 16 {
			t.Fatalf("spanId %q", sid)
		}
		for _, k := range []string{"startTimeUnixNano", "endTimeUnixNano"} {
			if _, ok := s[k].(string); !ok {
				t.Fatalf("%s must be a string: %T", k, s[k])
			}
		}
	}
	if ch["traceId"] != rt["traceId"] || ch["parentSpanId"] != rt["spanId"] {
		t.Fatalf("parent link: %v / %v", ch, rt)
	}
	if _, ok := rt["parentSpanId"]; ok {
		t.Fatal("root has a parentSpanId")
	}
	if rt["kind"] != float64(2) || ch["kind"] != float64(1) {
		t.Fatalf("kinds %v %v", rt["kind"], ch["kind"])
	}
	if st := ch["status"].(map[string]any); st["code"] != float64(2) {
		t.Fatalf("status %v", st)
	}
	if _, ok := rt["status"]; ok {
		t.Fatalf("unset status exported: %v", rt["status"])
	}
	a := attrsOf(ch)
	if a[AttrPaymentID]["stringValue"] != "pay_1" || a[AttrHTTPStatusCode]["intValue"] != "201" ||
		a[AttrIdempotentReplayed]["boolValue"] != false || a[AttrRiskRules]["doubleValue"] != 1.5 ||
		a[AttrErrorType]["stringValue"] != "card_declined" {
		t.Fatalf("attributes %v", a)
	}
}

func TestRedactionDropsDisallowedKeys(t *testing.T) {
	c := newCollector(t)
	tr := newTestTracer(t, c, Config{})
	_, s := tr.Start(context.Background(), "payments.create",
		String(AttrPaymentID, "pay_1"),
		String("upi.vpa", "alice@okbank"),
		String("http.request.body", `{"card":"4111111111111111"}`),
		String("url.query", "client_secret=cs_secret"))
	s.SetAttr(String("customer.email", "a@example.com"), String(AttrProvider, "sandbox"))
	s.End()
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	spans := c.spans()
	if len(spans) != 1 {
		t.Fatalf("spans %v", spans)
	}
	a := attrsOf(spans[0])
	if len(a) != 2 || a[AttrPaymentID] == nil || a[AttrProvider] == nil {
		t.Fatalf("attributes %v", a)
	}
	if spans[0]["droppedAttributesCount"] != float64(4) {
		t.Fatalf("dropped %v", spans[0]["droppedAttributesCount"])
	}
	raw, _ := json.Marshal(c.requests)
	for _, leak := range []string{"alice@okbank", "4111", "cs_secret", "a@example.com"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("%q exported: %s", leak, raw)
		}
	}
	if Allowed("upi.vpa") || !Allowed(AttrRequestID) {
		t.Fatal("allow-list")
	}
}

func TestTraceparentRoundTrip(t *testing.T) {
	sc := SpanContext{TraceID: newTraceID(), SpanID: newSpanID(), Sampled: true}
	h := Format(sc)
	if len(h) != 55 || !strings.HasPrefix(h, "00-") || !strings.HasSuffix(h, "-01") {
		t.Fatalf("format %q", h)
	}
	if got := Extract(h); got != sc {
		t.Fatalf("round trip %v != %v", got, sc)
	}
	sc.Sampled = false
	if got := Extract(Format(sc)); got != sc {
		t.Fatalf("unsampled round trip %v", got)
	}
	const valid = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	if got := Extract(valid); !got.Sampled || got.TraceID.String() != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		got.SpanID.String() != "00f067aa0ba902b7" {
		t.Fatalf("extract %v", got)
	}
	for _, bad := range []string{
		"",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7",       // no flags
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",    // uppercase
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",    // zero trace id
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",    // zero span id
		"ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",    // forbidden version
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-xx", // version 00 has no suffix
		"00_4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	} {
		if Extract(bad).IsValid() {
			t.Errorf("accepted %q", bad)
		}
	}
	// Future versions may append fields.
	if !Extract("01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-abc").IsValid() {
		t.Error("future version rejected")
	}

	c := newCollector(t)
	tr := newTestTracer(t, c, Config{})
	ctx, s := tr.StartWith(context.Background(), "http.server", Options{Kind: KindServer, Parent: Extract(valid)})
	if s.Context().TraceID.String() != "4bf92f3577b34da6a3ce929d0e0e4736" || s.parent.String() != "00f067aa0ba902b7" {
		t.Fatalf("continued %v parent %v", s.Context(), s.parent)
	}
	if got := Extract(Inject(ctx)); got != s.Context() {
		t.Fatalf("inject %q", Inject(ctx))
	}
	if Inject(context.Background()) != "" {
		t.Fatal("inject without span")
	}
}

func TestSampling(t *testing.T) {
	never, always, half := ParentBasedRatio(0), ParentBasedRatio(1), ParentBasedRatio(0.5)
	n := 0
	for range 4000 {
		id := newTraceID()
		if never.ShouldSample(SpanContext{}, id) {
			t.Fatal("ratio 0 sampled a root")
		}
		if !always.ShouldSample(SpanContext{}, id) {
			t.Fatal("ratio 1 dropped a root")
		}
		first := half.ShouldSample(SpanContext{}, id)
		if first {
			n++
		}
		if again := half.ShouldSample(SpanContext{}, id); again != first {
			t.Fatal("not deterministic")
		}
	}
	if n < 1600 || n > 2400 {
		t.Fatalf("ratio 0.5 sampled %d of 4000", n)
	}
	parent := SpanContext{TraceID: newTraceID(), SpanID: newSpanID(), Sampled: true}
	if !never.ShouldSample(parent, parent.TraceID) {
		t.Fatal("sampled parent not followed")
	}
	parent.Sampled = false
	if always.ShouldSample(parent, parent.TraceID) {
		t.Fatal("unsampled parent not followed")
	}

	// An unsampled root records nothing but still propagates its (unsampled) context.
	c := newCollector(t)
	tr := newTestTracer(t, c, Config{Sampler: ParentBasedRatio(0)})
	ctx, root := tr.Start(context.Background(), "root")
	_, child := tr.Start(ctx, "child", String(AttrPaymentID, "pay_1"))
	if root.IsRecording() || child.IsRecording() || child.Context().TraceID != root.Context().TraceID {
		t.Fatal("unsampled trace")
	}
	if h := Inject(ctx); !strings.HasSuffix(h, "-00") {
		t.Fatalf("traceparent %q", h)
	}
	child.End()
	root.End()
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(c.spans()) != 0 {
		t.Fatal("unsampled spans exported")
	}
}

func TestQueueOverflowDropsAndCounts(t *testing.T) {
	block := make(chan struct{})
	var mu sync.Mutex
	got := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
		var m exportRequest
		_ = json.NewDecoder(r.Body).Decode(&m)
		mu.Lock()
		got += len(m.ResourceSpans[0].ScopeSpans[0].Spans)
		mu.Unlock()
	}))
	defer srv.Close()
	tr, err := New(Config{Endpoint: srv.URL + "/", QueueSize: 4, BatchSize: 2, FlushInterval: time.Hour, Logger: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	// The first two spans form a batch whose export blocks; four more fill the queue; the
	// rest are dropped.
	for range 2 {
		_, s := tr.Start(context.Background(), "s")
		s.End()
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(tr.queue) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the loop is now inside the blocked export
	for range 10 {
		_, s := tr.Start(context.Background(), "s")
		s.End()
	}
	if d := tr.Stats().Dropped; d != 6 {
		t.Fatalf("dropped %d, want 6", d)
	}
	close(block)
	if err := tr.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := tr.Stats()
	if st.Exported != 6 || st.Failed != 0 || got != 6 {
		t.Fatalf("stats %+v, collector got %d", st, got)
	}
	// After shutdown nothing is started or queued.
	if _, s := tr.Start(context.Background(), "late"); s != nil {
		t.Fatal("span after shutdown")
	}
}

func TestExportFailureIsCounted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	tr, err := New(Config{Endpoint: srv.URL + "/v1/traces", Logger: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	_, s := tr.Start(context.Background(), "s")
	s.End()
	if err := tr.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := tr.Stats(); st.Failed != 1 || st.Exported != 0 {
		t.Fatalf("stats %+v", st)
	}
	if _, err := New(Config{Endpoint: "jaeger:4318"}); err == nil {
		t.Fatal("endpoint without scheme accepted")
	}
}

func TestBatchSizeTriggersExport(t *testing.T) {
	c := newCollector(t)
	tr := newTestTracer(t, c, Config{BatchSize: 3, FlushInterval: time.Hour})
	for range 3 {
		_, s := tr.Start(context.Background(), "s")
		s.End()
	}
	deadline := time.Now().Add(5 * time.Second)
	for tr.Stats().Exported < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if tr.Stats().Exported != 3 {
		t.Fatalf("stats %+v", tr.Stats())
	}
}

func TestDisabledIsNoop(t *testing.T) {
	prev := Global()
	SetGlobal(nil)
	defer SetGlobal(prev)
	ctx := context.Background()
	allocs := testing.AllocsPerRun(100, func() {
		c2, s := Start(ctx, "payments.create", String(AttrPaymentID, "pay_1"), Int(AttrHTTPStatusCode, 200))
		s.SetAttr(String(AttrProvider, "sandbox"))
		s.RecordError(errors.New("x"))
		s.Fail("x")
		s.End()
		if c2 != ctx || Inject(c2) != "" {
			t.Fatal("context changed")
		}
	})
	if allocs > 1 { // the errors.New above
		t.Fatalf("%v allocations per disabled span", allocs)
	}
	if Enabled() {
		t.Fatal("enabled")
	}
}

func TestTransportSpans(t *testing.T) {
	c := newCollector(t)
	tr := newTestTracer(t, c, Config{})
	prev := Global()
	SetGlobal(tr)
	defer SetGlobal(prev)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("traceparent") != "" {
			t.Error("trace context sent to the provider")
		}
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	defer provider.Close()
	cl := &http.Client{Transport: WrapTransport(nil)}

	// Outside a trace: no span.
	resp, err := cl.Get(provider.URL + "/x?secret=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	ctx, parent := Start(context.Background(), "adapter.sandbox.create_payment")
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, provider.URL+"/payments?key=secret", nil)
	resp, err = cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	parent.End()
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	spans := c.spans()
	if len(spans) != 2 || spans[0]["name"] != "http.client" || spans[0]["kind"] != float64(3) ||
		spans[0]["parentSpanId"] != parent.Context().SpanID.String() {
		t.Fatalf("spans %v", spans)
	}
	a := attrsOf(spans[0])
	if a[AttrHTTPMethod]["stringValue"] != "POST" || a[AttrHTTPStatusCode]["intValue"] != "402" ||
		a[AttrServerAddress]["stringValue"] != "127.0.0.1" || a[AttrErrorType]["stringValue"] != "402" {
		t.Fatalf("attributes %v", a)
	}
	raw, _ := json.Marshal(c.requests)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("query string exported: %s", raw)
	}
}
