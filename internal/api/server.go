// Package api is the HTTP layer of PayMesh: one standard-library ServeMux carrying the merchant
// API (/v1), the administration API (/v1/admin), dashboard authentication (/v1/auth), hosted
// and simulator pages, health, metrics, the dashboard SPA and checkout.js.
//
// Cross-cutting behaviour runs in two layers:
//
//   - Global middleware (every request): panic recovery, request id, client IP (trusted
//     proxies), security headers, access log, request-log rows and HTTP metrics.
//   - Per-route middleware, attached when a pattern is registered and driven by a RoutePolicy:
//     CORS, authentication (API keys, dashboard sessions with CSRF, checkout client secrets),
//     environment/tenant context, API version, rate limits, body limit and card-number
//     detection, Idempotency-Key handling.
//
// Feature packages (webhooks, connections, checkout, reconciliation, ...) implement Module and
// register their handlers on the httpx.Mux they are given; they never see the raw ServeMux, so
// every route they add gets the same policy treatment without importing this package.
package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/ratelimit"
	"github.com/paymesh/paymesh/internal/tenant"
	"github.com/paymesh/paymesh/migrations"
	"github.com/paymesh/paymesh/web"
)

// Module is implemented by feature packages that contribute routes.
type Module interface {
	Routes(m httpx.Mux)
}

// RefundMaker is a module that makes refunds for a request. The server gives it the controls of
// POST /v1/refunds (RefundControls), so its refunds count toward the same limits.
type RefundMaker interface {
	SetRefundControls(func(r *http.Request, rp *payments.RefundParams) error)
}

// IdempotencyStore is the idempotency record store (*idempotency.Store in production).
type IdempotencyStore interface {
	Begin(ctx context.Context, sc db.Scope, key, method, path string, hash []byte, callers ...string) (idempotency.Result, error)
	Complete(ctx context.Context, sc db.Scope, key string, status int, body []byte, resourceID string) error
	Release(ctx context.Context, sc db.Scope, key string) error
	Unlock(ctx context.Context, sc db.Scope, key string) error
}

// ClientSecretAuthenticator authenticates a checkout session client secret (provided by the
// checkout module). It returns a principal of kind auth.KindCheckout scoped to the session's
// tenant and environment.
type ClientSecretAuthenticator func(ctx context.Context, sessionID, secret string) (*auth.Principal, error)

// ResumeResolver renders the current state of a resource created by an earlier request whose
// idempotency record was left in progress (crash or 5xx after a side effect). final reports
// that the outcome is known, so the response may be stored as the key's result.
type ResumeResolver func(ctx context.Context, sc db.Scope, id string) (obj any, final bool, err error)

// RateLimit is a token bucket: Rate tokens per second, Burst capacity.
type RateLimit struct {
	Rate  float64
	Burst int
}

// RateLimits configures the per-tenant, per-environment API limits (04 §4.1.5).
type RateLimits struct {
	// Write applies to non-GET requests: default 100 req/s, burst 200.
	Write RateLimit
	// Read applies to GET/HEAD: default 200 req/s, burst 400.
	Read RateLimit
	// Login is per client IP on /v1/auth/login and invitation acceptance: default 10/min,
	// burst 10 (brute-force protection, 09 §9.5; the account lockout in internal/auth is the
	// second layer).
	Login RateLimit
	// LoginNetwork is per client network (IPv4 /24, IPv6 /48) on the same routes as the per-IP
	// Login bucket: default 60/min, burst 100.
	LoginNetwork RateLimit
	// AuthFailure is per client IP (IPv6 /64) for requests whose credential (API key, session
	// cookie, checkout client secret) was refused: default 30/min, burst 30. Once it is spent the
	// address's credentials are refused before they are looked up. Always in process memory:
	// a shared-store round trip would cost the database what the bucket saves it.
	AuthFailure RateLimit
	// Disabled turns API rate limiting off (load tests). Login limiting stays on.
	Disabled bool
	// Store is where the buckets live (PAYMESH_RATE_LIMIT_STORE): RateLimitStoreMemory (default,
	// per process) or RateLimitStorePostgres (shared by every replica; requires DB). Both the API
	// and the login limits use it.
	Store string
}

