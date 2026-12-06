package checkout

import (
	"net/http"
	"strings"
)

// CORS for the browser-facing checkout API (IMPLEMENTATION_NOTES §9): any origin, methods
// GET/POST, the headers checkout.js sends, no credentials. Every other API route sends no CORS
// headers. PayMesh-Request-Id is exposed so checkout.js can report it in errors.
const (
	corsAllowMethods  = "GET, POST, OPTIONS"
	corsAllowHeaders  = "Authorization, Content-Type, Idempotency-Key, PayMesh-Client-Secret, PayMesh-Client, PayMesh-Version"
	corsExposeHeaders = "PayMesh-Request-Id"
	corsMaxAge        = "600"
)

// publicAPISuffixes are the last path segments of the client-secret routes under
// /v1/checkout/sessions/{id}/.
var publicAPISuffixes = []string{"public", "pay", "otp"}

// IsPublicAPIPath reports whether path is one of the browser-facing checkout endpoints
// (/v1/checkout/sessions/{id}/public|pay|otp). The API middleware uses it to accept client
// secret authentication, to let CORS preflights through unauthenticated and to wrap its own
// error responses with CORS headers.
func IsPublicAPIPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/checkout/sessions/")
	if !ok {
		return false
	}
	id, suffix, ok := strings.Cut(rest, "/")
	if !ok || id == "" || strings.Contains(suffix, "/") {
		return false
	}
	for _, s := range publicAPISuffixes {
		if suffix == s {
			return true
		}
	}
	return false
}

// SetCORSHeaders adds the checkout CORS response headers.
func SetCORSHeaders(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", corsAllowMethods)
	h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
	h.Set("Access-Control-Expose-Headers", corsExposeHeaders)
	h.Set("Access-Control-Max-Age", corsMaxAge)
}

// CORS wraps h for the public checkout endpoints: it sets the CORS headers on every response to
// a public path and answers preflight requests (OPTIONS with Access-Control-Request-Method)
// with 204 without calling h. Other paths pass through untouched, so the API server may wrap
// its whole middleware chain with it.
func CORS(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !IsPublicAPIPath(r.URL.Path) {
			h.ServeHTTP(w, r)
			return
		}
		SetCORSHeaders(w.Header())
		if r.Method == http.MethodOptions {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}
