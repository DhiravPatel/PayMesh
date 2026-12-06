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
	if body != nil {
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
	if body != nil {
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
// Razorpay-specific overrides:
//   - "Duplicate request ..." on create: the original request may have been processed, so it is
//     NOT definitive (weak idempotency → the core resolves through status inquiry).
//   - "... does not exist" / "not a valid id": Razorpay reports unknown IDs as 400
//     BAD_REQUEST_ERROR, which is reclassified as ErrNotFound.
//   - "another ... operation is in progress": a lock conflict; retryable, not processed.
func mapHTTPError(op string, resp *http.Response, b []byte, conn sdk.Connection) *sdk.AdapterError {
	var e apiError
	_ = json.Unmarshal(b, &e)
	code := e.Error.Reason
	if code == "" || code == "NA" {
		code = e.Error.Code
	}
	desc := safeMessage(e.Error.Description)
	lower := strings.ToLower(desc)
	switch {
	case strings.Contains(lower, "duplicate request") || strings.Contains(lower, "duplicate receipt"):
		code = codeDuplicate
	case strings.Contains(lower, "does not exist") || strings.Contains(lower, "is not a valid id"):
		code = codeNotFound
	case strings.Contains(lower, "operation is in progress"):
		code = codeInFlight
	}
	ae := sdk.HTTPStatusError(resp.StatusCode, code,
		sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
		fmt.Errorf("razorpay %s: http %d: %s", op, resp.StatusCode, desc))
	switch code {
	case codeDuplicate:
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
	case codeNotFound:
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound {
			ae.Class = sdk.ErrNotFound
		}
	case codeInFlight:
		ae.RetryableSameOp = true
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

// safeMessage strips PAN-like digit runs and bounds the length of provider text before it is
// used in errors or failures.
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
