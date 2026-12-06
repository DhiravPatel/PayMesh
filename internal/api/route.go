package api

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"strings"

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

		p, err := s.authenticate(r, pol)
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

		body, err := s.readBody(w, r, pol)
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

// readBody enforces the body limit, buffers JSON-like bodies (for the idempotency hash and
// replay-safe handler reads) and rejects card numbers (REQ-PCI-001). Multipart uploads are
// size-limited but streamed and not scanned.
func (s *Server) readBody(w http.ResponseWriter, r *http.Request, pol RoutePolicy) ([]byte, error) {
	if pol.BodyLimit < 0 || r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil, nil
	}
	if r.ContentLength > pol.BodyLimit {
		return nil, apierr.New("payload_too_large", "request body exceeds %d bytes", pol.BodyLimit)
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/") {
		r.Body = http.MaxBytesReader(w, r.Body, pol.BodyLimit)
		return nil, nil
	}
	body, err := httpx.ReadBody(w, r, pol.BodyLimit)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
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
