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

// duplicateCodes are API error codes meaning "this merchant reference already exists"
// [Verified 2026-12: listed on the errors page]. A 409 is treated the same way.
var duplicateCodes = map[string]bool{
	"order_already_exists": true, "orderpay_already_exists": true, "order_id_already_exists": true,
}

// call performs one authenticated Cashfree PG request. Credentials are fetched per call and
// never stored. out may be nil.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, op, method, path string,
	body any, headers map[string]string, out any) error {
	clientID, err := sdk.GetString(ctx, conn.Credentials, credClientID)
	if err != nil {
		return credentialError(credClientID)
	}
	clientSecret, err := sdk.GetString(ctx, conn.Credentials, credClientSecret)
	if err != nil {
		return credentialError(credClientSecret)
	}
	var reqBody []byte
	if body != nil {
		reqBody, err = json.Marshal(body)
		if err != nil {
			return badRequest("%s: encode request: %v", op, err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL(conn)+path, bytes.NewReader(reqBody))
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
	if body != nil {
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
	b, err := sdk.ReadBody(resp, maxBody)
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
//   - 409 / duplicate codes: the original request may have been processed (lost response),
//     so the error is NOT definitive (weak idempotency → core resolves by status inquiry).
//   - 429: wait time from x-ratelimit-retry (seconds) [Verified 2026-12], else Retry-After.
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
	if resp.StatusCode == http.StatusConflict || duplicateCodes[e.Code] {
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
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

// safeMessage strips PAN-like digit runs and bounds provider text used in errors/failures.
func safeMessage(s string) string {
	s = sdk.RedactPANs(strings.TrimSpace(s))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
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
// x-idempotency-key [Verified 2026-12]) from the operation's stable key.
func idempotencyKey(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	b := h[:16]
	b[6] = (b[6] & 0x0f) | 0x50 // version 5 layout (name-based)
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	s := hex.EncodeToString(b)
	return s[0:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:32]
}
