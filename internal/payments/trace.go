package payments

import (
	"context"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Tracing helpers (15 §15.1.3). Spans carry identifiers and outcome classes only.

// endSpan marks span failed with the API error code (or "internal") when err is set, and ends it.
func endSpan(span *tracing.Span, err error) {
	if span == nil {
		return
	}
	if err != nil {
		code := "internal"
		if ae, ok := apierr.As(err); ok && ae.Code != "" {
			code = ae.Code
		}
		span.SetAttr(tracing.String(tracing.AttrErrorCode, code))
		span.Fail(code)
	}
	span.End()
}

// adapterCall is one provider call being measured: always for the metrics, and with a span (nil
// otherwise) when tracing is on.
type adapterCall struct {
	span     *tracing.Span
	provider string
	op       string
	start    time.Time
}

// startAdapterCall starts measuring a provider call, with its adapter.<provider>.<operation> span. The
// adapter's own HTTP requests become http.client children through the registry's client.
func startAdapterCall(ctx context.Context, conn *registry.Conn, op string, attrs ...tracing.Attr) (context.Context, adapterCall) {
	call := adapterCall{provider: conn.AdapterCode, op: op, start: time.Now()}
	if !tracing.Enabled() {
		return ctx, call
	}
	ctx, span := tracing.Start(ctx, "adapter."+conn.AdapterCode+"."+op, tracing.String(tracing.AttrProvider, conn.AdapterCode),
		tracing.String(tracing.AttrConnectionID, conn.ID), tracing.String(tracing.AttrOperation, op))
	span.SetAttr(attrs...)
	call.span = span
	return ctx, call
}

// end records the call's duration, whether it reached the provider and the adapter error class,
// then ends the span. Declines are observations, not errors.
func (c adapterCall) end(err error) {
	registry.ObserveCall(c.provider, c.op, c.start, err)
	span := c.span
	if span == nil {
		return
	}
	if err == nil {
		span.SetAttr(tracing.String(tracing.AttrReach, string(sdk.ReachYes)))
	} else {
		ae := sdk.AsAdapterError(err)
		class := ae.Class.String()
		span.SetAttr(tracing.String(tracing.AttrReach, string(ae.ReachedProvider)), tracing.String(tracing.AttrErrorClass, class))
		span.Fail(class)
	}
	span.End()
}
