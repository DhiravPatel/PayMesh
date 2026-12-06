package phonepe

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// apiResponse is PhonePe's response envelope {success, code, message, data} [Unverified].
type apiResponse struct {
	Success bool            `json:"success"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// businessErrors are envelope codes that describe a rejected API call rather than a payment
// state. They map to the HTTP status whose SDK classification they mirror [Unverified list].
var businessErrors = map[string]int{
	"BAD_REQUEST":           http.StatusBadRequest,
	"AUTHORIZATION_FAILED":  http.StatusUnauthorized,
	"INTERNAL_SERVER_ERROR": http.StatusInternalServerError,
	"TOO_MANY_REQUESTS":     http.StatusTooManyRequests,
}

// codeNotFound is returned when the merchantTransactionId is unknown [Unverified].
const codeNotFound = "TRANSACTION_NOT_FOUND"

// creds holds the connection credentials for the duration of one call only.
type creds struct {
	merchantID, saltKey, saltIndex string
}

func loadCreds(ctx context.Context, conn sdk.Connection) (creds, error) {
	var c creds
	var err error
	if c.merchantID, err = sdk.GetString(ctx, conn.Credentials, credMerchantID); err != nil || c.merchantID == "" {
		return creds{}, credentialError(credMerchantID)
	}
	if c.saltKey, err = sdk.GetString(ctx, conn.Credentials, credSaltKey); err != nil || c.saltKey == "" {
		return creds{}, credentialError(credSaltKey)
	}
	if c.saltIndex, err = sdk.GetString(ctx, conn.Credentials, credSaltIndex); err != nil || c.saltIndex == "" {
		return creds{}, credentialError(credSaltIndex)
	}
	return c, nil
}

// xVerify computes the PG v1 checksum header: hex(SHA-256(prefix + apiPath + saltKey)) + "###"
// + saltIndex, where prefix is the base64 request for POSTs and empty for status GETs
// [Verified 2026-12 for /pg/v1/pay via search snippets; status/refund variants Unverified].
func xVerify(prefix, apiPath, saltKey, saltIndex string) string {
	return sdk.SHA256Hex(prefix+apiPath+saltKey) + "###" + saltIndex
}

// call performs one PhonePe API request. payload (POST only) is JSON-encoded, base64-encoded
// and wrapped as {"request": "<base64>"}. The returned envelope has Success=false only for
// payment/refund state codes (e.g. PAYMENT_ERROR, TRANSACTION_NOT_FOUND); API rejections are
// returned as *sdk.AdapterError.
func (a *Adapter) call(ctx context.Context, conn sdk.Connection, c creds, op, method, apiPath string, payload any) (apiResponse, error) {
	var body []byte
	var xv string
	if payload != nil {
		pj, err := json.Marshal(payload)
		if err != nil {
			return apiResponse{}, badRequest("encode %s payload: %v", op, err)
		}
		a.log(ctx, "phonepe request", op, pj)
		b64 := base64.StdEncoding.EncodeToString(pj)
		body, _ = json.Marshal(map[string]string{"request": b64})
		xv = xVerify(b64, apiPath, c.saltKey, c.saltIndex)
	} else {
		xv = xVerify("", apiPath, c.saltKey, c.saltIndex)
	}
	u := baseURL(conn.Environment) + apiPath
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, u, nil)
	}
	if err != nil {
		return apiResponse{}, badRequest("build %s request: %v", op, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-VERIFY", xv)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Header.Set("X-MERCHANT-ID", c.merchantID)
	}

	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		return apiResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this keeps every path covered
	b, err := sdk.ReadBody(resp, maxBody)
	if err != nil {
		return apiResponse{}, err
	}
	a.log(ctx, "phonepe response", op, b, slog.Int("http_status", resp.StatusCode))

	var env apiResponse
	decodeErr := json.Unmarshal(b, &env)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		code := env.Code
		ae := sdk.HTTPStatusError(resp.StatusCode, code,
			sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
			fmt.Errorf("phonepe %s: http %d: %s", op, resp.StatusCode, safeMessage(env.Message)))
		adjust(ae, op, env)
		return apiResponse{}, ae
	}
	if decodeErr != nil {
		return apiResponse{}, sdk.ProtocolError(resp.StatusCode, fmt.Errorf("phonepe %s: decode response: %w", op, decodeErr))
	}
	if !env.Success {
		if isDuplicate(op, env) {
			ae := sdk.HTTPStatusError(http.StatusBadRequest, env.Code, 0,
				fmt.Errorf("phonepe %s: %s", op, safeMessage(env.Message)))
			ae.ProviderHTTPStatus = resp.StatusCode
			adjust(ae, op, env)
			return apiResponse{}, ae
		}
		if st, ok := businessErrors[env.Code]; ok {
			ae := sdk.HTTPStatusError(st, env.Code, sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
				fmt.Errorf("phonepe %s: %s: %s", op, env.Code, safeMessage(env.Message)))
			ae.ProviderHTTPStatus = resp.StatusCode
			adjust(ae, op, env)
			return apiResponse{}, ae
		}
	}
	return env, nil
}

// adjust applies PhonePe-specific overrides to an HTTP-derived AdapterError:
//   - TRANSACTION_NOT_FOUND → ErrNotFound (callers turn it into a NotFound observation);
//   - a duplicate merchantTransactionId on create is NOT definitive: the original request may
//     have been processed (weak idempotency → the core resolves via status inquiry);
//   - rate limiting and 5xx are retryable with the same reference.
func adjust(ae *sdk.AdapterError, op string, env apiResponse) {
	if env.Code == codeNotFound {
		ae.Class = sdk.ErrNotFound
	}
	if isDuplicate(op, env) {
		ae.Class, ae.ReachedProvider, ae.NotProcessed = sdk.ErrBadRequest, sdk.ReachMaybe, false
	}
	if ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable {
		ae.RetryableSameOp = true
	}
}

func isDuplicate(op string, env apiResponse) bool {
	if op != "create_payment" && op != "create_refund" {
		return false
	}
	return strings.Contains(strings.ToUpper(env.Code+" "+env.Message), "DUPLICATE")
}

func isNotFound(err error) bool {
	var ae *sdk.AdapterError
	return errors.As(err, &ae) && ae.Class == sdk.ErrNotFound
}

func credentialError(name string) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("phonepe: credential %q not configured", name)}
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("phonepe: "+format, args...)}
}

// safeMessage strips PAN-like digit runs and bounds provider text used in errors/failures.
func safeMessage(s string) string {
	s = sdk.RedactPANs(strings.TrimSpace(s))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// localSensitive are PhonePe field names (lower-cased) that sdk.RedactJSON does not know
// about but that carry PII.
var localSensitive = map[string]bool{"mobilenumber": true, "vpa": true, "upiid": true, "payervpa": true, "accountholdername": true}

// redactForLog masks PhonePe-specific PII keys before the body reaches sdk.LogRedacted (which
// handles the generic keys and PANs). Request payloads are logged decoded, never as base64,
// because base64 would hide PII from the redactor.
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
