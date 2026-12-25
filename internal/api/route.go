package api

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
)

// route wraps a handler with the per-route middleware of its policy. Order matters:
// CORS headers first (so even errors are readable cross-origin), then authentication (cheap
// rejection before reading the body), version, rate limit, body limit and card-number
// detection, and finally idempotency, which needs the authenticated scope and the body.
func (s *Server) route(pattern string, pol RoutePolicy, h http.Handler) http.Handler {
	_, path := splitPattern(pattern)
	api := strings.HasPrefix(path, "/v1/")
	limitKey := normalizePattern(pattern)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := stateOf(r.Context())
		if st == nil { // handler used without the global middleware (tests)
			st = &reqState{start: s.cfg.Now()}
		}
		st.route = pattern
		st.objectID = firstPathValue(r, pattern)
		if pol.CORS {
			setCORSHeaders(w)
		}
		if pol.SameOrigin && s.crossSite(r) {
			httpx.Error(w, r, apierr.New("permission_denied", "cross-site requests are not accepted on this endpoint"))
			return
		}

		// Security notices name the browser and address a change came from.
		client := auth.Client{IP: httpx.ClientIP(r).String(), UserAgent: truncate(r.UserAgent(), 512)}
		if c, err := r.Cookie(s.deviceCookieName(r)); err == nil {
			client.Device = c.Value
		}
		r = r.WithContext(auth.WithClient(r.Context(), client))
		// An address that keeps sending refused credentials is turned away before they are looked
		// up: each lookup costs a database query.
		block, presented := "", pol.Auth != AuthNone && s.presentsCredential(r, pol)
		var cred [16]byte
		if presented {
			block, cred = clientBlock(r), s.credentialID(r, pol)
			if !s.accepted.known(cred) { // one that authenticated lately is never turned away here
				if err := s.authFailureGate(w, block); err != nil {
					httpx.Error(w, r, err)
					return
				}
			}
		}
		p, err := s.authenticate(r, pol)
		if presented && err == nil && p != nil {
			s.accepted.add(cred)
		}
		if presented && block != "" && (refusedCredential(err) || (err == nil && p == nil && pol.Auth == AuthOptional)) {
			s.authFailures.take(block, s.cfg.RateLimits.AuthFailure)
		}
		if err == nil {
			err = sessionGate(p, pattern)
		}
		if err != nil {
			httpx.Error(w, r, err)
			return
		}
		if p != nil {
			st.principal = p
			r = r.WithContext(httpx.WithPrincipal(r.Context(), p))
		}

		if api {
			v, err := s.resolveVersion(r, p)
			if err != nil {
				httpx.Error(w, r, err)
				return
			}
			st.version = v
			w.Header().Set(HeaderVersion, v)
			if p != nil && p.TenantID != "" && s.cfg.Tenants != nil {
				if t, err := s.cfg.Tenants.Get(r.Context(), p.TenantID); err == nil {
					r = r.WithContext(httpx.WithExposeProviderCodes(r.Context(), t.Settings.ExposeCodes(sdk.Environment(p.Environment))))
				}
			}
		}

		if !pol.NoRateLimit && !s.cfg.RateLimits.Disabled && p != nil && p.TenantID != "" {
			if err := s.rateLimit(w, r, p); err != nil {
				httpx.Error(w, r, err)
				return
			}
		}
		if len(pol.Public) > 0 && !s.cfg.RateLimits.Disabled && (p == nil || p.TenantID == "") {
			if err := s.publicLimit(w, r, limitKey, pol.Public); err != nil {
				httpx.Error(w, r, err)
				return
			}
		}

		setBodyDeadline(w, r, pol)
		body, err := s.readBody(w, r, pol, api)
		if err != nil {
			httpx.Error(w, r, err)
			return
		}

		if mode := pol.Idempotency; mode != IdemNone && p != nil && p.TenantID != "" && isMutating(r.Method) {
			s.idempotent(w, r, st, p, mode, body, h)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func isMutating(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// firstPathValue returns the value of the pattern's first wildcard (the object id for
// request logs).
func firstPathValue(r *http.Request, pattern string) string {
	i := strings.Index(pattern, "{")
	if i < 0 {
		return ""
	}
	j := strings.Index(pattern[i:], "}")
	if j < 0 {
		return ""
	}
	name := strings.TrimSuffix(strings.TrimSuffix(pattern[i+1:i+j], "..."), "$")
	if name == "" {
		return ""
	}
	return r.PathValue(name)
}

// resolveVersion validates PayMesh-Version; without the header the tenant's pinned version
// applies (04 §4.1.1).
func (s *Server) resolveVersion(r *http.Request, p *auth.Principal) (string, error) {
	if v := strings.TrimSpace(r.Header.Get(HeaderVersion)); v != "" {
		if !s.versions[v] {
			return "", apierr.Param("invalid_request", HeaderVersion, "unsupported %s %q (supported: %s)", HeaderVersion, v,
				strings.Join(s.cfg.APIVersions, ", "))
		}
		return v, nil
	}
	if p != nil && p.TenantID != "" && s.cfg.Tenants != nil {
		if t, err := s.cfg.Tenants.Get(r.Context(), p.TenantID); err == nil && s.versions[t.APIVersion] {
			return t.APIVersion, nil
		}
	}
	return s.latest, nil
}

// Request body read deadlines (http.Server sets only ReadHeaderTimeout, so the SSE stream and
// long polls are not cut off). A client that trickles its body is disconnected instead of
// holding a connection and a goroutine indefinitely; a reverse proxy that streams bodies (Caddy
// does) does not protect against that.
var (
	bodyReadTimeout = 30 * time.Second
	// streamedBodyReadTimeout covers bodies a handler streams itself: file uploads (up to the
	// upload limit over a slow link) and provider webhooks.
	streamedBodyReadTimeout = 2 * time.Minute
)

// setBodyDeadline bounds the time to read the request body. It uses the wall clock (not
// Config.Now, which tests may fix in the past), and is ignored by writers without a connection
// (httptest).
func setBodyDeadline(w http.ResponseWriter, r *http.Request, pol RoutePolicy) {
	if r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return
	}
	d := bodyReadTimeout
	if pol.BodyLimit < 0 {
		d = streamedBodyReadTimeout
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(d))
}

// readBody enforces the body limit, buffers the body (for the idempotency hash and replay-safe
// handler reads) and rejects card numbers (REQ-PCI-001). API (/v1/) bodies must be JSON: a
// non-empty body with another declared media type is refused with 415, so no handler parses a
// body the card-number scan treated as something else (the handlers decode JSON whatever the
// header says), and a cross-site form (text/plain, urlencoded, multipart) cannot reach a JSON
// endpoint. Routes with their own limit (BodyLimit -1: uploads, provider webhooks) are not
// buffered here; multipart bodies elsewhere are size-limited and streamed.
func (s *Server) readBody(w http.ResponseWriter, r *http.Request, pol RoutePolicy, api bool) ([]byte, error) {
	if pol.BodyLimit < 0 || r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil, nil
	}
	if r.ContentLength > pol.BodyLimit {
		return nil, apierr.New("payload_too_large", "request body exceeds %d bytes", pol.BodyLimit)
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/") && !api {
		r.Body = http.MaxBytesReader(w, r.Body, pol.BodyLimit)
		return nil, nil
	}
	body, err := httpx.ReadBody(w, r, pol.BodyLimit)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	if api && r.Header.Get("Content-Type") != "" && !isJSONMediaType(ct) && len(bytes.TrimSpace(body)) > 0 {
		return nil, apierr.New("unsupported_media_type", "request bodies must be JSON: send Content-Type: application/json")
	}
	if !pol.SkipPAN {
		if field, found := FindPAN(ct, body); found {
			httpx.Logger(r.Context()).Warn("card data rejected", "path", r.URL.Path, "field", field)
			// REQ-PCI-001: rejected as invalid_request (04 §4.12), param names the field.
			e := apierr.New("invalid_request", "card numbers must not be sent to PayMesh; use provider-hosted fields or a saved pmt_ token")
			if field != "" {
				e.Param = field
			}
			return nil, e
		}
	}
	return body, nil
}

// isJSONMediaType reports application/json and the +json structured syntax suffix.
func isJSONMediaType(ct string) bool {
	return ct == "application/json" || strings.HasSuffix(ct, "+json")
}

// crossSite reports a browser request made by another site, for the routes that set or clear
// the session cookie without a CSRF token. Sec-Fetch-Site, sent by every current browser, decides
// when present: only same-origin and user-initiated ("none") requests pass, so a vite dev proxy
// (same origin to the browser, another Host to the server) works. Without it, an Origin that is
// not this server is cross-site. "Origin: null" (sent for same-origin posts from no-referrer
// pages, which the dashboard is) and a missing Origin (non-browser clients, which carry no
// victim cookies) pass; the JSON-only body rule still keeps cross-site forms out.
func (s *Server) crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return false
	case "same-site", "cross-site":
		return true
	}
	o := r.Header.Get("Origin")
	return o != "" && o != "null" && !s.sameOrigin(r)
}

// CORS for the checkout.js browser routes (IMPLEMENTATION_NOTES §9): any origin, no
// credentials.
const corsAllowHeaders = "Authorization, Content-Type, Idempotency-Key, PayMesh-Client-Secret, PayMesh-Client, PayMesh-Version"

func setCORSHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "PayMesh-Request-Id, PayMesh-Idempotent-Replayed, RateLimit-Limit, RateLimit-Remaining, RateLimit-Reset, Retry-After")
	h.Add("Vary", "Origin")
}

func (s *Server) preflight(w http.ResponseWriter, r *http.Request) {
	if st := stateOf(r.Context()); st != nil {
		st.route = "OPTIONS (cors-preflight)" // bounded metric label
	}
	setCORSHeaders(w)
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}
