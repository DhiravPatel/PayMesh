package razorpay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// apiError is Razorpay's error envelope: {"error": {"code", "description", "source", "step",
// "reason", "field"}} [Verified 2026-12].
type apiError struct {
	Error struct {
		Code        string `json:"code"`
		Description string `json:"description"`
		Source      string `json:"source"`
		Step        string `json:"step"`
		Reason      string `json:"reason"`
		Field       string `json:"field"`
	} `json:"error"`
}

// Provider codes the adapter assigns to recognised error descriptions.
const (
	codeDuplicate = "duplicate_request"
	codeNotFound  = "record_not_found"
	codeInFlight  = "operation_in_progress"
)

// formBody is an encoded multipart request. It holds a document and is never logged.
type formBody struct {
	data        []byte
	contentType string
}

// call performs one authenticated Razorpay API request. Credentials are fetched per call and
// never stored. out may be nil.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, op, method, path string,
	query map[string]string, body any, headers map[string]string, out any) error {
	keyID, err := sdk.GetString(ctx, conn.Credentials, credKeyID)
	if err != nil {
		return credentialError(credKeyID)
	}
	keySecret, err := sdk.GetString(ctx, conn.Credentials, credKeySecret)
	if err != nil {
		return credentialError(credKeySecret)
	}

	u := a.baseURL + path
	if len(query) > 0 {
		q := url.Values{}
		for k, v := range query {
			q.Set(k, v)
		}
		u += "?" + q.Encode()
	}
	var rdr *bytes.Reader
	var reqBody []byte
	form, isForm := body.(formBody)
	if isForm {
		rdr = bytes.NewReader(form.data)
	} else if body != nil {
		reqBody, err = json.Marshal(body)
		if err != nil {
			return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
				Err: fmt.Errorf("razorpay %s: encode request: %w", op, err)}
		}
		rdr = bytes.NewReader(reqBody)
	}
	var req *http.Request
	if rdr != nil {
		req, err = http.NewRequestWithContext(ctx, method, u, rdr)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, u, nil)
	}
	if err != nil {
		return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: fmt.Errorf("razorpay %s: build request: %w", op, err)}
	}
	req.SetBasicAuth(keyID, keySecret)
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
		a.log(ctx, "razorpay request", op, reqBody)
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
	a.log(ctx, "razorpay response", op, b, slog.Int("http_status", resp.StatusCode))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return mapHTTPError(op, resp, b, conn)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return sdk.ProtocolError(resp.StatusCode, fmt.Errorf("razorpay %s: decode response: %w", op, err))
		}
	}
	return nil
}

// mapHTTPError converts a non-2xx response into an AdapterError using the SDK defaults, with
// Razorpay-specific overrides. A 4xx normally proves that nothing happened and lets the core use
// another provider, so every documented 4xx that does NOT prove it is listed here:
//   - "Duplicate request", "Duplicate receipt", "Order receipt should be unique", "Refund has
//     already been processed": the first request may have done the work.
//   - "another ... operation is in progress", "Another request in progress", and any 409 (a
//     refund with the same X-Refund-Idempotency key is running or was made): same.
//   - SERVER_ERROR and GATEWAY_ERROR, which Razorpay also sends with HTTP 400.
//
// "... does not exist" and "not a valid id" are ErrNotFound (Razorpay uses 400 for them).
//
// Sources [Verified 2026-12-08]: https://razorpay.com/docs/api/refunds/create-normal and
// https://razorpay.com/docs/payments/payment-gateway/s2s-integration/test-s2s/error-index
func mapHTTPError(op string, resp *http.Response, b []byte, conn sdk.Connection) *sdk.AdapterError {
	var e apiError
	_ = json.Unmarshal(b, &e)
	code := e.Error.Reason
	if code == "" || code == "NA" {
		code = e.Error.Code
	}
	desc := safeMessage(e.Error.Description)
	lower := strings.ToLower(desc)
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(lower, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("duplicate request", "duplicate receipt", "receipt should be unique", "refund has already been processed"):
		code = codeDuplicate
	case has("operation is in progress", "request in progress", "still in progress"):
		code = codeInFlight
	case resp.StatusCode == http.StatusConflict:
		code = codeDuplicate
	case has("does not exist", "is not a valid id"):
		code = codeNotFound
	}
	ae := sdk.HTTPStatusError(resp.StatusCode, code,
		sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
		fmt.Errorf("razorpay %s: http %d: %s", op, resp.StatusCode, desc))
	switch {
	case code == codeDuplicate:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
	case code == codeInFlight:
		ae.Class, ae.ReachedProvider, ae.NotProcessed, ae.RetryableSameOp = sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true
	case code == codeNotFound:
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound {
			ae.Class = sdk.ErrNotFound
		}
	case ae.Class == sdk.ErrBadRequest && (e.Error.Code == "SERVER_ERROR" || e.Error.Code == "GATEWAY_ERROR" || e.Error.Reason == "server_error"):
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrProviderUnavailable, sdk.ReachMaybe, false
	case ae.Class == sdk.ErrBadRequest && strings.TrimSuffix(lower, ".") == "authentication failed":
		ae.Class = sdk.ErrAuthentication // wrong keys; sent with 400 as well as 401
	}
	if ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable {
		ae.RetryableSameOp = true
	}
	return ae
}

func credentialError(name string) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("razorpay: credential %q not configured", name)}
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("razorpay: "+format, args...)}
}

// addressRe matches UPI IDs and e-mail addresses, which Razorpay may echo in error texts.
var addressRe = regexp.MustCompile(`[^\s"'<>()]+@[^\s"'<>()]+`)

// safeMessage strips PAN-like digit runs, UPI IDs and e-mail addresses and bounds the length of
// provider text before it is used in errors or failures.
func safeMessage(s string) string {
	return truncate(addressRe.ReplaceAllString(sdk.RedactPANs(strings.TrimSpace(s)), "[redacted]"), 200)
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