// Config holds the server's dependencies. Only Logger-like fields have defaults; features whose
// dependency is nil are not registered (their routes answer 404).
type Config struct {
	DB          *db.DB
	Keys        *auth.Keys
	Users       *auth.Users
	Idempotency IdempotencyStore
	Payments    *payments.Engine
	// Customers defaults to Payments.Customers.
	Customers *customers.Store
	Tenants   *tenant.Cache
	// Sandbox enables /v1/admin/sandbox/* and the /sandbox/ simulator pages when
	// SandboxEnabled is also true (test environment only).
	Sandbox        *all.Sandbox
	SandboxEnabled bool
	// OnSandboxClockAdvance runs due work (expiry, late success, status checks) after the
	// sandbox clock moved (REQ-SBX-004). Optional.
	OnSandboxClockAdvance func(ctx context.Context, tenantID string, d time.Duration) error

	// AuthenticateClientSecret is provided by the checkout module.
	AuthenticateClientSecret ClientSecretAuthenticator
	// Modules register additional routes (webhooks, connections, checkout, ...).
	Modules []Module
	// RoutePolicies override or extend the built-in policies, keyed by pattern
	// ("POST /v1/admin/files"); wildcard names are irrelevant.
	RoutePolicies map[string]RoutePolicy
	// ResumeResolvers extend idempotent resume rendering, keyed by id prefix ("cs_").
	ResumeResolvers map[string]ResumeResolver

	Logger  *slog.Logger
	Metrics *metrics.Registry
	// MetricsToken, when set, protects /metrics with "Authorization: Bearer <token>".
	MetricsToken string

	// BaseURL is the public base URL (PAYMESH_PUBLIC_BASE_URL); https enables HSTS and is used
	// for same-origin checks of browser form posts.
	BaseURL        string
	TrustedProxies []netip.Prefix
	SecureCookies  bool
	RateLimits     RateLimits
	// APIVersions lists the supported dated versions; the last one is current.
	APIVersions []string
	// PageKey signs simulator page tokens. Derive it from the secret pepper so every replica
	// accepts every page; empty uses a random per-process key.
	PageKey []byte
	// PreviousPageKey is PageKey derived from the pepper being rotated away from
	// (PAYMESH_SECRET_PEPPER_PREVIOUS): simulator pages rendered before the rotation still
	// submit. Only PageKey signs. CSRF tokens and audit identifier hashes use PageKey alone.
	PreviousPageKey []byte

	// Health.
	Version string
	Mode    string
	// ReadyChecks are run by /health/ready and reported by /health/details. A "database"
	// check (ping) and a "migrations" check are added when DB is set; add "kek" for the
	// master-key probe.
	ReadyChecks map[string]func(ctx context.Context) error
	// HealthDetails contribute top-level fields to /health/details (webhook stats,
	// breakers_open, jobs_pending, outbox_lag_seconds, ...).
	HealthDetails map[string]func(ctx context.Context) (any, error)
	// PublicHealthDetails serves /health/details without authentication.
	PublicHealthDetails bool
	// AuthorizeHealthDetails decides which principals may read /health/details; default:
	// dashboard owner/admin or an unrestricted secret key.
	AuthorizeHealthDetails func(p *auth.Principal) bool
	// Migrations is the embedded migration set used by the readiness check (default
	// migrations.FS).
	Migrations fs.FS

	// Dashboard and Checkout are the embedded browser builds (default web.Dashboard() and
	// web.Checkout()).
	Dashboard fs.FS
	Checkout  fs.FS

	// RequestLogQueue bounds the asynchronous request_logs writer (default 4096 rows; rows
	// are dropped, and counted, when the queue is full). DisableRequestLogs turns it off.
	RequestLogQueue    int
	DisableRequestLogs bool

	// Now is the clock (tests).
	Now func() time.Time
}

// ApplyConfig copies the settings that come from the process configuration.
func (c *Config) ApplyConfig(pc *config.Config) {
	if pc.PublicBaseURL != nil {
		c.BaseURL = pc.BaseURL()
	}
	c.TrustedProxies = pc.TrustedProxies
	c.SecureCookies = pc.SessionSecureCookie
	c.SandboxEnabled = pc.SandboxEnabled
	c.Mode = pc.Mode
	c.RateLimits.Store = pc.RateLimitStore
	if w := pc.RateLimitWrite; w.RPS > 0 && w.Burst > 0 {
		c.RateLimits.Write = RateLimit{Rate: float64(w.RPS), Burst: w.Burst}
	}
	if r := pc.RateLimitRead; r.RPS > 0 && r.Burst > 0 {
		c.RateLimits.Read = RateLimit{Rate: float64(r.RPS), Burst: r.Burst}
	}
}

// CurrentAPIVersion is the newest dated API version.
const CurrentAPIVersion = "2026-12-01"

// Server is the HTTP server handler.
type Server struct {
	cfg Config
	log *slog.Logger
	// proxyWarned: the X-Forwarded-For warning of requestContext is logged once.
	proxyWarned   atomic.Bool
	mux           *http.ServeMux
	handler       http.Handler
	policies      map[string]RoutePolicy
	versions      map[string]bool
	latest        string
	pageKey       []byte
	prevPageKey   []byte
	httpm         metrics.HTTP
	limiter       *bucketLimiter
	loginLimiter  *bucketLimiter
	publicLimiter *bucketLimiter
	authFailures  *rateLimiter // memory only (RateLimits.AuthFailure)
	accepted      *acceptedCredentials
	reqlog        *requestLogWriter
	sec           securityMetrics
	denials       *denialLog // nil without a database
	mig           migCache

	mu       sync.Mutex
	regErrs  []string
	options  map[string]bool // CORS preflight routes already registered
	patterns []string
}

