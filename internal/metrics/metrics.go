// Package metrics is a small, dependency-free Prometheus-compatible metrics registry: counters,
// gauges, histograms (all with labels) and gauge functions, exposed in the Prometheus text
// exposition format 0.0.4 (spec 15 §15.1.2).
//
// Families are created through a Registry. Creating a family that already exists with the same
// type and label names returns the existing family, so packages can declare their metrics
// independently (and tests can build several servers on one registry) without coordinating
// registration order. A mismatching re-declaration panics: it is a programming error.
//
// Cardinality: callers must never use unbounded values (payment ids, emails, ...) as label
// values (15 §15.1.2). As a safety net every family caps its number of series; label
// combinations beyond the cap are folded into one series whose label values are all
// "_overflow", and DroppedSeries reports how often that happened.
package metrics

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// MaxSeriesPerFamily bounds the number of label combinations per family.
const MaxSeriesPerFamily = 10000

// ContentType is the content type of the text exposition format.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

// DefBuckets are the default histogram buckets (seconds), suited to request latencies.
var DefBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

var (
	nameRe  = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

const overflowValue = "_overflow"

// Metric type names.
const (
	typeCounter   = "counter"
	typeGauge     = "gauge"
	typeHistogram = "histogram"
)

// family is implemented by every metric family.
type family interface {
	meta() *desc
	write(w *bufio.Writer)
}

type desc struct {
	name   string
	help   string
	typ    string
	labels []string
}

func (d *desc) meta() *desc { return d }

// Registry holds metric families.
type Registry struct {
	mu       sync.RWMutex
	families map[string]family

	dropped atomic.Int64
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{families: map[string]family{}} }

// Default is the process-wide registry served on /metrics.
var Default = NewRegistry()

// DroppedSeries reports how many observations were folded into overflow series.
func (r *Registry) DroppedSeries() int64 { return r.dropped.Load() }

func validate(name string, labels []string) {
	if !nameRe.MatchString(name) {
		panic(fmt.Sprintf("metrics: invalid metric name %q", name))
	}
	seen := map[string]bool{}
	for _, l := range labels {
		if !labelRe.MatchString(l) || strings.HasPrefix(l, "__") || l == "le" {
			panic(fmt.Sprintf("metrics: invalid label name %q on %s", l, name))
		}
		if seen[l] {
			panic(fmt.Sprintf("metrics: duplicate label %q on %s", l, name))
		}
		seen[l] = true
	}
}

// register returns the existing family with name when compatible, or stores the one built by mk.
// registerAs registers a family and returns it with its concrete type. register panics when
// the name exists with another type or labels, so the assertion only fails on a programming error.
func registerAs[T family](r *Registry, name, typ string, labels []string, mk func() family) T {
	f, ok := r.register(name, typ, labels, mk).(T)
	if !ok {
		panic(fmt.Sprintf("metrics: %s has an unexpected family type", name))
	}
	return f
}

func (r *Registry) register(name, typ string, labels []string, mk func() family) family {
	validate(name, labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.families[name]; ok {
		d := f.meta()
		if d.typ != typ || strings.Join(d.labels, "\x00") != strings.Join(labels, "\x00") {
			panic(fmt.Sprintf("metrics: %s re-declared as %s%v (was %s%v)", name, typ, labels, d.typ, d.labels))
		}
		return f
	}
	f := mk()
	r.families[name] = f
	return f
}

// ---------------------------------------------------------------- series storage

// atomicFloat is a float64 updated with compare-and-swap.
type atomicFloat struct{ bits atomic.Uint64 }

func (a *atomicFloat) add(v float64) {
	for {
		old := a.bits.Load()
		if a.bits.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+v)) {
			return
		}
	}
}
func (a *atomicFloat) set(v float64) { a.bits.Store(math.Float64bits(v)) }
func (a *atomicFloat) get() float64  { return math.Float64frombits(a.bits.Load()) }

// seriesMap stores one value per label combination.
type seriesMap[T any] struct {
	mu     sync.RWMutex
	series map[string]*entry[T]
	newT   func() *T
	nLabel int
	reg    *Registry
}

