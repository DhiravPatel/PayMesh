package tracing

import (
	"net/http"
	"strconv"
)

// WrapTransport returns a RoundTripper that records an http.client span for each request made
// inside a trace (adapter calls to providers). Requests without a span in their context are
// passed through untouched, so background calls do not start root traces. Only the method,
// the host and the status code are recorded: never the path, query string, headers or body.
// No trace headers are sent to the remote side.
func WrapTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{base: base}
}

type transport struct{ base http.RoundTripper }

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr := global.Load()
	if tr == nil || tr.closed.Load() {
		return t.base.RoundTrip(r)
	}
	ctx := r.Context()
	if !FromContext(ctx).IsValid() {
		return t.base.RoundTrip(r)
	}
	_, span := tr.StartWith(ctx, "http.client", Options{Kind: KindClient},
		String(AttrHTTPMethod, r.Method), String(AttrServerAddress, r.URL.Hostname()))
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		span.RecordError(err)
	} else {
		span.SetAttr(Int(AttrHTTPStatusCode, resp.StatusCode))
		if resp.StatusCode >= 400 {
			span.Fail(strconv.Itoa(resp.StatusCode))
		}
	}
	span.End()
	return resp, err
}
