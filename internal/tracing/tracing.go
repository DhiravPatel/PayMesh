// Package tracing is a small, dependency-free tracer compatible with OpenTelemetry (spec 15
// §15.1.3). Spans are exported over OTLP/HTTP with JSON encoding (POST <endpoint>/v1/traces);
// trace context travels in W3C traceparent strings (incoming HTTP requests and outbox rows).
//
// Spans form the tree http.server > payments.create > risk.assess, routing.evaluate,
// adapter.<provider>.<operation> > http.client; webhook deliveries (webhooks.deliver) use the
// trace context stored on their outbox event as parent, and job executions get job.<kind>.
//
// Tracing is off unless a Tracer is installed with SetGlobal. While it is off, Start returns
// the context unchanged and a nil *Span; every Span method accepts a nil receiver, so call
// sites need no checks and pay no allocation. Attributes are redacted by an allow-list of keys
// (see Allowed): request bodies, query strings, VPAs, e-mail addresses, card data and secrets
// are never exported.
package tracing

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TraceID is a W3C trace id.
type TraceID [16]byte

// IsValid reports whether the id is not all zeros.
func (t TraceID) IsValid() bool { return t != TraceID{} }

// String returns the lowercase hex form.
func (t TraceID) String() string { return hex.EncodeToString(t[:]) }

// SpanID is a W3C parent/span id.
type SpanID [8]byte

// IsValid reports whether the id is not all zeros.
func (s SpanID) IsValid() bool { return s != SpanID{} }

// String returns the lowercase hex form.
func (s SpanID) String() string { return hex.EncodeToString(s[:]) }

// SpanContext identifies a span across process boundaries.
type SpanContext struct {
	TraceID TraceID
	SpanID  SpanID
	Sampled bool
}

// IsValid reports whether both ids are set.
func (sc SpanContext) IsValid() bool { return sc.TraceID.IsValid() && sc.SpanID.IsValid() }

// Kind is the OTLP span kind.
type Kind int

// Span kinds (OTLP SpanKind enum values).
const (
	KindInternal Kind = 1
	KindServer   Kind = 2
	KindClient   Kind = 3
	KindProducer Kind = 4
	KindConsumer Kind = 5
)

// statusCode is the OTLP status code.
type statusCode int

const (
	statusUnset statusCode = 0
	statusError statusCode = 2
)

// Sampler decides whether a new span is recorded and exported.
type Sampler interface {
	ShouldSample(parent SpanContext, trace TraceID) bool
}

// ParentBasedRatio returns the default sampler: a span with a parent follows the parent's
// sampled flag; a root span is sampled with probability ratio (clamped to [0, 1]), decided
// deterministically from the trace id like OpenTelemetry's TraceIdRatioBased sampler.
func ParentBasedRatio(ratio float64) Sampler {
	switch {
	case ratio >= 1:
		return parentBased{all: true}
	case ratio > 0:
		return parentBased{bound: uint64(ratio * (1 << 63))}
	default:
		return parentBased{}
	}
}

type parentBased struct {
	all   bool
	bound uint64
}

func (p parentBased) ShouldSample(parent SpanContext, trace TraceID) bool {
	if parent.IsValid() {
		return parent.Sampled
	}
	if p.all {
		return true
	}
	var x uint64
	for _, b := range trace[8:] {
		x = x<<8 | uint64(b)
	}
	return x>>1 < p.bound
}

// Config configures a Tracer.
type Config struct {
	// Endpoint is the OTLP/HTTP base URL ("http://jaeger:4318"); "/v1/traces" is appended
	// unless the URL already ends with it.
	Endpoint string
	// Sampler defaults to ParentBasedRatio(1).
	Sampler Sampler
	// Resource attributes (service.name, service.version, deployment.environment, ...). They
	// describe the process and are not subject to the span attribute allow-list.
	Resource []Attr
	// QueueSize bounds the spans waiting for export (default 2048). Spans ended while the
	// queue is full are dropped and counted.
	QueueSize int
	// BatchSize is the number of queued spans that triggers an export (default 512).
	BatchSize int
	// FlushInterval exports a partial batch (default 5 s).
	FlushInterval time.Duration
	// Client posts the batches (default: a client with a 10 s timeout).
	Client *http.Client
	Logger *slog.Logger
}

// Stats are the exporter counters.
type Stats struct {
	Exported uint64 // spans accepted by the collector
	Dropped  uint64 // spans dropped because the queue was full or the tracer shut down
	Failed   uint64 // spans lost in failed exports
}

// Tracer creates spans and exports them in batches.
type Tracer struct {
	url      string
	sampler  Sampler
	resource []keyValue
	batch    int
	interval time.Duration
	client   *http.Client
	log      *slog.Logger

	queue    chan *Span
	flushReq chan chan struct{}
	stop     chan struct{}
	done     chan struct{}
	closed   atomic.Bool
	stopOnce sync.Once

	exportCtx    context.Context
	cancelExport context.CancelFunc

	exported, dropped, failed atomic.Uint64
	lastLog                   atomic.Int64
}