// New builds the server and registers every route (built-in and modules).
func New(cfg Config) (*Server, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Metrics == nil {
		cfg.Metrics = metrics.Default
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Customers == nil && cfg.Payments != nil {
		cfg.Customers = cfg.Payments.Customers
	}
	if cfg.Tenants == nil && cfg.Payments != nil {
		cfg.Tenants = cfg.Payments.Tenants
	}
	if cfg.Tenants == nil && cfg.DB != nil {
		cfg.Tenants = &tenant.Cache{DB: cfg.DB, TTL: 10 * time.Second}
	}
	if len(cfg.APIVersions) == 0 {
		cfg.APIVersions = []string{CurrentAPIVersion}
	}
	if cfg.Migrations == nil {
		cfg.Migrations = migrations.FS
	}
	if cfg.Dashboard == nil {
		cfg.Dashboard = web.Dashboard()
	}
	if cfg.Checkout == nil {
		cfg.Checkout = web.Checkout()
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	rl := cfg.RateLimits
	if rl.Write.Rate <= 0 {
		rl.Write = RateLimit{Rate: 100, Burst: 200}
	}
	if rl.Read.Rate <= 0 {
		rl.Read = RateLimit{Rate: 200, Burst: 400}
	}
	if rl.Login.Rate <= 0 {
		rl.Login = RateLimit{Rate: 10.0 / 60, Burst: 10}
	}
	if rl.LoginNetwork.Rate <= 0 {
		rl.LoginNetwork = RateLimit{Rate: 1, Burst: 100}
	}
	if rl.AuthFailure.Rate <= 0 {
		rl.AuthFailure = RateLimit{Rate: 0.5, Burst: 30}
	}
	switch rl.Store {
	case "":
		rl.Store = RateLimitStoreMemory
	case RateLimitStoreMemory:
	case RateLimitStorePostgres:
		if cfg.DB == nil {
			return nil, errors.New("api: the postgres rate-limit store needs a database")
		}
	default:
		return nil, fmt.Errorf("api: unknown rate-limit store %q (memory or postgres)", rl.Store)
	}
	cfg.RateLimits = rl

	s := &Server{cfg: cfg, log: cfg.Logger.With("component", "api"), mux: http.NewServeMux(),
		policies: builtinPolicies(), versions: map[string]bool{}, options: map[string]bool{}}
	for _, v := range cfg.APIVersions {
		s.versions[v] = true
	}
	s.latest = cfg.APIVersions[len(cfg.APIVersions)-1]
	for p, pol := range cfg.RoutePolicies {
		s.policies[normalizePattern(p)] = pol
	}
	s.pageKey, s.prevPageKey = cfg.PageKey, cfg.PreviousPageKey
	if len(s.pageKey) == 0 {
		s.pageKey = make([]byte, 32)
		if _, err := rand.Read(s.pageKey); err != nil {
			return nil, fmt.Errorf("api: page key: %w", err)
		}
	}
	s.httpm = metrics.NewHTTP(cfg.Metrics)
	s.sec = newSecurityMetrics(cfg.Metrics)
	var shared *ratelimit.Store
	if rl.Store == RateLimitStorePostgres {
		shared = ratelimit.New(ratelimit.Config{DB: cfg.DB, Logger: cfg.Logger, Metrics: cfg.Metrics})
	}
	s.limiter = newBucketLimiter("api", cfg.Now, shared)
	s.loginLimiter = newBucketLimiter("login", cfg.Now, shared)
	s.publicLimiter = newBucketLimiter("public", cfg.Now, shared)
	s.authFailures = newRateLimiter(cfg.Now)
	s.accepted = newAcceptedCredentials(cfg.Now)
	if cfg.DB != nil {
		s.denials = newDenialLog(cfg.DB, s.log)
		pool := cfg.DB.Pool
		cfg.Metrics.NewGaugeFunc(metrics.DBPoolInUse, "Database connections currently acquired from the pool.",
			func() float64 { return float64(pool.Stat().AcquiredConns()) })
		if !cfg.DisableRequestLogs {
			s.reqlog = newRequestLogWriter(cfg.DB, cfg.RequestLogQueue, s.log,
				cfg.Metrics.NewCounter("paymesh_request_logs_dropped_total", "Request log rows dropped because the write queue was full."))
		}
	}

	m := registrar{s}
	s.routes(m)
	for _, mod := range cfg.Modules {
		if mod != nil {
			mod.Routes(m)
			if rm, ok := mod.(RefundMaker); ok {
				rm.SetRefundControls(s.RefundControls)
			}
		}
	}
	if len(s.regErrs) > 0 {
		s.Close(context.Background())
		return nil, fmt.Errorf("api: route registration failed:\n  %s", strings.Join(s.regErrs, "\n  "))
	}
	s.handler = s.requestContext(s.securityHeaders(s.observe(s.recoverer(http.HandlerFunc(s.dispatch)))))
	return s, nil
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler { return s.handler }

// Patterns returns the registered patterns, sorted (diagnostics and tests).
func (s *Server) Patterns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]string(nil), s.patterns...)
	sort.Strings(out)
	return out
}

