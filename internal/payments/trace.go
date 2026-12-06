package payments

import (
	"context"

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

// startAdapterSpan starts the adapter.<provider>.<operation> span around a provider call. The
// adapter's own HTTP requests become http.client children through the registry's client.
func startAdapterSpan(ctx context.Context, conn *registry.Conn, op string, attrs ...tracing.Attr) (context.Context, *tracing.Span) {
	if !tracing.Enabled() {
		return ctx, nil
	}
	ctx, span := tracing.Start(ctx, "adapter."+conn.AdapterCode+"."+op, tracing.String(tracing.AttrProvider, conn.AdapterCode),
		tracing.String(tracing.AttrConnectionID, conn.ID), tracing.String(tracing.AttrOperation, op))
	span.SetAttr(attrs...)
	return ctx, span
}

// endAdapterSpan records whether the call reached the provider and the adapter error class,
// then ends the span. Declines are observations, not errors.
func endAdapterSpan(span *tracing.Span, err error) {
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