type entry[T any] struct {
	values []string
	v      *T
}

func newSeriesMap[T any](reg *Registry, nLabel int, newT func() *T) *seriesMap[T] {
	return &seriesMap[T]{series: map[string]*entry[T]{}, newT: newT, nLabel: nLabel, reg: reg}
}

func (s *seriesMap[T]) get(name string, values []string) *T {
	if len(values) != s.nLabel {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", name, s.nLabel, len(values)))
	}
	key := strings.Join(values, "\xff")
	s.mu.RLock()
	e, ok := s.series[key]
	s.mu.RUnlock()
	if ok {
		return e.v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.series[key]; ok {
		return e.v
	}
	if len(s.series) >= MaxSeriesPerFamily {
		s.reg.dropped.Add(1)
		ov := make([]string, s.nLabel)
		for i := range ov {
			ov[i] = overflowValue
		}
		okey := strings.Join(ov, "\xff")
		if e, ok := s.series[okey]; ok {
			return e.v
		}
		key, values = okey, ov
	}
	e = &entry[T]{values: append([]string(nil), values...), v: s.newT()}
	s.series[key] = e
	return e.v
}

// sorted returns the entries ordered by label values (deterministic exposition).
func (s *seriesMap[T]) sorted() []*entry[T] {
	s.mu.RLock()
	out := make([]*entry[T], 0, len(s.series))
	for _, e := range s.series {
		out = append(out, e)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.Join(out[i].values, "\xff") < strings.Join(out[j].values, "\xff")
	})
	return out
}

// ---------------------------------------------------------------- counters

// Counter is one counter series.
type Counter struct{ v atomicFloat }

// Inc adds 1.
func (c *Counter) Inc() { c.v.add(1) }

// Add adds a non-negative value (negative values are ignored: counters only go up).
func (c *Counter) Add(v float64) {
	if v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) {
		c.v.add(v)
	}
}

// Value returns the current value (tests).
func (c *Counter) Value() float64 { return c.v.get() }

// CounterVec is a counter family.
type CounterVec struct {
	desc
	s *seriesMap[Counter]
}

// NewCounterVec declares (or returns the existing) counter family.
func (r *Registry) NewCounterVec(name, help string, labels ...string) *CounterVec {
	return registerAs[*CounterVec](r, name, typeCounter, labels, func() family {
		return &CounterVec{desc: desc{name, help, typeCounter, labels}, s: newSeriesMap(r, len(labels), func() *Counter { return &Counter{} })}
	})
}

// NewCounter declares an unlabelled counter.
func (r *Registry) NewCounter(name, help string) *Counter { return r.NewCounterVec(name, help).With() }

// With returns the series for label values (in declaration order).
func (c *CounterVec) With(values ...string) *Counter { return c.s.get(c.name, values) }

func (c *CounterVec) write(w *bufio.Writer) {
	writeHeader(w, &c.desc)
	for _, e := range c.s.sorted() {
		writeSample(w, c.name, c.labels, e.values, "", "", e.v.v.get())
	}
}

// ---------------------------------------------------------------- gauges

// Gauge is one gauge series.
type Gauge struct{ v atomicFloat }

// Set sets the value.
func (g *Gauge) Set(v float64) { g.v.set(v) }

// Add adds v (may be negative).
func (g *Gauge) Add(v float64) { g.v.add(v) }

// Inc adds 1.
func (g *Gauge) Inc() { g.v.add(1) }

// Dec subtracts 1.
func (g *Gauge) Dec() { g.v.add(-1) }

// Value returns the current value (tests).
func (g *Gauge) Value() float64 { return g.v.get() }

// GaugeVec is a gauge family.
type GaugeVec struct {
	desc
	s *seriesMap[Gauge]
}

// NewGaugeVec declares (or returns the existing) gauge family.
func (r *Registry) NewGaugeVec(name, help string, labels ...string) *GaugeVec {
	return registerAs[*GaugeVec](r, name, typeGauge, labels, func() family {
		return &GaugeVec{desc: desc{name, help, typeGauge, labels}, s: newSeriesMap(r, len(labels), func() *Gauge { return &Gauge{} })}
	})
}