// Close flushes the request-log queue and the pending access.denied audit events. Call it after the http.Server has shut down.
func (s *Server) Close(ctx context.Context) {
	if s.reqlog != nil {
		s.reqlog.close(ctx)
	}
	if s.denials != nil {
		s.denials.close(ctx)
	}
}

// registrar is the httpx.Mux handed to route registration: it wraps every handler with the
// per-route middleware of its policy.
type registrar struct{ s *Server }

func (r registrar) Handle(pattern string, h http.Handler) { r.s.handle(pattern, h) }

func (s *Server) handle(pattern string, h http.Handler) {
	method, path := splitPattern(pattern)
	pol := s.policies[normalizePattern(pattern)]
	if method == http.MethodHead {
		pol = s.policies[normalizePattern("GET "+path)]
	}
	pol = pol.resolve(method, path)
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if v := recover(); v != nil {
			s.regErrs = append(s.regErrs, fmt.Sprintf("%s: %v", pattern, v))
		}
	}()
	// CORS preflights of browser routes are answered here, before authentication; an OPTIONS
	// handler a module registers for such a path is superseded by the built-in preflight.
	if method == http.MethodOptions && s.isCORSPath(path) {
		s.ensurePreflight(path)
		return
	}
	s.mux.Handle(pattern, s.route(pattern, pol, h))
	s.patterns = append(s.patterns, pattern)
	if pol.CORS && method != "" {
		s.ensurePreflight(path)
	}
}

// isCORSPath reports whether any method of path has a CORS policy.
func (s *Server) isCORSPath(path string) bool {
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if s.policies[normalizePattern(m+" "+path)].CORS {
			return true
		}
	}
	return false
}

// ensurePreflight registers the OPTIONS handler of a CORS path once (keyed by the normalised
// path, so "{id}" and "{cs_id}" spellings do not collide). Caller holds s.mu.
func (s *Server) ensurePreflight(path string) {
	key := normalizePattern(path)
	if s.options[key] {
		return
	}
	s.options[key] = true
	s.mux.Handle("OPTIONS "+path, http.HandlerFunc(s.preflight))
	s.patterns = append(s.patterns, "OPTIONS "+path)
}

// dispatch routes a request. Unknown paths and wrong methods get the JSON error envelope
// instead of the ServeMux's plain-text responses.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	h, pattern := s.mux.Handler(r)
	// Turned away before anything happened: queueing behind a database that cannot keep up would
	// only let every request time out, including those already running. Health checks, provider
	// webhooks and the customer's payment pages are always served.
	if strings.HasPrefix(r.URL.Path, "/v1/") && s.cfg.DB != nil && s.cfg.DB.Overloaded() {
		e := apierr.New("service_unavailable", "the server is overloaded; nothing was done, retry the request")
		e.RetryAfter = 1
		httpx.Error(w, r, e)
		return
	}
	if pattern != "" {
		s.mux.ServeHTTP(w, r)
		return
	}
	// The mux's own handler answers 404, 405 (with Allow) or a redirect to the clean path.
	rec := &bufferedResponse{header: http.Header{}}
	h.ServeHTTP(rec, r)
	switch rec.status {
	case http.StatusNotFound:
		httpx.Error(w, r, apierr.New("resource_missing", "unrecognized request URL (%s %s)", r.Method, r.URL.Path))
	case http.StatusMethodNotAllowed:
		if allow := rec.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		httpx.Error(w, r, apierr.New("method_not_allowed", "%s is not allowed on %s", r.Method, r.URL.Path))
	default:
		rec.replay(w)
	}
}

// bufferedResponse records a response (used to inspect the mux's fallback handlers).
type bufferedResponse struct {
	header http.Header
	status int
	body   []byte
}

func (b *bufferedResponse) Header() http.Header { return b.header }
func (b *bufferedResponse) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}
func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	b.body = append(b.body, p...)
	return len(p), nil
}
func (b *bufferedResponse) replay(w http.ResponseWriter) {
	for k, v := range b.header {
		w.Header()[k] = v
	}
	if b.status == 0 {
		b.status = http.StatusOK
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body)
}

// errNoCredential distinguishes "no credential" from "bad credential" for optional auth.
var errNoCredential = errors.New("no credential")
