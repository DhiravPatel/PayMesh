package phonepe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// apiError is PhonePe's error body [Verified 2026-12-08, api-reference/order-status and PhonePe's
// Java SDK].
type apiError struct {
	Code      string `json:"code"`
	ErrorCode string `json:"errorCode"`
	Message   string `json:"message"`
}

func (e apiError) code() string {
	if e.Code != "" {
		return e.Code
	}
	return e.ErrorCode
}

// errCodeKeyNotConfigured: the client credentials are not enabled for this API.
const errCodeKeyNotConfigured = "KEY_NOT_CONFIGURED"

// call sends one authenticated request and decodes a 2xx answer into out. A token that PhonePe
// rejects is replaced once: a 401 means the request was not processed.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, op, method, path string, payload, out any) error {
	c, err := loadCreds(ctx, conn)
	if err != nil {
		return err
	}
	var body []byte
	if payload != nil {
		if body, err = json.Marshal(payload); err != nil {
			return badRequest("encode %s request", op)
		}
		a.log(ctx, "phonepe request", op, body)
	}
	for retried := false; ; retried = true {
		tok, cached, err := a.token(ctx, conn, c, false)
		if err != nil {
			return err
		}
		err = a.send(ctx, conn, op, method, path, tok, body, out)
		if ae := sdk.AsAdapterError(err); ae != nil && ae.ProviderHTTPStatus == http.StatusUnauthorized {
			a.dropToken(conn, c, tok)
			if cached && !retried {
				continue
			}
		}
		return err
	}
}

func (a *Adapter) send(ctx context.Context, conn sdk.Connection, op, method, path, token string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, apiBase(conn.Environment)+path, bytes.NewReader(body))
	if err != nil {
		return badRequest("build %s request", op)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "O-Bearer "+token)
	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this keeps every path covered
	b, err := sdk.ReadBody(resp, maxBody)
	if err != nil {
		return err
	}
	a.log(ctx, "phonepe response", op, b, slog.Int("http_status", resp.StatusCode))
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		if len(b) == 0 && out == nil {
			return nil
		}
		if out == nil {
			out = &struct{}{}
		}
		if err := json.Unmarshal(b, out); err != nil {
			return sdk.ProtocolError(resp.StatusCode, fmt.Errorf("phonepe %s: decode response: %w", op, err))
		}
		// The error body is not documented with an HTTP status, so it may come with a 2xx.
		var e apiError
		if json.Unmarshal(b, &e) == nil && e.Code != "" && e.Code != "SUCCESS" {
			return statusError(resp, conn, op, e, http.StatusBadRequest)
		}
		return nil
	}
	var e apiError
	_ = json.Unmarshal(b, &e)
	return statusError(resp, conn, op, e, resp.StatusCode)
}

func statusError(resp *http.Response, conn sdk.Connection, op string, e apiError, status int) *sdk.AdapterError {
	code := safeCode(e.code())
	if status < 500 && code == "INTERNAL_SERVER_ERROR" {
		status = http.StatusInternalServerError
	}
	ae := sdk.HTTPStatusError(status, code, sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
		fmt.Errorf("phonepe %s: http %d %s: %s", op, resp.StatusCode, code, safeMessage(e.Message)))
	switch {
	case code == errCodeKeyNotConfigured:
		ae.Class = sdk.ErrAuthentication
	case ae.Class == sdk.ErrNotFound:
		// The core reads ErrNotFound as "no such payment". A bare 404 is a wrong URL or
		// account; only notFound decides that an order does not exist.
		ae.Class = sdk.ErrBadRequest
	case status == http.StatusRequestTimeout:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrProviderUnavailable, sdk.ReachMaybe, false
	}
	ae.RetryableSameOp = ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable
	return ae
}

// rejected reports an answer that refuses the request itself (not credentials, rate limit or an
// outage).
func rejected(err error) bool {
	var ae *sdk.AdapterError
	return errors.As(err, &ae) && ae.Class == sdk.ErrBadRequest && ae.ReachedProvider == sdk.ReachYes
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("phonepe: "+format, args...)}
}

// safeMessage strips PAN-like digit runs and bounds provider text used in errors/failures.
func safeMessage(s string) string {
	s = sdk.RedactPANs(strings.TrimSpace(s))
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	return s
}

var codeRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// safeCode returns a provider code, or "" when it does not look like one.
func safeCode(s string) string {
	if codeRe.MatchString(s) {
		return s
	}
	return ""
}

// localSensitive are PhonePe field names (lower-cased) that sdk.RedactJSON does not know about:
// personal data, and redirectUrl, which carries the customer's checkout token.
var localSensitive = map[string]bool{"phonenumber": true, "vpa": true, "accountholdername": true,
	"maskedaccountnumber": true, "unmaskedaccountnumber": true, "accountnumber": true, "redirecturl": true}

// redactForLog masks those keys before the body reaches sdk.LogRedacted, which handles the
// generic keys and PANs.
func redactForLog(b []byte) []byte {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	out, err := json.Marshal(maskKeys(v))
	if err != nil {
		return b
	}
	return out
}

func maskKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if localSensitive[strings.ToLower(k)] {
				t[k] = "[REDACTED]"
				continue
			}
			t[k] = maskKeys(val)
		}
	case []any:
		for i := range t {
			t[i] = maskKeys(t[i])
		}
	}
	return v
}

func (a *Adapter) log(ctx context.Context, msg, op string, body []byte, attrs ...any) {
	if a.logger == nil {
		return
	}
	attrs = append(attrs, slog.String("provider", Code), slog.String("provider.operation", op))
	sdk.LogRedacted(ctx, a.logger, msg, redactForLog(body), attrs...)
}
