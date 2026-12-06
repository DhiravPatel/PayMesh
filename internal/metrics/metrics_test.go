package metrics

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestExpositionFormat(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("paymesh_test_total", "Test counter\nwith newline.", "route", "method")
	c.With("/v1/payments", "POST").Inc()
	c.With("/v1/payments", "POST").Add(2)
	c.With(`/v1/"quoted"\`, "GET").Inc()
	c.With("/v1/x", "GET").Add(-5) // ignored
	g := r.NewGauge("paymesh_test_gauge", "A gauge.")
	g.Set(3.5)
	g.Dec()
	h := r.NewHistogramVec("paymesh_test_seconds", "A histogram.", []float64{0.1, 1}, "route")
	h.With("/a").Observe(0.05)
	h.With("/a").Observe(0.5)
	h.With("/a").Observe(7)
	r.NewGaugeFunc("paymesh_test_func", "Func gauge.", func() float64 { return 42 })

	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	want := `# HELP paymesh_test_func Func gauge.
# TYPE paymesh_test_func gauge
paymesh_test_func 42
# HELP paymesh_test_gauge A gauge.
# TYPE paymesh_test_gauge gauge
paymesh_test_gauge 2.5
# HELP paymesh_test_seconds A histogram.
# TYPE paymesh_test_seconds histogram
paymesh_test_seconds_bucket{route="/a",le="0.1"} 1
paymesh_test_seconds_bucket{route="/a",le="1"} 2
paymesh_test_seconds_bucket{route="/a",le="+Inf"} 3
paymesh_test_seconds_sum{route="/a"} 7.55
paymesh_test_seconds_count{route="/a"} 3
# HELP paymesh_test_total Test counter\nwith newline.
# TYPE paymesh_test_total counter
paymesh_test_total{route="/v1/\"quoted\"\\",method="GET"} 1
paymesh_test_total{route="/v1/payments",method="POST"} 3
paymesh_test_total{route="/v1/x",method="GET"} 0
`
	if b.String() != want {
		t.Fatalf("exposition mismatch:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestRedeclareReturnsSameFamily(t *testing.T) {
	r := NewRegistry()
	a := r.NewCounterVec("x_total", "x", "a")
	b := r.NewCounterVec("x_total", "x", "a")
	if a != b {
		t.Fatal("re-declaration must return the existing family")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("mismatched re-declaration must panic")
		}
	}()
	r.NewGaugeVec("x_total", "x", "a")
}

func TestInvalidNamesPanic(t *testing.T) {
	for _, tc := range []struct{ name, label string }{{"bad-name", ""}, {"ok", "le"}, {"ok", "__x"}, {"ok", "1x"}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("%q/%q: expected panic", tc.name, tc.label)
				}
			}()
			labels := []string{}
			if tc.label != "" {
				labels = append(labels, tc.label)
			}
			NewRegistry().NewCounterVec(tc.name, "h", labels...)
		}()
	}
}

func TestSeriesCapFoldsIntoOverflow(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("cap_total", "", "id")
	for i := 0; i < MaxSeriesPerFamily+10; i++ {
		c.With("id" + strconv.Itoa(i)).Inc()
	}
	if r.DroppedSeries() != 10 {
		t.Fatalf("dropped %d", r.DroppedSeries())
	}
	if v := c.With(overflowValue).Value(); v != 10 {
		t.Fatalf("overflow series %v", v)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounter("conc_total", "")
	h := r.NewHistogram("conc_seconds", "", nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				c.Inc()
				h.Observe(0.01)
			}
		}()
	}
	wg.Wait()
	if c.Value() != 8000 || h.Count() != 8000 {
		t.Fatalf("counter %v histogram %d", c.Value(), h.Count())
	}
}

func TestHandlerAndFormatting(t *testing.T) {
	r := NewRegistry()
	r.NewGauge("inf_gauge", "").Set(math.Inf(1))
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if ct := rec.Header().Get("Content-Type"); ct != ContentType {
		t.Fatalf("content type %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "inf_gauge +Inf\n") {
		t.Fatalf("body %q", rec.Body.String())
	}
	h := NewHTTP(r)
	h.Requests.With("/v1/payments", "GET", StatusClass(404)).Inc()
	if StatusClass(503) != "5xx" || StatusClass(201) != "2xx" {
		t.Fatal("status class")
	}
}
