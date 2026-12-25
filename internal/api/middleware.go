package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Header names (04 §4.1).
const (
	HeaderRequestID       = "PayMesh-Request-Id"
	HeaderClientRequestID = "PayMesh-Client-Request-Id"
	HeaderVersion         = "PayMesh-Version"
	HeaderTenant          = "PayMesh-Tenant"
	HeaderEnvironment     = "PayMesh-Environment"
	HeaderReplayed        = "PayMesh-Idempotent-Replayed"
	HeaderIdempotencyKey  = "Idempotency-Key"
	HeaderClientSecret    = "PayMesh-Client-Secret" //nolint:gosec // G101: a header name, not a credential
	HeaderSandboxScenario = "PayMesh-Sandbox-Scenario"
	HeaderCSRF            = "X-CSRF-Token"
)

type stateKey struct{}

// reqState is the mutable per-request record shared by the global and per-route middleware
// (the route wrapper fills in what is only known after routing and authentication).
type reqState struct {
	id        string
	start     time.Time
	ip        netip.Addr
	route     string // matched pattern
	objectID  string
	principal *auth.Principal
	idemKey   string
	replayed  bool
	version   string
	// caller is who the credential belongs to, also when the request was then refused and
	// principal is not set; denial says why (denials.go).
	caller *auth.Principal
	denial string
}

func stateOf(ctx context.Context) *reqState {
	st, _ := ctx.Value(stateKey{}).(*reqState)
	return st
}

// APIVersion returns the effective PayMesh-Version of the request (header or the tenant's
// pinned version); empty outside /v1.
func APIVersion(ctx context.Context) string {
	if st := stateOf(ctx); st != nil {
		return st.version
	}
	return ""
}

// IdempotencyKey returns the request's Idempotency-Key once it was claimed by the
// idempotency middleware (handlers pass it to engines so the created resource is attached).
func IdempotencyKey(ctx context.Context) string {
	if st := stateOf(ctx); st != nil {
		return st.idemKey
	}
	return ""
}

// logPath leaves the token out of /pay/ links: whoever has it can open them.
func logPath(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/pay/") {
		return "/pay/***"
	}
	return r.URL.Path
}

// recoverer turns panics into a 500 envelope (when nothing was written yet) and logs the stack.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			httpx.Logger(r.Context()).Error("panic serving request", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			if sw, ok := w.(*statusWriter); ok && sw.wrote {
				return // headers already sent; the connection is closed by net/http
			}
			httpx.Error(w, r, apierr.Internal(fmt.Errorf("panic: %v", v)))
		}()
		next.ServeHTTP(w, r)
	})
}

// warnUntrustedProxy logs once when a proxy on a private or loopback address forwards requests
// (X-Forwarded-For) but PAYMESH_TRUSTED_PROXIES does not name it: every client then seems to be
// that proxy, and the per-address rate limits of the public pages become one shared bucket.
func (s *Server) warnUntrustedProxy(r *http.Request, ip netip.Addr) {
	if len(s.cfg.TrustedProxies) > 0 || !ip.IsValid() || !(ip.IsPrivate() || ip.IsLoopback()) ||
		r.Header.Get("X-Forwarded-For") == "" || s.proxyWarned.Swap(true) {
		return
	}
	s.log.Warn("requests come through a proxy that PAYMESH_TRUSTED_PROXIES does not name: every client seems to be the proxy, so per-address rate limits are shared by all clients; set PAYMESH_TRUSTED_PROXIES to the proxy's CIDRs",
		"proxy", ip.String())
}

var clientRequestIDRe = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)

