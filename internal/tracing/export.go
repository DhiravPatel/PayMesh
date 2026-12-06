package tracing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// scopeName is the instrumentation scope of every span.
const scopeName = "github.com/paymesh/paymesh/internal/tracing"

// OTLP/HTTP JSON mapping of opentelemetry.proto.collector.trace.v1.ExportTraceServiceRequest:
// lowerCamelCase field names, trace and span ids as hex strings, 64-bit integers (timestamps,
// intValue) as decimal strings, enums (kind, status.code) as integers.
type (
	exportRequest struct {
		ResourceSpans []resourceSpans `json:"resourceSpans"`
	}
	resourceSpans struct {
		Resource   resource     `json:"resource"`
		ScopeSpans []scopeSpans `json:"scopeSpans"`
	}
	resource struct {
		Attributes []keyValue `json:"attributes"`
	}
	scopeSpans struct {
		Scope scope      `json:"scope"`
		Spans []otlpSpan `json:"spans"`
	}
	scope struct {
		Name string `json:"name"`
	}
	otlpSpan struct {
		TraceID                string      `json:"traceId"`
		SpanID                 string      `json:"spanId"`
		ParentSpanID           string      `json:"parentSpanId,omitempty"`
		Name                   string      `json:"name"`
		Kind                   int         `json:"kind"`
		StartTimeUnixNano      string      `json:"startTimeUnixNano"`
		EndTimeUnixNano        string      `json:"endTimeUnixNano"`
		Attributes             []keyValue  `json:"attributes,omitempty"`
		DroppedAttributesCount int         `json:"droppedAttributesCount,omitempty"`
		Status                 *otlpStatus `json:"status,omitempty"`
	}
	otlpStatus struct {
		Code int `json:"code"`
	}
	keyValue struct {
		Key   string   `json:"key"`
		Value anyValue `json:"value"`
	}
	anyValue struct {
		StringValue *string  `json:"stringValue,omitempty"`
		BoolValue   *bool    `json:"boolValue,omitempty"`
		IntValue    *string  `json:"intValue,omitempty"`
		DoubleValue *float64 `json:"doubleValue,omitempty"`
	}
)

func (s *Span) otlp() otlpSpan {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := otlpSpan{TraceID: s.sc.TraceID.String(), SpanID: s.sc.SpanID.String(), Name: s.name, Kind: int(s.kind),
		StartTimeUnixNano: strconv.FormatInt(s.start.UnixNano(), 10), EndTimeUnixNano: strconv.FormatInt(s.end.UnixNano(), 10),
		DroppedAttributesCount: s.dropped}
	if s.parent.IsValid() {
		o.ParentSpanID = s.parent.String()
	}
	o.Attributes = make([]keyValue, 0, len(s.attrs)+1)
	for _, a := range s.attrs {
		o.Attributes = append(o.Attributes, a.otlp())
	}
	if s.status != statusUnset {
		o.Status = &otlpStatus{Code: int(s.status)}
		if s.errorType != "" && !s.hasAttr(AttrErrorType) {
			o.Attributes = append(o.Attributes, String(AttrErrorType, s.errorType).otlp())
		}
	}
	return o
}

func (s *Span) hasAttr(key string) bool {
	for _, a := range s.attrs {
		if a.Key == key {
			return true
		}
	}
	return false
}

// encode renders a batch as an ExportTraceServiceRequest.
func (t *Tracer) encode(spans []*Span) ([]byte, error) {
	out := make([]otlpSpan, 0, len(spans))
	for _, s := range spans {
		out = append(out, s.otlp())
	}
	req := exportRequest{ResourceSpans: []resourceSpans{{
		Resource:   resource{Attributes: t.resource},
		ScopeSpans: []scopeSpans{{Scope: scope{Name: scopeName}, Spans: out}},
	}}}
	if req.ResourceSpans[0].Resource.Attributes == nil {
		req.ResourceSpans[0].Resource.Attributes = []keyValue{}
	}
	return json.Marshal(req)
}

func (t *Tracer) enqueue(s *Span) {
	if t.closed.Load() {
		t.dropped.Add(1)
		return
	}
	select {
	case t.queue <- s:
	default:
		t.dropped.Add(1)
	}
}

// run is the export loop: a batch goes out when it reaches the batch size or when the flush
// interval elapses.
func (t *Tracer) run() {
	defer close(t.done)
	tick := time.NewTicker(t.interval)
	defer tick.Stop()
	batch := make([]*Span, 0, t.batch)
	var lastDropped uint64
	flush := func() {
		if len(batch) > 0 {
			t.export(batch)
			clear(batch)
			batch = batch[:0]
		}
		if d := t.dropped.Load(); d != lastDropped {
			t.logLimited("spans dropped: export queue full", "dropped_total", d)
			lastDropped = d
		}
	}
	drain := func() {
		for {
			select {
			case s := <-t.queue:
				batch = append(batch, s)
				if len(batch) >= t.batch {
					flush()
				}
			default:
				return
			}
		}
	}
	for {
		select {
		case s := <-t.queue:
			batch = append(batch, s)
			if len(batch) >= t.batch {
				flush()
			}
		case <-tick.C:
			flush()
		case ack := <-t.flushReq:
			drain()
			flush()
			close(ack)
		case <-t.stop:
			drain()
			flush()
			return
		}
	}
}

// export posts one batch. Failed batches are dropped (and counted): spans are diagnostics and
// must never back up into the request path.
func (t *Tracer) export(batch []*Span) {
	body, err := t.encode(batch)
	if err != nil {
		t.failed.Add(uint64(len(batch)))
		t.logLimited("trace export encoding failed", "error", err)
		return
	}
	if err := t.post(body); err != nil {
		t.failed.Add(uint64(len(batch)))
		t.logLimited("trace export failed", "error", err, "spans", len(batch))
		return
	}
	t.exported.Add(uint64(len(batch)))
}

func (t *Tracer) post(body []byte) error {
	req, err := http.NewRequestWithContext(t.exportCtx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("collector answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// logLimited logs a warning at most once a minute.
func (t *Tracer) logLimited(msg string, args ...any) {
	now := time.Now().Unix()
	last := t.lastLog.Load()
	if now-last < 60 || !t.lastLog.CompareAndSwap(last, now) {
		return
	}
	t.log.Warn(msg, args...)
}
