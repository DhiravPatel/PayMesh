package payu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// flex decodes a JSON string, number or bool as its literal text (never via float64), and
// null/objects/arrays as "". PayU responses mix strings and numbers for the same fields.
type flex string

// UnmarshalJSON implements json.Unmarshaler.
func (f *flex) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0:
		*f = ""
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flex(s)
	case b[0] == '-' || (b[0] >= '0' && b[0] <= '9'), string(b) == "true", string(b) == "false":
		*f = flex(b)
	default:
		*f = ""
	}
	return nil
}

func (f flex) String() string { return strings.TrimSpace(string(f)) }

// postservice calls a PayU postservice command: form POST {key, command, var1.., hash} with
// hash = sha512(key|command|var1|salt) [Verified 2026-12-08, docs/hashing-request-and-response]. Credentials are fetched per call
// and never stored. out receives the decoded JSON body.
func (a *Adapter) postservice(ctx context.Context, conn sdk.Connection, op, command string, vars []string, out any) error {
	key, err := sdk.GetString(ctx, conn.Credentials, credKey)
	if err != nil || key == "" {
		return credentialError(credKey)
	}
	salt, err := sdk.GetString(ctx, conn.Credentials, credSalt)
	if err != nil || salt == "" {
		return credentialError(credSalt)
	}
	var1 := ""
	if len(vars) > 0 {
		var1 = vars[0]
	}
	form := url.Values{}
	form.Set("key", key)
	form.Set("command", command)
	for i, v := range vars {
		form.Set("var"+strconv.Itoa(i+1), v)
	}
	form.Set("hash", sdk.SHA512Hex(key+"|"+command+"|"+var1+"|"+salt))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, postserviceURL(conn.Environment), strings.NewReader(form.Encode()))
	if err != nil {
		return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
			Err: fmt.Errorf("payu %s: build request: %w", op, err)}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if a.logger != nil {
		logged := map[string]string{}
		for k := range form {
			logged[k] = form.Get(k)
		}
		b, _ := json.Marshal(logged) // "hash" is masked by the redactor; the salt is never in the form
		a.log(ctx, "payu request", op, b)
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
	a.log(ctx, "payu response", op, b, slog.Int("http_status", resp.StatusCode))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		ae := sdk.HTTPStatusError(resp.StatusCode, "", sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
			fmt.Errorf("payu %s: http %d", op, resp.StatusCode))
		if ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable {
			ae.RetryableSameOp = true
		}
		return ae
	}
	if err := json.Unmarshal(b, out); err != nil {
		return sdk.ProtocolError(resp.StatusCode, fmt.Errorf("payu %s: decode response: %w", op, err))
	}
	return nil
}

// credentialMessageRe matches status-0 messages about rejected credentials: "Invalid Hash." is
// documented [Verified 2026-12-08, reference/recurring_payment_api]; the wording for a wrong key
// is not [Unverified].
var credentialMessageRe = regexp.MustCompile(`(?i)\b(hash|key)\b`)

// statusZeroError maps a postservice `status: 0` (web-service call failed) response.
func statusZeroError(op, msg string) *sdk.AdapterError {
	m := safeMessage(msg)
	if credentialMessageRe.MatchString(m) {
		return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachYes, NotProcessed: true,
			ProviderCode: "invalid_credentials", Err: fmt.Errorf("payu %s: %s", op, m)}
	}
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true,
		ProviderCode: "status_0", Err: fmt.Errorf("payu %s: %s", op, m)}
}

func credentialError(name string) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("payu: credential %q not configured", name)}
}

func badRequest(format string, args ...any) *sdk.AdapterError {
	return &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: fmt.Errorf("payu: "+format, args...)}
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