// requestContext assigns the request id, resolves the client IP and installs the request
// logger and state.
func (s *Server) requestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &reqState{id: ids.New(ids.Request), start: s.cfg.Now()}
		st.ip = clientIP(r, s.cfg.TrustedProxies)
		s.warnUntrustedProxy(r, st.ip)
		w.Header().Set(HeaderRequestID, st.id)
		if c := r.Header.Get("X-Request-Id"); c != "" && clientRequestIDRe.MatchString(c) {
			w.Header().Set(HeaderClientRequestID, c)
		}
		ctx := context.WithValue(r.Context(), stateKey{}, st)
		ctx = httpx.WithRequestID(ctx, st.id)
		ctx = httpx.WithClientIP(ctx, st.ip)
		log := s.log.With("request_id", st.id)
		if tracing.Enabled() && !untracedPath(r.URL.Path) {
			// http.server span (15 §15.1.3), continuing an incoming W3C traceparent. observe
			// adds the route pattern and status before it ends.
			var span *tracing.Span
			ctx, span = tracing.StartWith(ctx, "http.server",
				tracing.Options{Kind: tracing.KindServer, Parent: tracing.Extract(r.Header.Get("traceparent"))},
				tracing.String(tracing.AttrHTTPMethod, r.Method), tracing.String(tracing.AttrRequestID, st.id))
			defer span.End()
			log = log.With("trace_id", span.Context().TraceID.String())
		}
		ctx = httpx.WithLogger(ctx, log)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// untracedPath reports the probe and scrape endpoints, which get no spans.
func untracedPath(p string) bool { return strings.HasPrefix(p, "/health/") || p == "/metrics" }

// clientIP returns the client address: RemoteAddr, or — when the peer is a trusted proxy —
// the right-most X-Forwarded-For entry that is not itself a trusted proxy.
func clientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	peer = peer.Unmap().WithZone("") // PostgreSQL's inet has no zones
	if !isTrusted(peer, trusted) {
		return peer
	}
	xff := r.Header.Values("X-Forwarded-For")
	var hops []string
	for _, h := range xff {
		for _, p := range strings.Split(h, ",") {
			if p = strings.TrimSpace(p); p != "" {
				hops = append(hops, p)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(hops[i])
		if err != nil {
			return peer // malformed chain: do not trust anything to the left
		}
		a = a.Unmap().WithZone("")
		if !isTrusted(a, trusted) {
			return a
		}
		peer = a
	}
	return peer
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// isHTTPS reports whether the client connection is TLS (directly or at a trusted proxy).
func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		if a, err := netip.ParseAddr(host); err == nil && isTrusted(a.Unmap().WithZone(""), s.cfg.TrustedProxies) {
			return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
		}
	}
	return false
}

// Content security policies. API responses are data, never documents; the dashboard has no
// inline scripts (09 §9.5 REQ-SEC-003). Handlers that render their own pages (hosted
// checkout, simulator pages) set their own policy, which takes precedence.
const (
	cspAPI       = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
	cspDashboard = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		"font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
)

// securityHeaders sets transport and content security headers. CSP and X-Frame-Options are
// defaults: they are applied at WriteHeader time only when the handler did not set its own.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		// Hosted pages carry client secrets in their URLs: never leak them in Referer.
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if s.isHTTPS(r) || strings.HasPrefix(s.cfg.BaseURL, "https://") {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		csp := cspAPI
		if strings.HasPrefix(r.URL.Path, "/dashboard") {
			csp = cspDashboard
		}
		next.ServeHTTP(&headerDefaults{ResponseWriter: w, csp: csp}, r)
	})
}

// headerDefaults applies default headers at the first write unless the handler set them.
type headerDefaults struct {
	http.ResponseWriter
	csp  string
	done bool
}

func (d *headerDefaults) apply() {
	if d.done {
		return
	}
	d.done = true
	h := d.Header()
	if h.Get("Content-Security-Policy") == "" {
		h.Set("Content-Security-Policy", d.csp)
		if h.Get("X-Frame-Options") == "" {
			h.Set("X-Frame-Options", "DENY")
		}
	}
}

func (d *headerDefaults) WriteHeader(code int) { d.apply(); d.ResponseWriter.WriteHeader(code) }
func (d *headerDefaults) Write(p []byte) (int, error) {
	d.apply()
	return d.ResponseWriter.Write(p)
}
func (d *headerDefaults) Flush() {
	d.apply()
	if f, ok := d.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (d *headerDefaults) Unwrap() http.ResponseWriter { return d.ResponseWriter }

// statusWriter records the status, size and the beginning of the body of a response.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
	head   []byte // first bytes of the body (object id / error code sniffing; never logged)
}

const sniffLen = 512

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	if len(w.head) < sniffLen {
		n := min(sniffLen-len(w.head), len(p))
		w.head = append(w.head, p[:n]...)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ReadFrom keeps sendfile for static files.
func (w *statusWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	n, err := io.Copy(writerOnly{w.ResponseWriter}, r)
	w.bytes += n
	return n, err
}

type writerOnly struct{ io.Writer }

// Hijack supports protocol upgrades through the wrapper.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijacking not supported")
}

