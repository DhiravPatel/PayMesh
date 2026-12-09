package cashfree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// apiError is Cashfree's error envelope {"message", "code", "type", "help"} [Verified 2026-12].
type apiError struct {
	Message string `json:"message"`
	Code    string `json:"code"`
	Type    string `json:"type"`
}

// existsCodes are API error codes that say the order is already there: an earlier request was
// processed [Verified 2026-12-08: https://www.cashfree.com/docs/api-reference/payments/errors].
var existsCodes = map[string]bool{
	"order_already_exists": true, "orderpay_already_exists": true, "order_id_already_exists": true,
	"order_already_paid": true, "refund_already_exists": true,
}

// serverTypes and serverCodes mean Cashfree or a bank failed while working on the request,
// whatever the HTTP status says [Verified 2026-12-08: same page].
var (
	serverTypes = map[string]bool{"api_error": true, "api_connection_error": true, "bad_gateway_error": true}
	serverCodes = map[string]bool{"api_request_timeout": true, "bank_processing_failure": true, "api_request_failed": true,
		"refund_post_failed": true, "order_create_failed": true}
)

// formBody is an encoded multipart request. It holds a document and is never logged.
type formBody struct {
	data        []byte
	contentType string
}

// call performs one authenticated Cashfree PG request. Credentials are fetched per call and
// never stored. out may be nil.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, op, method, path string,
	body any, headers map[string]string, out any) error {
	return a.callMax(ctx, conn, op, method, path, body, headers, out, maxBody)
}

// callMax is call with its own response size limit.
func (a *Adapter) callMax(ctx context.Context, conn sdk.Connection, op, method, path string,
	body any, headers map[string]string, out any, limit int64) error {
	clientID, err := sdk.GetString(ctx, conn.Credentials, credClientID)
	if err != nil {
		return credentialError(credClientID)
	}
	clientSecret, err := sdk.GetString(ctx, conn.Credentials, credClientSecret)
	if err != nil {
		return credentialError(credClientSecret)
	}
	var reqBody []byte
	form, isForm := body.(formBody)
	if body != nil && !isForm {
		reqBody, err = json.Marshal(body)
		if err != nil {
			return badRequest("%s: encode request: %v", op, err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL(conn)+path, bytes.NewReader(append(reqBody, form.data...)))
	if err != nil {
		return badRequest("%s: build request: %v", op, err)
	}
	if body == nil {
		req.Body, req.ContentLength, req.GetBody = http.NoBody, 0, nil
	}
	req.Header.Set("x-client-id", clientID)
	req.Header.Set("x-client-secret", clientSecret)
	req.Header.Set("x-api-version", conn.Setting("api_version", defaultAPIVersion))
	req.Header.Set("Accept", "application/json")
	if isForm {
		req.Header.Set("Content-Type", form.contentType)
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if reqBody != nil {
		a.log(ctx, "cashfree request", op, reqBody)
	}

	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this keeps every path covered
	b, err := sdk.ReadBody(resp, limit)
	if err != nil {
		return err
	}
	a.log(ctx, "cashfree response", op, b, slog.Int("http_status", resp.StatusCode))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return mapHTTPError(op, resp, b, conn.Now())
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return sdk.ProtocolError(resp.StatusCode, fmt.Errorf("cashfree %s: decode response: %w", op, err))
		}
	}
	return nil
}

// mapHTTPError converts a non-2xx response using the SDK defaults, with overrides:
//   - 409, "already exists" codes and idempotency_error (the key was used before): an earlier
//     request may have been processed, so the error is NOT definitive and the core asks for the
//     status.
//   - a server-side failure sent with a 4xx status is not definitive either.
//   - 429: wait time from x-ratelimit-retry (seconds) [Verified 2026-12-08], else Retry-After.
func mapHTTPError(op string, resp *http.Response, b []byte, now time.Time) *sdk.AdapterError {
	var e apiError
	_ = json.Unmarshal(b, &e)
	retry := time.Duration(0)
	if s := strings.TrimSpace(resp.Header.Get("x-ratelimit-retry")); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			retry = time.Duration(n) * time.Second
		}
	}
	if retry == 0 {
		retry = sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), now)
	}
	ae := sdk.HTTPStatusError(resp.StatusCode, e.Code, retry,
		fmt.Errorf("cashfree %s: http %d: %s", op, resp.StatusCode, safeMessage(e.Message)))
	switch {
	case resp.StatusCode == http.StatusConflict || existsCodes[e.Code] || e.Type == "idempotency_error":
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
	case resp.StatusCode != http.StatusTooManyRequests && (serverTypes[e.Type] || serverCodes[e.Code]):
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrProviderUnavailable, sdk.ReachMaybe, false
	}
	if ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable {
		ae.RetryableSameOp = true
	}
	return ae
}

func credentialError(name string) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("cashfree: credential %q not configured", name)}
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("cashfree: "+format, args...)}
}

// addressRe matches e-mail addresses and UPI IDs.
var addressRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+`)

// phoneRe matches phone numbers (and any other run of 10 or more digits).
var phoneRe = regexp.MustCompile(`\+?[0-9]{10,}`)

// safeMessage strips card numbers, addresses and phone numbers from provider text used in errors
// and failures, and bounds it.
func safeMessage(s string) string {
	s = sdk.RedactPANs(strings.TrimSpace(s))
	s = phoneRe.ReplaceAllString(addressRe.ReplaceAllString(s, "[redacted]"), "[redacted]")
	return truncate(s, 200)
}

func (a *Adapter) log(ctx context.Context, msg, op string, body []byte, attrs ...any) {
	if a.logger == nil {
		return
	}
	attrs = append(attrs, slog.String("provider", Code), slog.String("provider.operation", op))
	sdk.LogRedacted(ctx, a.logger, msg, body, attrs...)
}

// isNotFound reports whether err says the referenced object does not exist.
func isNotFound(err error) bool {
	var ae *sdk.AdapterError
	return errors.As(err, &ae) && ae.Class == sdk.ErrNotFound
}

// idempotencyKey formats a deterministic UUID-shaped key (Cashfree documents a UUID for
// x-idempotency-key [Verified 2026-12-08]) from the operation's stable key.
func idempotencyKey(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	b := h[:16]
	b[6] = (b[6] & 0x0f) | 0x50 // version 5 layout (name-based)
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	s := hex.EncodeToString(b)
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32]
}