// New starts a tracer with its export loop. Call Shutdown to flush and stop it.
func New(cfg Config) (*Tracer, error) {
	u := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, fmt.Errorf("tracing: OTLP endpoint must be an http(s) URL, got %q", cfg.Endpoint)
	}
	if !strings.HasSuffix(u, "/v1/traces") {
		u += "/v1/traces"
	}
	if cfg.Sampler == nil {
		cfg.Sampler = ParentBasedRatio(1)
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 2048
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 512
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	t := &Tracer{url: u, sampler: cfg.Sampler, batch: cfg.BatchSize, interval: cfg.FlushInterval, client: cfg.Client,
		log: cfg.Logger.With("component", "tracing"), queue: make(chan *Span, cfg.QueueSize),
		flushReq: make(chan chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	for _, a := range cfg.Resource {
		t.resource = append(t.resource, a.otlp())
	}
	t.exportCtx, t.cancelExport = context.WithCancel(context.Background())
	go t.run()
	return t, nil
}

// Stats returns the exporter counters.
func (t *Tracer) Stats() Stats {
	return Stats{Exported: t.exported.Load(), Dropped: t.dropped.Load(), Failed: t.failed.Load()}
}

// ForceFlush exports every span ended so far and waits for the export (tests, shutdown).
func (t *Tracer) ForceFlush(ctx context.Context) error {
	ack := make(chan struct{})
	select {
	case t.flushReq <- ack:
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-ack:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown stops accepting spans, exports the queued ones and stops the export loop. When
// ctx expires first, the in-flight export is abandoned.
func (t *Tracer) Shutdown(ctx context.Context) error {
	t.stopOnce.Do(func() {
		t.closed.Store(true)
		close(t.stop)
	})
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		t.cancelExport()
		<-t.done
		return ctx.Err()
	}
}

var global atomic.Pointer[Tracer]

// SetGlobal installs the process tracer (nil disables tracing).
func SetGlobal(t *Tracer) { global.Store(t) }

// Global returns the process tracer (nil when tracing is off).
func Global() *Tracer { return global.Load() }

// Enabled reports whether a tracer is installed. Call sites that would build span names or
// attributes at some cost can skip that work when it is false.
func Enabled() bool {
	t := global.Load()
	return t != nil && !t.closed.Load()
}

// Options are the less common span settings.
type Options struct {
	// Kind defaults to KindInternal.
	Kind Kind
	// Parent, when valid, is the parent instead of the span in the context (an incoming
	// traceparent, or the trace context stored on an outbox event).
	Parent SpanContext
}

// Start starts an internal span with the global tracer as a child of the span in ctx.
func Start(ctx context.Context, name string, attrs ...Attr) (context.Context, *Span) {
	return global.Load().StartWith(ctx, name, Options{}, attrs...)
}

// StartWith starts a span with the global tracer.
func StartWith(ctx context.Context, name string, o Options, attrs ...Attr) (context.Context, *Span) {
	return global.Load().StartWith(ctx, name, o, attrs...)
}

// Start starts an internal span as a child of the span in ctx.
func (t *Tracer) Start(ctx context.Context, name string, attrs ...Attr) (context.Context, *Span) {
	return t.StartWith(ctx, name, Options{}, attrs...)
}

// StartWith starts a span. A nil or shut down tracer returns ctx unchanged and a nil span.
func (t *Tracer) StartWith(ctx context.Context, name string, o Options, attrs ...Attr) (context.Context, *Span) {
	if t == nil || t.closed.Load() {
		return ctx, nil
	}
	parent := o.Parent
	if !parent.IsValid() {
		parent = FromContext(ctx)
	}
	s := &Span{t: t, name: name, kind: o.Kind}
	if s.kind == 0 {
		s.kind = KindInternal
	}
	if parent.IsValid() {
		s.sc.TraceID, s.parent = parent.TraceID, parent.SpanID
	} else {
		s.sc.TraceID = newTraceID()
	}
	s.sc.SpanID = newSpanID()
	s.sc.Sampled = t.sampler.ShouldSample(parent, s.sc.TraceID)
	if s.sc.Sampled {
		s.start = time.Now()
		s.attrs = make([]Attr, 0, len(attrs)+4)
		s.addLocked(attrs)
	}
	return context.WithValue(ctx, spanKey{}, s), s
}

func newTraceID() TraceID {
	var id TraceID
	for {
		hi, lo := rand.Uint64(), rand.Uint64() //nolint:gosec // G404: trace ids need uniqueness, not secrecy (ChaCha8-seeded runtime source)
		for i := range 8 {
			id[i], id[8+i] = byte(hi>>(56-8*i)), byte(lo>>(56-8*i))
		}
		if id.IsValid() {
			return id
		}
	}
}

func newSpanID() SpanID {
	var id SpanID
	for {
		v := rand.Uint64() //nolint:gosec // G404: span ids need uniqueness, not secrecy
		for i := range 8 {
			id[i] = byte(v >> (56 - 8*i))
		}
		if id.IsValid() {
			return id
		}
	}
}

type spanKey struct{}

// SpanFromContext returns the current span (nil when none).
func SpanFromContext(ctx context.Context) *Span {
	s, _ := ctx.Value(spanKey{}).(*Span)
	return s
}

// FromContext returns the trace context of the current span (zero when none).
func FromContext(ctx context.Context) SpanContext {
	if s := SpanFromContext(ctx); s != nil {
		return s.sc
	}
	return SpanContext{}
}

// Span is one operation. Every method accepts a nil receiver (tracing off). Spans that were
// not sampled carry their context for propagation but record nothing.
type Span struct {
	t      *Tracer
	sc     SpanContext
	parent SpanID
	name   string
	kind   Kind
	start  time.Time

	mu        sync.Mutex
	end       time.Time
	attrs     []Attr
	dropped   int
	status    statusCode
	errorType string
	ended     bool
}

// Context returns the span's trace context (zero for a nil span).
func (s *Span) Context() SpanContext {
	if s == nil {
		return SpanContext{}
	}
	return s.sc
}

// IsRecording reports whether the span is sampled and not ended.
func (s *Span) IsRecording() bool {
	if s == nil || !s.sc.Sampled {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ended
}

// SetAttr adds attributes; keys outside the allow-list are dropped.
func (s *Span) SetAttr(attrs ...Attr) {
	if s == nil || !s.sc.Sampled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.addLocked(attrs)
	}
}

func (s *Span) addLocked(attrs []Attr) {
	for _, a := range attrs {
		if !allowed[a.Key] {
			s.dropped++
			continue
		}
		replaced := false
		for i := range s.attrs {
			if s.attrs[i].Key == a.Key {
				s.attrs[i], replaced = a, true
				break
			}
		}
		if !replaced {
			s.attrs = append(s.attrs, a)
		}
	}
}

// Fail marks the span as failed with a short, non-sensitive error type (an error code or
// class, never an error message).
func (s *Span) Fail(errorType string) {
	if s == nil || !s.sc.Sampled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.status, s.errorType = statusError, errorType
	}
}

// RecordError marks the span as failed when err is not nil. Only the error's Go type is
// exported (error.type); messages may carry personal data and are never exported.
func (s *Span) RecordError(err error) {
	if s == nil || err == nil || !s.sc.Sampled {
		return
	}
	s.Fail(errorType(err))
}

func errorType(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return fmt.Sprintf("%T", err)
}

// End finishes the span and queues it for export. Later calls are ignored.
func (s *Span) End() {
	if s == nil || !s.sc.Sampled {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended, s.end = true, time.Now()
	s.mu.Unlock()
	s.t.enqueue(s)
}

// Inject returns the W3C traceparent of the current span ("" when there is none).
func Inject(ctx context.Context) string {
	sc := FromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return Format(sc)
}

// Format renders a traceparent: 00-<trace id>-<span id>-<flags>.
func Format(sc SpanContext) string {
	var b [55]byte
	b[0], b[1], b[2] = '0', '0', '-'
	hex.Encode(b[3:35], sc.TraceID[:])
	b[35] = '-'
	hex.Encode(b[36:52], sc.SpanID[:])
	b[52], b[53], b[54] = '-', '0', '0'
	if sc.Sampled {
		b[54] = '1'
	}
	return string(b[:])
}

// Extract parses a W3C traceparent. Malformed values yield the zero SpanContext.
func Extract(h string) SpanContext {
	h = strings.TrimSpace(h)
	if len(h) < 55 || h[2] != '-' || h[35] != '-' || h[52] != '-' {
		return SpanContext{}
	}
	ver, ok := hexByte(h[0:2])
	if !ok || ver == 0xff || (ver == 0 && len(h) != 55) || (len(h) > 55 && h[55] != '-') {
		return SpanContext{}
	}
	var sc SpanContext
	if !decodeLowerHex(sc.TraceID[:], h[3:35]) || !decodeLowerHex(sc.SpanID[:], h[36:52]) {
		return SpanContext{}
	}
	flags, ok := hexByte(h[53:55])
	if !ok || !sc.IsValid() {
		return SpanContext{}
	}
	sc.Sampled = flags&1 == 1
	return sc
}

func hexByte(s string) (byte, bool) {
	var b [1]byte
	if !decodeLowerHex(b[:], s) {
		return 0, false
	}
	return b[0], true
}

// decodeLowerHex decodes lowercase hex only (W3C trace context forbids uppercase).
func decodeLowerHex(dst []byte, s string) bool {
	if len(s) != 2*len(dst) {
		return false
	}
	for i := range dst {
		hi, ok1 := nibble(s[2*i])
		lo, ok2 := nibble(s[2*i+1])
		if !ok1 || !ok2 {
			return false
		}
		dst[i] = hi<<4 | lo
	}
	return true
}

func nibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}