var (
	sniffIDRe   = regexp.MustCompile(`^\s*\{\s*"id"\s*:\s*"([A-Za-z0-9_]{1,80})"`)
	sniffCodeRe = regexp.MustCompile(`"code"\s*:\s*"([a-z0-9_]{1,64})"`)
)

// observe records the access log line, HTTP metrics and the request-log row. Bodies are never
// logged (15 §15.1.1); query strings are omitted because hosted pages carry client secrets.
func (s *Server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		st := stateOf(r.Context())
		if st == nil {
			return
		}
		status := sw.status
		if !sw.wrote {
			status = http.StatusOK
		}
		dur := s.cfg.Now().Sub(st.start)
		route := "unmatched"
		if st.route != "" {
			_, route = splitPattern(st.route)
		}
		s.httpm.Requests.With(route, metrics.MethodLabel(r.Method), metrics.StatusClass(status)).Inc()
		s.httpm.Duration.With(route).Observe(dur.Seconds())

		var errCode string
		if status >= 400 {
			if m := sniffCodeRe.FindSubmatch(sw.head); m != nil {
				errCode = string(m[1])
			}
		}
		attrs := []any{"method", r.Method, "path", logPath(r), "route", route, "status", status,
			"duration_ms", float64(dur.Microseconds()) / 1000, "bytes", sw.bytes, "ip", st.ip.String()}
		if p := st.principal; p != nil {
			attrs = append(attrs, "tenant_id", p.TenantID, "environment", p.Environment, "actor_type", p.ActorType())
		}
		if errCode != "" {
			attrs = append(attrs, "error_code", errCode)
		}
		if st.replayed {
			attrs = append(attrs, "idempotent_replayed", true)
		}
		if span := tracing.SpanFromContext(r.Context()); span != nil {
			span.SetAttr(tracing.String(tracing.AttrHTTPRoute, route), tracing.Int(tracing.AttrHTTPStatusCode, status))
			if p := st.principal; p != nil {
				span.SetAttr(tracing.String(tracing.AttrTenantID, p.TenantID), tracing.String(tracing.AttrEnvironment, p.Environment))
			}
			if errCode != "" {
				span.SetAttr(tracing.String(tracing.AttrErrorCode, errCode))
			}
			if st.replayed {
				span.SetAttr(tracing.Bool(tracing.AttrIdempotentReplayed, true))
			}
			if status >= 500 {
				span.Fail(strconv.Itoa(status))
			}
		}
		log := httpx.Logger(r.Context())
		switch status {
		case http.StatusForbidden:
			s.accessDenied(log, st, errCode)
		case http.StatusMethodNotAllowed:
			s.sec.methods.With(metrics.MethodLabel(r.Method)).Inc()
		}
		switch {
		case status >= 500:
			log.Warn("http request", attrs...)
		case strings.HasPrefix(r.URL.Path, "/health/") || r.URL.Path == "/metrics":
			log.Debug("http request", attrs...)
		default:
			log.Info("http request", attrs...)
		}

		if s.reqlog != nil && st.principal != nil && st.principal.TenantID != "" && strings.HasPrefix(r.URL.Path, "/v1/") {
			obj := st.objectID
			if obj == "" && status < 300 && r.Method == http.MethodPost {
				if m := sniffIDRe.FindSubmatch(sw.head); m != nil {
					obj = string(m[1])
				}
			}
			p := st.principal
			row := requestLogRow{ID: st.id, TenantID: p.TenantID, Environment: p.Environment, Method: r.Method,
				Path: truncate(r.URL.Path, 512), Status: status, DurationMS: float64(dur.Microseconds()) / 1000,
				IP: st.ip, IdempotencyKey: truncate(st.idemKey, 255), ErrorCode: errCode, ObjectID: truncate(obj, 80),
				CreatedAt: st.start}
			if p.Kind == auth.KindAPIKey {
				row.APIKeyID = p.KeyID
			}
			if p.Kind == auth.KindUser {
				row.UserID = p.UserID
			}
			s.reqlog.enqueue(row)
		}
	})
}

func truncate(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "") // PostgreSQL stores nothing else
}
