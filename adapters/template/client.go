package template

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Request headers.
// TEMPLATE: the provider's authentication and idempotency headers.
const (
	headerIdempotencyKey = "Idempotency-Key"
	idempotencyKeyMaxLen = 64
)

// apiError is the provider's error envelope for non-2xx responses:
//
//	{"error": {"code": "INVALID_AMOUNT", "message": "..."}}
//
// TEMPLATE: the provider's error envelope.
type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// codeDuplicateReference is the API error for a merchant reference that already exists. The
// original request may have been processed (its response was lost), so it is not definitive:
// the core resolves the outcome by status inquiry.
// TEMPLATE: the provider's duplicate-reference error code(s), if any.
const codeDuplicateReference = "DUPLICATE_REFERENCE"

// call performs one authenticated JSON request. body and out may be nil. idemKey, when set, is
// sent as the Idempotency-Key header. Credentials are fetched per call and never stored.
//
// Every transport failure goes through sdk.Do, which classifies it with the correct
// ReachedProvider (connect refused → ReachNo, timeout after write → ReachMaybe). Never build an
// AdapterError for a transport failure by hand.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, op, method, path string, body any, idemKey string, out any) error {
	keyID, err := sdk.GetString(ctx, conn.Credentials, credKeyID)
	if err != nil || keyID == "" {
		return credentialError(credKeyID)
	}
	keySecret, err := sdk.GetString(ctx, conn.Credentials, credKeySecret)
	if err != nil || keySecret == "" {
		return credentialError(credKeySecret)
	}
	var reqBody []byte
	if body != nil {
		if reqBody, err = json.Marshal(body); err != nil {
			return badRequest("%s: encode request: %v", op, err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL(conn)+path, bytes.NewReader(reqBody))
	if err != nil {
		return badRequest("%s: build request: %v", op, err)
	}
	if body == nil {
		req.Body, req.ContentLength, req.GetBody = http.NoBody, 0, nil
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	// TEMPLATE: the provider's authentication scheme (Basic, Bearer, request signing, ...).
	req.SetBasicAuth(keyID, keySecret)
	req.Header.Set("Accept", "application/json")
	if idemKey != "" {
		req.Header.Set(headerIdempotencyKey, idemKey)
	}
	if reqBody != nil {
		a.log(ctx, conn, "provider request", op, reqBody)
	}

	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this covers every path
	b, err := sdk.ReadBody(resp, maxBody)
	if err != nil {
		return err
	}
	a.log(ctx, conn, "provider response", op, b, slog.Int("http_status", resp.StatusCode))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return mapHTTPError(op, resp, b, conn.Now())
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			// An unparseable 2xx may hide a processed request: ProtocolError is ReachMaybe.
			return sdk.ProtocolError(resp.StatusCode, fmt.Errorf("%s %s: decode response: %w", Code, op, err))
		}
	}
	return nil
}

// mapHTTPError converts a non-2xx response with the SDK defaults (05 §5.3.2: 4xx → definitive,
// 5xx → ReachMaybe, 429 → rate limited with Retry-After), plus provider-specific overrides.
// TEMPLATE: override the defaults only where the provider documents otherwise (for example a
// 5xx documented as "not processed").
func mapHTTPError(op string, resp *http.Response, b []byte, now time.Time) *sdk.AdapterError {
	var e apiError
	_ = json.Unmarshal(b, &e)
	ae := sdk.HTTPStatusError(resp.StatusCode, e.Error.Code, sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), now),
		fmt.Errorf("%s %s: http %d: %s", Code, op, resp.StatusCode, safeMessage(e.Error.Message)))
	if resp.StatusCode == http.StatusConflict || e.Error.Code == codeDuplicateReference {
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
	}
	if ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable {
		ae.RetryableSameOp = true
	}
	return ae
}

func credentialError(name string) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("%s: credential %q not configured", Code, name)}
}

// badRequest is a request the adapter refuses to send (ReachNo, definitive).
func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf(Code+": "+format, args...)}
}

// unsupported is a method or flow the adapter does not implement (ReachNo, definitive).
func unsupported(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf(Code+": "+format, args...)}
}

// safeMessage strips PAN-like digit runs and bounds provider text used in errors and failures.
func safeMessage(s string) string {
	s = sdk.RedactPANs(strings.TrimSpace(s))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// log writes a provider body through the redactor (CNF-RED). Never log bodies any other way.
func (a *Adapter) log(ctx context.Context, conn sdk.Connection, msg, op string, body []byte, attrs ...any) {
	l := a.logger
	if l == nil {
		l = conn.Logger
	}
	if l == nil {
		return
	}
	attrs = append(attrs, slog.String("provider", Code), slog.String("provider.operation", op))
	sdk.LogRedacted(ctx, l, msg, body, attrs...)
}

// idempotencyKey derives a deterministic key from the PayMesh operation: the same operation
// always sends the same key, across retries and restarts.
func idempotencyKey(operationID, fallback string) string {
	if operationID == "" {
		operationID = fallback
	}
	if operationID == "" {
		return ""
	}
	return sdk.IdempotencyKeyFor(operationID, idempotencyKeyMaxLen)
}
