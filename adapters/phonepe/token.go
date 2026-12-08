package phonepe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// tokenEntry is the access token of one set of credentials. Its lock is held while a token is
// fetched, so concurrent payments wait for one request instead of each sending their own.
type tokenEntry struct {
	mu        sync.Mutex
	value     string
	refreshAt time.Time
	expiresAt time.Time
}

// maxTokenEntries bounds the cache; rotated credentials leave entries behind.
const maxTokenEntries = 1000

// creds holds the connection credentials for the duration of one call only.
type creds struct {
	clientID, clientVersion, clientSecret string
}

func loadCreds(ctx context.Context, conn sdk.Connection) (creds, error) {
	var c creds
	for _, f := range []struct {
		name string
		dst  *string
	}{{credClientID, &c.clientID}, {credClientVersion, &c.clientVersion}, {credClientSecret, &c.clientSecret}} {
		v, err := sdk.GetString(ctx, conn.Credentials, f.name)
		if err != nil || v == "" {
			return creds{}, &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachNo, NotProcessed: true,
				Err: fmt.Errorf("phonepe: credential %q not configured", f.name)}
		}
		*f.dst = v
	}
	return c, nil
}

func (a *Adapter) tokenEntryFor(conn sdk.Connection, c creds) *tokenEntry {
	key := sdk.DedupeHash(Code, string(conn.Environment), c.clientID, c.clientVersion, c.clientSecret)
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.tokens[key]
	if e == nil {
		if len(a.tokens) >= maxTokenEntries {
			clear(a.tokens)
		}
		e = &tokenEntry{}
		a.tokens[key] = e
	}
	return e
}

// token returns an access token and whether it came from the cache. PhonePe requires tokens to
// be reused until shortly before expires_at [Verified 2026-12-08, uat-testing-go-live/uat-checklist];
// like its SDKs, the adapter renews one after half its life and keeps using it when the renewal
// fails for a temporary reason.
func (a *Adapter) token(ctx context.Context, conn sdk.Connection, c creds, fresh bool) (string, bool, error) {
	e := a.tokenEntryFor(conn, c)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := conn.Now()
	if !fresh && e.value != "" && now.Before(e.refreshAt) {
		return e.value, true, nil
	}
	v, exp, err := a.fetchToken(ctx, conn, c)
	if err != nil {
		ae := sdk.AsAdapterError(err)
		if !fresh && e.value != "" && now.Add(time.Minute).Before(e.expiresAt) && ae.Class != sdk.ErrAuthentication {
			return e.value, true, nil
		}
		return "", false, err
	}
	e.value, e.expiresAt, e.refreshAt = v, exp, now.Add(exp.Sub(now)/2)
	return v, false, nil
}

// dropToken forgets a token PhonePe rejected, unless it was replaced meanwhile.
func (a *Adapter) dropToken(conn sdk.Connection, c creds, value string) {
	e := a.tokenEntryFor(conn, c)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.value == value {
		e.value = ""
	}
}

// fetchToken calls /v1/oauth/token. Neither body is logged. Every error is NotProcessed: the
// operation that needed the token was not sent.
func (a *Adapter) fetchToken(ctx context.Context, conn sdk.Connection, c creds) (string, time.Time, error) {
	form := url.Values{"client_id": {c.clientID}, "client_version": {c.clientVersion},
		"client_secret": {c.clientSecret}, "grant_type": {"client_credentials"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authBase(conn.Environment)+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, badRequest("build token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	fail := func(ae *sdk.AdapterError) (string, time.Time, error) {
		ae.NotProcessed, ae.RetryableSameOp = true, ae.Class == sdk.ErrRateLimited || ae.Class == sdk.ErrProviderUnavailable
		return "", time.Time{}, ae
	}
	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		return fail(sdk.AsAdapterError(err))
	}
	defer func() { _ = resp.Body.Close() }() // ReadBody closes it too; this keeps every path covered
	b, err := sdk.ReadBody(resp, maxBody)
	if err != nil {
		return fail(sdk.AsAdapterError(err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e apiError
		_ = json.Unmarshal(b, &e)
		ae := sdk.HTTPStatusError(resp.StatusCode, safeCode(e.code()), sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
			fmt.Errorf("phonepe token: http %d", resp.StatusCode))
		// PhonePe answers wrong client credentials with 400, 401 or 404
		// [Verified 2026-12-08, api-integration/troubleshooting].
		if ae.Class == sdk.ErrBadRequest || ae.Class == sdk.ErrNotFound {
			ae.Class = sdk.ErrAuthentication
		}
		return fail(ae)
	}
	var t struct {
		AccessToken string `json:"access_token"`
		ExpiresAt   int64  `json:"expires_at"` // epoch seconds
	}
	if json.Unmarshal(b, &t) != nil || t.AccessToken == "" || strings.ContainsAny(t.AccessToken, "\r\n ") {
		return fail(sdk.ProtocolError(resp.StatusCode, errors.New("phonepe token: unexpected response")))
	}
	return t.AccessToken, time.Unix(t.ExpiresAt, 0), nil
}