// NewGauge declares an unlabelled gauge.
func (r *Registry) NewGauge(name, help string) *Gauge { return r.NewGaugeVec(name, help).With() }

// With returns the series for label values.
func (g *GaugeVec) With(values ...string) *Gauge { return g.s.get(g.name, values) }

func (g *GaugeVec) write(w *bufio.Writer) {
	writeHeader(w, &g.desc)
	for _, e := range g.s.sorted() {
		writeSample(w, g.name, g.labels, e.values, "", "", e.v.v.get())
	}
}

// gaugeFunc is an unlabelled gauge evaluated at scrape time.
type gaugeFunc struct {
	desc
	mu sync.Mutex
	fn func() float64
}

// NewGaugeFunc declares a gauge whose value is computed by fn on every scrape (for example a
// database pool statistic). Re-declaring the name replaces the function, so a restarted
// component can rebind it.
func (r *Registry) NewGaugeFunc(name, help string, fn func() float64) {
	f := r.register(name, typeGauge, nil, func() family {
		return &gaugeFunc{desc: desc{name, help, typeGauge, nil}}
	})
	gf, ok := f.(*gaugeFunc)
	if !ok {
		panic(fmt.Sprintf("metrics: %s already declared as a gauge vector", name))
	}
	gf.mu.Lock()
	gf.fn = fn
	gf.mu.Unlock()
}

func (g *gaugeFunc) write(w *bufio.Writer) {
	g.mu.Lock()
	fn := g.fn
	g.mu.Unlock()
	if fn == nil {
		return
	}
	writeHeader(w, &g.desc)
	writeSample(w, g.name, nil, nil, "", "", fn())
}

// gaugeSetFunc is a labelled gauge whose whole set of series is computed at scrape time.
type gaugeSetFunc struct {
	desc
	mu sync.Mutex
	fn func(emit func(v float64, values ...string))
}

// NewGaugeSetFunc declares a labelled gauge whose series are what fn emits on each scrape. A label
// combination that fn no longer emits disappears, unlike a GaugeVec series, which keeps its last
// value. fn must be fast and must not block. Re-declaring the name replaces the function.
func (r *Registry) NewGaugeSetFunc(name, help string, fn func(emit func(v float64, values ...string)), labels ...string) {
	g := registerAs[*gaugeSetFunc](r, name, typeGauge, labels, func() family {
		return &gaugeSetFunc{desc: desc{name, help, typeGauge, labels}}
	})
	g.mu.Lock()
	g.fn = fn
	g.mu.Unlock()
}

func (g *gaugeSetFunc) write(w *bufio.Writer) {
	g.mu.Lock()
	fn := g.fn
	g.mu.Unlock()
	writeHeader(w, &g.desc)
	n := 0
	fn(func(v float64, values ...string) {
		if len(values) != len(g.labels) {
			panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", g.name, len(g.labels), len(values)))
		}
		if n++; n <= MaxSeriesPerFamily {
			writeSample(w, g.name, g.labels, values, "", "", v)
		}
	})
}

// ---------------------------------------------------------------- histograms

// Histogram is one histogram series.
type Histogram struct {
	mu     sync.Mutex
	upper  []float64
	counts []uint64 // per bucket (non-cumulative); the last element is +Inf
	sum    float64
	count  uint64
}

// Observe records one value.
func (h *Histogram) Observe(v float64) {
	if math.IsNaN(v) {
		return
	}
	i := sort.SearchFloat64s(h.upper, v) // first bucket with upper >= v
	h.mu.Lock()
	h.counts[i]++
	h.sum += v
	h.count++
	h.mu.Unlock()
}

// Count returns the number of observations (tests).
func (h *Histogram) Count() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

// HistogramVec is a histogram family.
type HistogramVec struct {
	desc
	buckets []float64
	s       *seriesMap[Histogram]
}

