package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// apiError is Stripe's error envelope.
type apiError struct {
	Error struct {
		Type          string          `json:"type"`
		Code          string          `json:"code"`
		DeclineCode   string          `json:"decline_code"`
		Message       string          `json:"message"`
		Param         string          `json:"param"`
		PaymentIntent json.RawMessage `json:"payment_intent"`
	} `json:"error"`
}

// call performs one Stripe API request. For GET the form goes into the query string; for POST
// it is the form-encoded body. idemKey is sent as Idempotency-Key when non-empty (POST only).
//
// On a non-2xx response it returns the status, the body (callers may need it, e.g. a 402 that
// embeds the PaymentIntent) and a classified *sdk.AdapterError. Secrets never enter errors.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, method, path string, form url.Values, idemKey string) (int, []byte, error) {
	key, err := secretKey(ctx, conn)
	if err != nil {
		return 0, nil, err
	}
	u := baseURL + path
	var body string
	if method == http.MethodGet {
		if len(form) > 0 {
			u += "?" + form.Encode()
		}
	} else {
		body = form.Encode() // url.Values.Encode sorts keys: same operation → same body
	}
	req, err := http.NewRequestWithContext(ctx, method, u, strings.NewReader(body))
	if err != nil {
		return 0, nil, &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: errors.New("stripe: cannot build request")}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Stripe-Version", conn.Setting("api_version", defaultAPIVersion))
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
	}
	if a.logger != nil && body != "" {
		sdk.LogRedacted(ctx, a.logger, "stripe request", []byte(body),
			"provider.operation", method+" "+path)
	}
	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		// Strong idempotency: resending the same key after a transport failure is safe.
		if idemKey != "" && ae.Class != sdk.ErrCanceled {
			ae.RetryableSameOp = true
		}
		return 0, nil, ae
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this keeps every path covered
	b, err := sdk.ReadBody(resp, maxBody)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		ae.RetryableSameOp = idemKey != ""
		return resp.StatusCode, nil, ae
	}
	if a.logger != nil {
		sdk.LogRedacted(ctx, a.logger, "stripe response", b,
			"provider.operation", method+" "+path, "http.status", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, b, a.httpError(conn, resp.StatusCode, resp.Header, b, idemKey != "")
	}
	return resp.StatusCode, b, nil
}

// httpError classifies a non-2xx Stripe response (05 §5.3.2).
func (a *Adapter) httpError(conn sdk.Connection, status int, h http.Header, body []byte, idempotent bool) *sdk.AdapterError {
	var e apiError
	_ = json.Unmarshal(body, &e) // best effort; an unparseable error body keeps the HTTP mapping
	code := e.Error.Code
	if code == "" {
		code = e.Error.Type
	}
	summary := "stripe: http " + fmt.Sprint(status)
	if e.Error.Type != "" {
		summary += " type=" + e.Error.Type
	}
	if e.Error.Param != "" {
		summary += " param=" + e.Error.Param
	}
	// Provider messages are deliberately not included: they can echo request values.
	ae := sdk.HTTPStatusError(status, code, sdk.ParseRetryAfter(h.Get("Retry-After"), conn.Now()), errors.New(summary))
	switch {
	case status == http.StatusConflict:
		// A concurrent request with the same Idempotency-Key is still executing [Unverified
		// status code; documented as "conflicts with another request"]. Outcome unknown,
		// resend the same key later.
		ae.Class, ae.ReachedProvider, ae.NotProcessed, ae.RetryableSameOp = sdk.ErrProviderUnavailable, sdk.ReachMaybe, false, true
	case e.Error.Type == "idempotency_error":
		// Key reused with different parameters: the original request may have been processed,
		// so this is not a definitive failure.
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
	case status == http.StatusTooManyRequests:
		ae.RetryableSameOp = true
	case status >= 500:
		ae.RetryableSameOp = idempotent
	}
	// Stripe-Should-Retry is Stripe's explicit retry hint [Unverified header semantics].
	switch strings.ToLower(h.Get("Stripe-Should-Retry")) {
	case "true":
		ae.RetryableSameOp = true
	case "false":
		ae.RetryableSameOp = false
	}
	return ae
}

// secretKey reads the API key and checks that its mode matches the connection environment, so
// a live key can never be used on a test connection or vice versa.
func secretKey(ctx context.Context, conn sdk.Connection) (string, error) {
	k, err := sdk.GetString(ctx, conn.Credentials, credSecretKey)
	if err != nil || k == "" {
		return "", &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: errors.New("stripe: secret_key credential not configured")}
	}
	want := "_test_"
	if conn.Environment == sdk.EnvLive {
		want = "_live_"
	}
	if !strings.HasPrefix(k, "sk"+want) && !strings.HasPrefix(k, "rk"+want) {
		return "", &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: fmt.Errorf("stripe: secret_key mode does not match %s environment", conn.Environment)}
	}
	return k, nil
}

func publishableKey(ctx context.Context, conn sdk.Connection) (string, error) {
	k, err := sdk.GetString(ctx, conn.Credentials, credPublishableKey)
	if err != nil || k == "" {
		return "", &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: errors.New("stripe: publishable_key credential required for client-side confirmation")}
	}
	return k, nil
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("stripe: "+format, args...)}
}

func unsupported(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("stripe: "+format, args...)}
}

// idempotencyKey derives the provider key from the PayMesh operation ID.
func idempotencyKey(op string) (string, error) {
	if strings.TrimSpace(op) == "" {
		return "", badRequest("operation id required for idempotency key")
	}
	return sdk.IdempotencyKeyFor(op, idempotencyKeyMaxLen), nil
}

// pathID escapes a provider object ID for use in a URL path.
func pathID(id string) string { return url.PathEscape(id) }
