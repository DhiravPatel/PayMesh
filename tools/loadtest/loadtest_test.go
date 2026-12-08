package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPercentile(t *testing.T) {
	v := make([]float64, 200)
	for i := range v {
		v[i] = float64(i + 1)
	}
	for p, want := range map[float64]float64{50: 100, 95: 190, 99: 198, 100: 200} {
		if got := percentile(v, p); got != want {
			t.Errorf("p%g = %g, want %g", p, got, want)
		}
	}
	if percentile(nil, 99) != 0 || percentile([]float64{7}, 99) != 7 {
		t.Error("empty or single value")
	}
}

func TestParseMetrics(t *testing.T) {
	m, err := parseMetrics(strings.NewReader("# HELP x y\nx{a=\"1\"} 2\nx{a=\"2\"} 3\ngo_goroutines 12\n"))
	if err != nil || m["x"] != 5 || m[`x{a="2"}`] != 3 || m["go_goroutines"] != 12 {
		t.Fatalf("%v %v", m, err)
	}
}

// A server that answers but captures a payment twice, and fails one create in ten, must fail the run.
func TestRunFindsDoubleCapturesAndErrors(t *testing.T) {
	var creates atomic.Int64
	answer := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/metrics":
			_, _ = w.Write([]byte("go_goroutines 10\npaymesh_jobs_pending 0\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/payments":
			if creates.Add(1)%10 == 0 {
				answer(w, http.StatusInternalServerError, map[string]any{})
				return
			}
			answer(w, http.StatusCreated, map[string]any{"id": "pay_1", "status": "processing"})
		case r.Method == http.MethodGet:
			answer(w, http.StatusOK, map[string]any{"id": "pay_1", "attempts": []map[string]any{{"status": "succeeded"}, {"status": "succeeded"}}})
		default:
			answer(w, http.StatusOK, map[string]any{"id": "obj_1"})
		}
	}))
	defer srv.Close()
	o := options{base: srv.URL, metrics: srv.URL + "/metrics", profile: "steady", rate: 200, duration: 500 * time.Millisecond, inflight: 100,
		tenants: []string{"sk_test_x"}}
	l, err := newLoad(context.Background(), o, profiles["steady"])
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	r, err := l.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]bool{}
	for _, c := range r.Checks {
		failed[c.Name] = !c.OK
	}
	if !failed["payments captured twice"] || !failed["5xx and connection errors"] || failed["backlog gone after the run"] {
		t.Fatalf("checks %+v", r.Checks)
	}
}
