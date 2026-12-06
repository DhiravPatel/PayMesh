package webhooks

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
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/tracing"
)

// TestDeliverySpanContinuesEventTrace: the outbox row records the trace context of the
// request that emitted the event, and the webhooks.deliver span uses it as parent.
func TestDeliverySpanContinuesEventTrace(t *testing.T) {
	type span struct {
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
	var mu sync.Mutex
	var spans []span
	col := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var req struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []span `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				spans = append(spans, ss.Spans...)
			}
		}
	}))
	defer col.Close()
	tr, err := tracing.New(tracing.Config{Endpoint: col.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	prev := tracing.Global()
	tracing.SetGlobal(tr)
	defer func() {
		tracing.SetGlobal(prev)
		_ = tr.Shutdown(context.Background())
	}()

	h := newHarness(t)
	rc := &receiver{}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	epID, _ := h.createEndpoint(srv.URL+"/hooks?token=secret", "payment.*")

	// The "request" that emits the event.
	ctx, origin := tracing.Start(h.ctx, "payments.create")
	var evID string
	err = h.d.Tenant(ctx, h.sc, func(tx db.Tx) error {
		out, err := outbox.Emit(ctx, tx, h.sc, outbox.Event{Type: "payment.succeeded", ObjectType: "payment", ObjectID: "pay_T",
			Sequence: 1, Object: map[string]any{"id": "pay_T", "object": "payment"}})
		if len(out) == 1 {
			evID = out[0]
		}
		return err
	})
	if err != nil || evID == "" {
		t.Fatalf("emit: %v", err)
	}
	origin.End()
	var tc string
	h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT coalesce(trace_context,'') FROM outbox_events WHERE id = $1`, evID).Scan(&tc)
	})
	if tc != tracing.Format(origin.Context()) {
		t.Fatalf("trace_context %q, want %q", tc, tracing.Format(origin.Context()))
	}

	if n := h.dispatchAndDeliver(); n != 1 || rc.n() != 1 {
		t.Fatalf("delivered %d / received %d", n, rc.n())
	}
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var d *span
	for i := range spans {
		if spans[i].Name == "webhooks.deliver" {
			d = &spans[i]
		}
	}
	if d == nil {
		t.Fatalf("no webhooks.deliver span: %+v", spans)
	}
	if d.TraceID != origin.Context().TraceID.String() || d.ParentSpanID != origin.Context().SpanID.String() || d.Kind != 3 {
		t.Fatalf("deliver span %+v, origin %v", d, origin.Context())
	}
	attrs := map[string]any{}
	for _, a := range d.Attributes {
		for _, v := range a.Value {
			attrs[a.Key] = v
		}
	}
	if attrs[tracing.AttrWebhookEndpointID] != epID || attrs[tracing.AttrHTTPStatusCode] != "200" || attrs[tracing.AttrEventID] != evID {
		t.Fatalf("attributes %v", attrs)
	}
	raw, _ := json.Marshal(spans)
	if strings.Contains(string(raw), "token=secret") || strings.Contains(string(raw), "/hooks") {
		t.Fatalf("endpoint URL exported: %s", raw)
	}
}
