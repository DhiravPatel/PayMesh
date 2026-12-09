package adyen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// apiError is Adyen's service error envelope.
type apiError struct {
	Status       int    `json:"status"`
	ErrorCode    string `json:"errorCode"`
	Message      string `json:"message"`
	ErrorType    string `json:"errorType"`
	PSPReference string `json:"pspReference"`
}

// livePrefixRe guards the host name built from a merchant setting (no host injection).
var livePrefixRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// baseURL returns the Checkout endpoint for the connection environment
// (https://docs.adyen.com/development-resources/live-endpoints):
//
//	test: https://checkout-test.adyen.com/v71
//	live: https://{prefix}-checkout-live.adyenpayments.com/checkout/v71
func baseURL(conn sdk.Connection) (string, error) {
	if conn.Environment != sdk.EnvLive {
		return testBase, nil
	}
	p := conn.Setting("live_url_prefix", "")
	if !livePrefixRe.MatchString(p) {
		return "", badRequest("live_url_prefix setting missing or invalid")
	}
	return "https://" + p + "-checkout-live.adyenpayments.com/checkout/" + apiVersion, nil
}

func merchantAccount(conn sdk.Connection) (string, error) {
	ma := conn.Setting("merchant_account", "")
	if ma == "" {
		return "", badRequest("merchant_account setting required")
	}
	return ma, nil
}

// call POSTs a JSON body to the Checkout API.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, path string, body any, idemKey string) (int, []byte, error) {
	return a.request(ctx, conn, http.MethodPost, path, body, idemKey)
}

// request sends one request to the Checkout API. idemKey is sent as idempotency-key when set.
// Non-2xx responses return the body and a classified *sdk.AdapterError.
func (a *Adapter) request(ctx context.Context, conn sdk.Connection, method, path string, body any, idemKey string) (int, []byte, error) {
	base, err := baseURL(conn)
	if err != nil {
		return 0, nil, err
	}
	return a.send(ctx, conn, outbound{method: method, url: base + path, body: body, idemKey: idemKey, cred: credAPIKey, max: maxBody})
}

// outbound is one request to an Adyen host.
type outbound struct {
	method, url string
	body        any
	idemKey     string
	cred        string // credential sent as X-API-Key
	max         int64  // largest response body read
	accept      string // default application/json
}

func (a *Adapter) send(ctx context.Context, conn sdk.Connection, o outbound) (int, []byte, error) {
	key, err := sdk.GetString(ctx, conn.Credentials, o.cred)
	if err != nil || key == "" {
		return 0, nil, &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: fmt.Errorf("adyen: %s credential not configured", o.cred)}
	}
	var payload []byte
	if o.body != nil {
		if payload, err = json.Marshal(o.body); err != nil { // map keys are sorted: same operation → same body
			return 0, nil, badRequest("cannot encode request")
		}
	}
	op, _, _ := strings.Cut(o.method+" "+o.url, "?")
	req, err := http.NewRequestWithContext(ctx, o.method, o.url, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, badRequest("cannot build request")
	}
	req.Header.Set("X-API-Key", key)
	if o.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if o.accept == "" {
		o.accept = "application/json"
	}
	req.Header.Set("Accept", o.accept)
	if o.idemKey != "" {
		req.Header.Set("idempotency-key", o.idemKey)
	}
	if a.logger != nil {
		sdk.LogRedacted(ctx, a.logger, "adyen request", payload, "provider.operation", op)
	}
	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		if o.idemKey != "" && ae.Class != sdk.ErrCanceled {
			ae.RetryableSameOp = true // strong idempotency: resending the same key is safe
		}
		return 0, nil, ae
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this keeps every path covered
	b, err := sdk.ReadBody(resp, o.max)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		ae.RetryableSameOp = o.idemKey != ""
		return resp.StatusCode, nil, ae
	}
	if a.logger != nil && o.accept == "application/json" {
		sdk.LogRedacted(ctx, a.logger, "adyen response", b, "provider.operation", op, "http.status", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, b, httpError(conn, resp.StatusCode, resp.Header, b)
	}
	return resp.StatusCode, b, nil
}

// httpError classifies a non-2xx Adyen response
// (https://docs.adyen.com/development-resources/api-idempotency, 2026-12-08):
//   - 409, or 422 with errorCode 704: the same idempotency key is in flight or already
//     processed — outcome unknown, resend the same key later;
//   - transient-error: true marks a failure that may be retried with the same key; when it is
//     absent the request must not be retried with that key.
func httpError(conn sdk.Connection, status int, h http.Header, body []byte) *sdk.AdapterError {
	var e apiError
	_ = json.Unmarshal(body, &e) // best effort
	summary := fmt.Sprintf("adyen: http %d", status)
	if e.ErrorType != "" {
		summary += " type=" + e.ErrorType
	}
	// Provider messages are not included: they can echo request values.
	ae := sdk.HTTPStatusError(status, e.ErrorCode, sdk.ParseRetryAfter(h.Get("Retry-After"), conn.Now()), errors.New(summary))
	if status == http.StatusConflict || (status == http.StatusUnprocessableEntity && e.ErrorCode == "704") {
		ae.Class, ae.ReachedProvider, ae.NotProcessed, ae.RetryableSameOp = sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true
	}
	if status == http.StatusTooManyRequests {
		ae.RetryableSameOp = true
	}
	if strings.EqualFold(h.Get("transient-error"), "true") {
		ae.RetryableSameOp = true
	}
	return ae
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("adyen: "+format, args...)}
}

func unsupported(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("adyen: "+format, args...)}
}

func idempotencyKey(op string) (string, error) {
	if strings.TrimSpace(op) == "" {
		return "", badRequest("operation id required for idempotency key")
	}
	return sdk.IdempotencyKeyFor(op, idempotencyKeyMaxLen), nil
}
