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
	// SameOrigin refuses cross-site browser requests (Sec-Fetch-Site: cross-site, or an Origin
	// that is not this server). It guards the unauthenticated endpoints that set or clear the
	// session cookie, where a cross-site form could otherwise sign a victim in to an account
	// the attacker controls (login CSRF) or sign them out.
	SameOrigin bool
	// Public limits callers that are not authenticated to a tenant, per client IP or per path
	// value: it bounds what an anonymous caller can make PayMesh do (open checkout sessions, ask
	// providers for a status, store webhooks). See publicLimits.
	Public []PublicLimit
}

// PublicLimit is one token bucket of an unauthenticated route.
type PublicLimit struct {
	// By is "ip" (the client address, httpx.ClientIP: configure PAYMESH_TRUSTED_PROXIES behind a
	// proxy, or every client shares the proxy's bucket) or the name of a path wildcard of the
	// route ("token", "connection_id"), which bounds one object whoever calls.
	By    string
	Limit RateLimit
}

// IdempotencyAllowlist lists the mutating POST routes on which Idempotency-Key is optional
// rather than required (REQ-IDM-001 requires it on every POST that creates or mutates; these
// are read-like computations or provider probes, matching the OpenAPI contract's
// IdempotencyKeyOptional parameter). The two sync routes record what the provider answers, and
// read scopes may call them on purpose: they only bring PayMesh's copy in line with the
// provider (rate limited per payment), they never move money.
var IdempotencyAllowlist = []string{
	"POST /v1/payments/{id}/sync",
	"POST /v1/refunds/{id}/sync",
	"POST /v1/admin/connections/{id}/validate",
	"POST /v1/admin/routing_policies/{id}/validate",
	"POST /v1/admin/routing/simulate",
	"POST /v1/admin/routing/decisions/{id}/replay",
	"POST /v1/admin/risk/simulate",
	"POST /v1/admin/webhook_endpoints/{id}/test",
	"POST /v1/admin/alert_channels/{id}/test",
	"POST /v1/admin/message_endpoints/{id}/test",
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

var returnLimits = []PublicLimit{{By: "ip", Limit: RateLimit{Rate: 1, Burst: 30}}, {By: "attempt_id", Limit: RateLimit{Rate: 0.2, Burst: 5}}}

var mandateReturnLimits = []PublicLimit{{By: "ip", Limit: RateLimit{Rate: 1, Burst: 30}}, {By: "mandate_id", Limit: RateLimit{Rate: 0.2, Burst: 5}}}

// publicLimits bound the hosted pages (no API authentication). A customer's real use is a few
// page loads, one session per payment link visit, one return from the provider and status polls
// (page.js, every few seconds); the per-object buckets stop one link or attempt from being
// driven at volume from many addresses.
var publicLimits = map[string][]PublicLimit{
	// Opening a checkout session from a payment link creates rows: 10 a minute per address
	// (burst 20) and 1 a second per link (burst 30).
	"POST /pay/{token}": {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}}, {By: "token", Limit: RateLimit{Rate: 1, Burst: 30}}},
	// The provider return asks the provider for the status: once a second per address (burst
	// 30) and one every 5 s per attempt (burst 5).
	"GET /checkout/return/{attempt_id}":         returnLimits,
	"GET /checkout/return/{attempt_id}/done":    returnLimits,
	"POST /checkout/return/{attempt_id}/done":   returnLimits,
	"POST /checkout/mandate/{mandate_id}/start": {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}}, {By: "mandate_id", Limit: RateLimit{Rate: 10.0 / 3600, Burst: 10}}},
	"GET /checkout/mandate/{mandate_id}/done":   mandateReturnLimits,
	"POST /checkout/mandate/{mandate_id}/done":  mandateReturnLimits,
	// A payment page: like a link, an order opens a session. A popular page has many buyers at once.
	"GET /page/{slug}":  {{By: "ip", Limit: RateLimit{Rate: 5, Burst: 60}}},
	"POST /page/{slug}": {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}}, {By: "slug", Limit: RateLimit{Rate: 20, Burst: 400}}},
	// The hosted form post starts a payment.
	"POST /checkout/{cs_id}/pay": {{By: "ip", Limit: RateLimit{Rate: 1, Burst: 20}}},
	"GET /pay/{token}":           {{By: "ip", Limit: RateLimit{Rate: 5, Burst: 60}}},
	// One visit takes up to three requests: the secret moves from the link to a cookie first
	// (internal/checkout/access.go).
	"GET /checkout/{cs_id}":                       {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"GET /checkout/pay/{payment_id}":              {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"GET /checkout/pay/{payment_id}/status":       {{By: "ip", Limit: RateLimit{Rate: 10, Burst: 100}}},
	"GET /checkout/receipt/{payment_id}":          {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"GET /checkout/invoice/{invoice_id}":          {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"POST /checkout/invoice/{invoice_id}/details": {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}}, {By: "invoice_id", Limit: RateLimit{Rate: 6.0 / 3600, Burst: 6}}},
	"GET /checkout/subscription/{sub_id}":         {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	// The customer portal: page loads like the other pages; removing a saved method writes and
	// may call the provider.
	"GET /portal/{cps_id}": {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"POST /portal/{cps_id}/methods/{pmt_id}/remove": {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}},
		{By: "cps_id", Limit: RateLimit{Rate: 10.0 / 3600, Burst: 10}}},
	// A change of details writes, audits and sends a webhook: a few per link and hour.
	"POST /portal/{cps_id}/details": {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}},
		{By: "cps_id", Limit: RateLimit{Rate: 10.0 / 3600, Burst: 10}}},
	// Every change sends an event and can send an e-mail.
	"POST /checkout/subscription/{sub_id}/{action}":    {{By: "ip", Limit: RateLimit{Rate: 10.0 / 60, Burst: 20}}, {By: "sub_id", Limit: RateLimit{Rate: 6.0 / 3600, Burst: 6}}},
	"GET /checkout/mandate/{mandate_id}":               {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"GET /checkout/mandate/{mandate_id}/status":        {{By: "ip", Limit: RateLimit{Rate: 10, Burst: 100}}},
	"GET /checkout/{cs_id}/provider/open":              {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"GET /checkout/pay/{payment_id}/provider/open":     {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
	"GET /checkout/mandate/{mandate_id}/provider/open": {{By: "ip", Limit: RateLimit{Rate: 15, Burst: 180}}},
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
	// Login, invitation acceptance and logout set or clear the session cookie without a CSRF
	// token, so they refuse cross-site requests (and non-JSON bodies, like every /v1 route).
	m[normalizePattern("POST /v1/auth/login")] = RoutePolicy{Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true, SameOrigin: true}
	for _, p := range []string{"POST /v1/auth/passkey/options", "POST /v1/auth/passkey/login"} {
		m[normalizePattern(p)] = RoutePolicy{Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true, SameOrigin: true}
	}
	m[normalizePattern("POST /v1/auth/invitations/accept")] = RoutePolicy{Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true, SameOrigin: true}
	// Password reset works without a session; like sign-in it refuses cross-site requests.
	for _, p := range []string{"POST /v1/auth/password/forgot", "POST /v1/auth/password/reset"} {
		m[normalizePattern(p)] = RoutePolicy{Auth: AuthNone, Idempotency: IdemNone, NoRateLimit: true, SameOrigin: true}
	}
	m[normalizePattern("POST /v1/auth/logout")] = RoutePolicy{Auth: AuthOptional, Idempotency: IdemNone, NoRateLimit: true, SameOrigin: true}
	for _, p := range []string{"GET /v1/auth/session", "POST /v1/auth/reauth", "POST /v1/auth/password",
		"POST /v1/auth/mfa/setup", "POST /v1/auth/mfa/enable", "GET /v1/auth/sessions", "DELETE /v1/auth/sessions/{id}",
		"GET /v1/auth/mfa", "POST /v1/auth/mfa/disable", "POST /v1/auth/mfa/recovery-codes", "POST /v1/auth/webauthn/register/options",
		"POST /v1/auth/webauthn/register", "DELETE /v1/auth/webauthn/credentials/{id}"} {
		m[normalizePattern(p)] = RoutePolicy{Auth: AuthSession, Idempotency: IdemNone, NoRateLimit: true}
	}
	// Provider webhooks: public, provider-authored bodies with their own 1 MiB limit.
	// The per-connection bucket bounds the storage and jobs a replayed or flooded webhook URL can
	// cause; it is far above any provider's delivery rate, including retry bursts after an outage
	// (a refused delivery is retried by the provider).
	m[normalizePattern("POST /hooks/{provider_code}/{connection_id}")] = RoutePolicy{Auth: AuthNone, BodyLimit: -1, SkipPAN: true,
		Public: []PublicLimit{{By: "connection_id", Limit: RateLimit{Rate: 100, Burst: 1000}}}}
	// Providers that return the customer with a form post: the body is not read.
	m[normalizePattern("POST /checkout/return/{attempt_id}/done")] = RoutePolicy{Auth: AuthNone, BodyLimit: -1, SkipPAN: true}
	m[normalizePattern("POST /checkout/mandate/{mandate_id}/done")] = RoutePolicy{Auth: AuthNone, BodyLimit: -1, SkipPAN: true}
	// A payment page's form looks for card numbers itself, so that the customer reads why on the page
	// (internal/checkout/pageform.go).
	m[normalizePattern("POST /page/{slug}")] = RoutePolicy{Auth: AuthNone, SkipPAN: true}
	for p, lims := range publicLimits {
		pol := m[normalizePattern(p)]
		pol.Public = lims
		m[normalizePattern(p)] = pol
	}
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
