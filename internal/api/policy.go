package api

import (
	"net/http"
	"strings"

	"github.com/paymesh/paymesh/internal/httpx"
)

// AuthMode selects how a route authenticates its caller.
type AuthMode int

const (
	// AuthDefault resolves to AuthRequired under /v1/ and AuthNone elsewhere.
	AuthDefault AuthMode = iota
	// AuthNone: public route; credentials are ignored.
	AuthNone
	// AuthOptional: a valid credential (API key or dashboard session) is attached when present;
	// a missing or invalid one is not an error.
	AuthOptional
	// AuthRequired: secret/restricted API key or dashboard session (cookie + CSRF on unsafe
	// methods). Publishable keys only where RoutePolicy.Publishable is set.
	AuthRequired
	// AuthSession: dashboard session only (the /v1/auth/* endpoints).
	AuthSession
	// AuthClientSecret: checkout session client secret (PayMesh-Client-Secret header or
	// client_secret query parameter), optionally with a publishable key.
	AuthClientSecret
)

// IdempotencyMode selects Idempotency-Key handling (REQ-IDM-001).
type IdempotencyMode int

const (
	// IdemDefault: required on POST under /v1/, optional (honoured when sent) on PUT, PATCH
	// and DELETE under /v1/, ignored elsewhere.
	IdemDefault IdempotencyMode = iota
	// IdemRequired: missing key → 400 idempotency_key_required.
	IdemRequired
	// IdemOptional: honoured when sent.
	IdemOptional
	// IdemNone: the header is ignored.
	IdemNone
)

// RoutePolicy is the cross-cutting behaviour applied to one route pattern.
type RoutePolicy struct {
	Auth AuthMode
	// Publishable lets publishable keys (pk_) authenticate (checkout browser routes).
	Publishable bool
	Idempotency IdempotencyMode
	// BodyLimit caps the request body: 0 means the API default (256 KiB, 04 §4.1), -1 means
	// the handler enforces its own limit (file uploads, provider webhooks) and the body is
	// neither buffered nor scanned for card numbers.
	BodyLimit int64
	// SkipPAN disables card-number detection on the body (REQ-PCI-001). Only for bodies
	// PayMesh does not author or accept from merchants (provider webhooks).
	SkipPAN bool
	// CORS answers cross-origin browser requests from any origin (checkout.js routes only,
	// IMPLEMENTATION_NOTES §9). Other API routes send no CORS headers.
	CORS bool
	// NoRateLimit exempts the route from the per-tenant API rate limit.
	NoRateLimit bool
}

// IdempotencyAllowlist lists the mutating POST routes on which Idempotency-Key is optional
// rather than required (REQ-IDM-001 requires it on every POST that creates or mutates; these
// are read-like computations or provider probes with no PayMesh side effect, matching the
// OpenAPI contract's IdempotencyKeyOptional parameter).
var IdempotencyAllowlist = []string{
	"POST /v1/payments/{id}/sync",
	"POST /v1/refunds/{id}/sync",
	"POST /v1/admin/connections/{id}/validate",
	"POST /v1/admin/routing_policies/{id}/validate",
	"POST /v1/admin/routing/simulate",
	"POST /v1/admin/routing/decisions/{id}/replay",
	"POST /v1/admin/risk/simulate",
	"POST /v1/admin/webhook_endpoints/{id}/test",
	"POST /v1/admin/files",
	"POST /v1/admin/audit/verify",
	"POST /v1/checkout/sessions/{id}/otp",
}

// clientSecretRoutes are the checkout browser endpoints (IMPLEMENTATION_NOTES §2.1, §9).
var clientSecretRoutes = []string{
	"GET /v1/checkout/sessions/{id}/public",
	"POST /v1/checkout/sessions/{id}/pay",
	"POST /v1/checkout/sessions/{id}/otp",
}

