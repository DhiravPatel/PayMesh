package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/tracing"
)

type otlpSpan struct {
	TraceID      string `json:"traceId"`
	SpanID       string `json:"spanId"`
	ParentSpanID string `json:"parentSpanId"`
	Name         string `json:"name"`
	Kind         int    `json:"kind"`
	Attributes   []struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	} `json:"attributes"`
}

func (s otlpSpan) attr(k string) any {
	for _, a := range s.Attributes {
		if a.Key == k {
			for _, v := range a.Value {
				return v
			}
		}
	}
	return nil
}

// TestPaymentCreateTraceTree creates a payment over HTTP with tracing on and checks the span
// tree received by an OTLP/HTTP JSON collector: http.server > payments.create >
// adapter.sandbox.create_payment (15 §15.1.3), and the trace context on the outbox row.
func TestPaymentCreateTraceTree(t *testing.T) {
	var mu sync.Mutex
	var spans []otlpSpan
	var resource []byte
	col := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var req struct {
			ResourceSpans []struct {
				Resource   json.RawMessage `json:"resource"`
				ScopeSpans []struct {
					Spans []otlpSpan `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, rs := range req.ResourceSpans {
			resource = rs.Resource
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}))
	defer col.Close()
	tr, err := tracing.New(tracing.Config{Endpoint: col.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Resource: []tracing.Attr{tracing.String("service.name", "paymesh")}})
	if err != nil {
		t.Fatal(err)
	}
	prev := tracing.Global()
	tracing.SetGlobal(tr)
	defer func() {
		tracing.SetGlobal(prev)
		_ = tr.Shutdown(context.Background())
	}()

	it := newITest(t)
	it.addConn()
	sk := it.key(it.s.TenantID, "test", "secret")
	body := `{"amount":50000,"currency":"INR","order_id":"ord_trace_1","payment_method":{"type":"upi","upi":{"flow":"collect","vpa":"alice@okbank"}},
		"customer":{"email":"alice@example.com"},"return_url":"https://merchant.example/return","confirm":true}`
	const incoming = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	r := it.call("POST", "/v1/payments", body, with(bearerH(sk), HeaderIdempotencyKey, "idem-trace-1", "traceparent", incoming)...)
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.body)
	}
	payID, _ := r.json(t)["id"].(string)
	requestID := r.hdr.Get(HeaderRequestID)
	if h := it.call("GET", "/health/live", ""); h.code != 200 {
		t.Fatalf("health: %d", h.code)
	}
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	byName := map[string]otlpSpan{}
	for _, s := range spans {
		if s.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
			t.Errorf("span %s in trace %s: the incoming traceparent was not continued", s.Name, s.TraceID)
		}
		if _, dup := byName[s.Name]; dup {
			t.Errorf("duplicate span %s", s.Name)
		}
		byName[s.Name] = s
	}
	server, ok := byName["http.server"]
	if !ok {
		t.Fatalf("no http.server span: %+v", spans)
	}
	if server.ParentSpanID != "00f067aa0ba902b7" || server.Kind != 2 {
		t.Fatalf("http.server parent %q kind %d", server.ParentSpanID, server.Kind)
	}
	if server.attr(tracing.AttrHTTPRoute) != "/v1/payments" || server.attr(tracing.AttrHTTPStatusCode) != "201" ||
		server.attr(tracing.AttrHTTPMethod) != "POST" || server.attr(tracing.AttrRequestID) != requestID ||
		server.attr(tracing.AttrTenantID) != it.s.TenantID {
		t.Fatalf("http.server attributes %+v", server.Attributes)
	}
	create := byName["payments.create"]
	if create.ParentSpanID != server.SpanID || create.attr(tracing.AttrPaymentID) != payID {
		t.Fatalf("payments.create %+v (server %s)", create, server.SpanID)
	}
	routing := byName["routing.evaluate"]
	if routing.ParentSpanID != create.SpanID || routing.attr(tracing.AttrRoutingSelected) == nil {
		t.Fatalf("routing.evaluate %+v", routing)
	}
	adapter := byName["adapter.sandbox.create_payment"]
	if adapter.ParentSpanID != create.SpanID || adapter.attr(tracing.AttrProvider) != "sandbox" ||
		adapter.attr(tracing.AttrReach) != "yes" || adapter.attr(tracing.AttrAttemptID) == nil {
		t.Fatalf("adapter span %+v", adapter)
	}
	for name := range byName {
		if strings.HasPrefix(name, "health") || strings.Contains(name, "/health") {
			t.Fatalf("health check traced: %s", name)
		}
	}
	if !strings.Contains(string(resource), `"service.name"`) {
		t.Fatalf("resource %s", resource)
	}

	// Nothing personal is exported.
	raw, _ := json.Marshal(spans)
	for _, leak := range []string{"alice", "okbank", "example.com", sk} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("%q exported: %s", leak, raw)
		}
	}

	// The outbox rows carry the trace context for webhook delivery spans.
	var tc string
	if err := it.d.Tenant(it.ctx, it.s, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT coalesce(trace_context, '') FROM outbox_events WHERE object_id = $1 AND tenant_id = $2
			AND type = 'payment.created'`, payID, it.s.TenantID).Scan(&tc)
	}); err != nil {
		t.Fatal(err)
	}
	if sc := tracing.Extract(tc); sc.TraceID.String() != server.TraceID || sc.SpanID.String() != create.SpanID || !sc.Sampled {
		t.Fatalf("outbox trace_context %q", tc)
	}
}