// NewHistogramVec declares (or returns the existing) histogram family. nil buckets means
// DefBuckets. Buckets must be strictly increasing.
func (r *Registry) NewHistogramVec(name, help string, buckets []float64, labels ...string) *HistogramVec {
	if buckets == nil {
		buckets = DefBuckets
	}
	for i := 1; i < len(buckets); i++ {
		if !(buckets[i] > buckets[i-1]) {
			panic(fmt.Sprintf("metrics: %s buckets must be strictly increasing", name))
		}
	}
	b := append([]float64(nil), buckets...)
	if n := len(b); n > 0 && math.IsInf(b[n-1], 1) {
		b = b[:n-1]
	}
	return registerAs[*HistogramVec](r, name, typeHistogram, labels, func() family {
		return &HistogramVec{desc: desc{name, help, typeHistogram, labels}, buckets: b,
			s: newSeriesMap(r, len(labels), func() *Histogram {
				return &Histogram{upper: b, counts: make([]uint64, len(b)+1)}
			})}
	})
}

// NewHistogram declares an unlabelled histogram.
func (r *Registry) NewHistogram(name, help string, buckets []float64) *Histogram {
	return r.NewHistogramVec(name, help, buckets).With()
}

// With returns the series for label values.
func (h *HistogramVec) With(values ...string) *Histogram { return h.s.get(h.name, values) }

func (h *HistogramVec) write(w *bufio.Writer) {
	writeHeader(w, &h.desc)
	for _, e := range h.s.sorted() {
		hs := e.v
		hs.mu.Lock()
		counts := append([]uint64(nil), hs.counts...)
		sum, count := hs.sum, hs.count
		hs.mu.Unlock()
		var cum uint64
		for i, ub := range h.buckets {
			cum += counts[i]
			writeSample(w, h.name+"_bucket", h.labels, e.values, "le", formatFloat(ub), float64(cum))
		}
		writeSample(w, h.name+"_bucket", h.labels, e.values, "le", "+Inf", float64(count))
		writeSample(w, h.name+"_sum", h.labels, e.values, "", "", sum)
		writeSample(w, h.name+"_count", h.labels, e.values, "", "", float64(count))
	}
}

// ---------------------------------------------------------------- exposition

// WriteText writes every family in the text exposition format 0.0.4, sorted by name.
func (r *Registry) WriteText(out io.Writer) error {
	r.mu.RLock()
	names := make([]string, 0, len(r.families))
	for n := range r.families {
		names = append(names, n)
	}
	fams := make([]family, 0, len(names))
	sort.Strings(names)
	for _, n := range names {
		fams = append(fams, r.families[n])
	}
	r.mu.RUnlock()
	w := bufio.NewWriter(out)
	for _, f := range fams {
		f.write(w)
	}
	return w.Flush()
}

// Handler serves the registry (GET /metrics).
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ContentType)
		w.Header().Set("Cache-Control", "no-store")
		_ = r.WriteText(w)
	})
}

// writeHeader and writeSample ignore write errors: bufio.Writer errors are sticky and the
// caller checks Flush.
func writeHeader(w *bufio.Writer, d *desc) {
	if d.help != "" {
		_, _ = w.WriteString("# HELP " + d.name + " " + escapeHelp(d.help) + "\n")
	}
	_, _ = w.WriteString("# TYPE " + d.name + " " + d.typ + "\n")
}

func writeSample(w *bufio.Writer, name string, labels, values []string, extraName, extraValue string, v float64) {
	_, _ = w.WriteString(name)
	if len(labels) > 0 || extraName != "" {
		_ = w.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				_ = w.WriteByte(',')
			}
			_, _ = w.WriteString(l + `="` + escapeLabel(values[i]) + `"`)
		}
		if extraName != "" {
			if len(labels) > 0 {
				_ = w.WriteByte(',')
			}
			_, _ = w.WriteString(extraName + `="` + extraValue + `"`)
		}
		_ = w.WriteByte('}')
	}
	_ = w.WriteByte(' ')
	_, _ = w.WriteString(formatFloat(v))
	_ = w.WriteByte('\n')
}

func formatFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

var (
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	labelEscaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
)

func escapeHelp(s string) string  { return helpEscaper.Replace(s) }
func escapeLabel(s string) string { return labelEscaper.Replace(s) }