// builtinPolicies are the non-default policies, keyed by normalised pattern.
func builtinPolicies() map[string]RoutePolicy {
	m := map[string]RoutePolicy{}
	for _, p := range IdempotencyAllowlist {
		m[normalizePattern(p)] = RoutePolicy{Idempotency: IdemOptional}
	}
	m[normalizePattern("PUT /v1/admin/risk_rules")] = RoutePolicy{Idempotency: IdemRequired}
	// Multipart upload: the files module enforces its own size limit and content checks.
	m[normalizePattern("POST /v1/admin/files")] = RoutePolicy{Idempotency: IdemOptional, BodyLimit: -1}
	for _, p := range clientSecretRoutes {
		pol := RoutePolicy{Auth: AuthClientSecret, Publishable: true, CORS: true}
		if strings.HasSuffix(p, "/otp") {
			pol.Idempotency = IdemOptional
		}
		m[normalizePattern(p)] = pol
	}
	// Dashboard authentication (no Idempotency-Key: these are not merchant API mutations).
	m[normalizePattern("POST /v1/auth/login")] = RoutePolicy{Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true}
	m[normalizePattern("POST /v1/auth/invitations/accept")] = RoutePolicy{Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true}
	m[normalizePattern("POST /v1/auth/logout")] = RoutePolicy{Auth: AuthOptional, Idempotency: IdemNone, NoRateLimit: true}
	for _, p := range []string{"GET /v1/auth/session", "POST /v1/auth/reauth", "POST /v1/auth/password",
		"POST /v1/auth/mfa/setup", "POST /v1/auth/mfa/enable"} {
		m[normalizePattern(p)] = RoutePolicy{Auth: AuthSession, Idempotency: IdemNone, NoRateLimit: true}
	}
	// Provider webhooks: public, provider-authored bodies with their own 1 MiB limit.
	m[normalizePattern("POST /hooks/{provider_code}/{connection_id}")] = RoutePolicy{Auth: AuthNone, BodyLimit: -1, SkipPAN: true}
	// Health details: admin principal (checked by the handler) or a config flag.
	m[normalizePattern("GET /health/details")] = RoutePolicy{Auth: AuthOptional, NoRateLimit: true}
	return m
}

// resolve fills defaults for a route.
func (p RoutePolicy) resolve(method, path string) RoutePolicy {
	api := strings.HasPrefix(path, "/v1/")
	if method == http.MethodOptions && p.Auth == AuthDefault {
		p.Auth = AuthNone // preflights never carry credentials
	}
	if p.Auth == AuthDefault {
		if api {
			p.Auth = AuthRequired
		} else {
			p.Auth = AuthNone
		}
	}
	if p.Idempotency == IdemDefault {
		switch {
		case !api:
			p.Idempotency = IdemNone
		case method == http.MethodPost:
			p.Idempotency = IdemRequired
		case method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete:
			p.Idempotency = IdemOptional
		default:
			p.Idempotency = IdemNone
		}
	}
	if p.BodyLimit == 0 {
		if api {
			p.BodyLimit = httpx.MaxBody
		} else {
			// Non-API routes (hosted pages, simulator forms) get a small default; modules
			// that accept larger bodies set their own policy.
			p.BodyLimit = 64 << 10
		}
	}
	return p
}

// splitPattern splits "METHOD /path" (method optional).
func splitPattern(pattern string) (method, path string) {
	pattern = strings.TrimSpace(pattern)
	if i := strings.IndexAny(pattern, " \t"); i > 0 && !strings.HasPrefix(pattern, "/") {
		return strings.ToUpper(pattern[:i]), strings.TrimSpace(pattern[i+1:])
	}
	return "", pattern
}

// normalizePattern renders a pattern with anonymous wildcards so policy lookups do not depend
// on the parameter names a module chose ("{id}" and "{session_id}" both become "{}").
func normalizePattern(pattern string) string {
	method, path := splitPattern(pattern)
	segs := strings.Split(path, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			if strings.HasSuffix(s, "...}") {
				segs[i] = "{...}"
			} else if s != "{$}" {
				segs[i] = "{}"
			}
		}
	}
	return method + " " + strings.Join(segs, "/")
}
