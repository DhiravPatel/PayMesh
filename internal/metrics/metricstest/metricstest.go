// Package metricstest shows what a piece of code adds to the metrics.
package metricstest

import (
	"strconv"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/metrics"
)

// Samples returns the current samples of r by series, as exposed on /metrics, without histogram
// buckets and sums.
func Samples(t testing.TB, r *metrics.Registry) map[string]float64 {
	t.Helper()
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, line := range strings.Split(b.String(), "\n") {
		i := strings.LastIndexByte(line, ' ')
		if i < 0 || line[0] == '#' {
			continue
		}
		name, _, _ := strings.Cut(line[:i], "{")
		if strings.HasSuffix(name, "_bucket") || strings.HasSuffix(name, "_sum") {
			continue
		}
		v, err := strconv.ParseFloat(line[i+1:], 64)
		if err != nil {
			t.Fatalf("sample %q: %v", line, err)
		}
		out[line[:i]] = v
	}
	return out
}

// Want fails t unless fn changes the series of metrics.Default that belong to the named metrics
// exactly by want. A histogram named in want is its _count series.
func Want(t testing.TB, names []string, want map[string]float64, fn func()) {
	t.Helper()
	before := Samples(t, metrics.Default)
	fn()
	for series, v := range Samples(t, metrics.Default) {
		name, _, _ := strings.Cut(series, "{")
		listed := false
		for _, n := range names {
			listed = listed || name == n || name == n+"_count"
		}
		if d := v - before[series]; listed && d != want[series] {
			t.Errorf("%s changed by %v, want %v", series, d, want[series])
		}
	}
	after := Samples(t, metrics.Default)
	for series := range want {
		if _, ok := after[series]; !ok {
			t.Errorf("%s is missing", series)
		}
	}
}
