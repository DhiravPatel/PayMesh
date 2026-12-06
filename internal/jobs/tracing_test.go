package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/tracing"
)

func TestJobSpans(t *testing.T) {
	var mu sync.Mutex
	got := map[string]map[string]any{} // span name -> attributes
	col := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var req struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						Name       string `json:"name"`
						Attributes []struct {
							Key   string         `json:"key"`
							Value map[string]any `json:"value"`
						} `json:"attributes"`
						Status *struct {
							Code int `json:"code"`
						} `json:"status"`
					} `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		for _, rs := range req.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					m := map[string]any{}
					for _, a := range s.Attributes {
						for _, v := range a.Value {
							m[a.Key] = v
						}
					}
					if s.Status != nil {
						m["status"] = s.Status.Code
					}
					got[s.Name] = m
				}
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

	d := testdb.New(t)
	r := NewRunner(d, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var inner tracing.SpanContext
	r.Handle("demo.ok", time.Second, func(ctx context.Context, _ *Job) error {
		inner = tracing.FromContext(ctx)
		return nil
	})
	r.Handle("demo.fail", time.Second, func(context.Context, *Job) error { return errors.New("secret detail") })
	r.execute(context.Background(), &Job{ID: 1, Kind: "demo.ok", Attempts: 1, MaxAttempts: 3})
	r.execute(context.Background(), &Job{ID: 2, Kind: "demo.fail", Attempts: 1, MaxAttempts: 3})
	if err := tr.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	ok, fail := got["job.demo.ok"], got["job.demo.fail"]
	if ok == nil || ok[tracing.AttrJobKind] != "demo.ok" || ok[tracing.AttrJobOutcome] != "succeeded" || ok["status"] != nil {
		t.Fatalf("ok span %v (all %v)", ok, got)
	}
	if !inner.IsValid() {
		t.Fatal("handler context carries no span")
	}
	if fail == nil || fail[tracing.AttrJobOutcome] != "failed" || fail["status"] != 2 || fail[tracing.AttrErrorType] == nil {
		t.Fatalf("fail span %v", fail)
	}
	for _, v := range fail {
		if v == "secret detail" {
			t.Fatal("error message exported")
		}
	}
}
