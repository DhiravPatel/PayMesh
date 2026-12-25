package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ratelimit"
)

// Rate-limit stores (RateLimits.Store, PAYMESH_RATE_LIMIT_STORE).
const (
	// RateLimitStoreMemory keeps the buckets in process memory: with N API replicas behind a load
	// balancer the effective limit is up to N times the configured one.
	RateLimitStoreMemory = "memory"
	// RateLimitStorePostgres keeps the buckets in PostgreSQL (internal/ratelimit) so every
	// replica draws from one budget; the in-memory buckets decide when the database cannot.
	RateLimitStorePostgres = "postgres"
)

// bucketLimiter decides requests against token buckets: in the shared PostgreSQL store when one
// is configured, otherwise (and whenever the shared store cannot decide) in process memory.
type bucketLimiter struct {
	mem    *rateLimiter
	shared *ratelimit.Store // nil in memory mode
	// scope namespaces this limiter's keys in the shared store, as separate maps do in memory.
	scope string
}

func newBucketLimiter(scope string, now func() time.Time, shared *ratelimit.Store) *bucketLimiter {
	return &bucketLimiter{mem: newRateLimiter(now), shared: shared, scope: scope}
}

// take decides one request. It never fails: a shared-store failure falls back to the
// process-local bucket of the key (fail open to per-process limiting).
func (l *bucketLimiter) take(ctx context.Context, key string, lim RateLimit) decision {
	if l.shared != nil {
		if r, ok := l.shared.Take(ctx, l.scope+"|"+key, lim.Rate, lim.Burst); ok {
			return decide(r.Tokens, r.Allowed, lim)
		}
	}
	return l.mem.take(key, lim)
}

// rateLimiter holds in-memory token buckets keyed by an opaque string. Limits are per process
// (04 §4.1.5 "self-hosted operators configure limits"): with N API replicas behind a load
// balancer the effective tenant limit is up to N times the configured one, unless the shared
// store is configured (bucketLimiter).
type rateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	now       func() time.Time
	lastSweep time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	limit  RateLimit
}

// maxBuckets bounds memory; idle (full) buckets are swept first, then the fullest (evict).
var maxBuckets = 200000

func newRateLimiter(now func() time.Time) *rateLimiter {
	return &rateLimiter{buckets: map[string]*bucket{}, now: now}
}

// decision is the outcome of take.
type decision struct {
	allowed    bool
	limit      int
	remaining  int
	reset      time.Duration // until the bucket is full again
	retryAfter time.Duration // when denied: until one token is available
}

func (l *rateLimiter) take(key string, lim RateLimit) decision {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > time.Minute || len(l.buckets) >= maxBuckets {
		l.sweep(now)
	}
	b, ok := l.buckets[key]
	if !ok || b.limit != lim {
		b = &bucket{tokens: float64(lim.Burst), last: now, limit: lim}
		l.buckets[key] = b
	}
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = math.Min(float64(lim.Burst), b.tokens+el*lim.Rate)
	}
	b.last = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	return decide(b.tokens, allowed, lim)
}

// decide renders the bucket state after a request (tokens left, whether one was taken) as the
// decision and its RateLimit-* values. Both stores use it, so the headers do not depend on the
// store.
func decide(tokens float64, allowed bool, lim RateLimit) decision {
	d := decision{allowed: allowed, limit: lim.Burst}
	if !allowed {
		d.retryAfter = time.Duration((1 - tokens) / lim.Rate * float64(time.Second))
	}
	d.remaining = int(math.Floor(tokens))
	d.reset = time.Duration((float64(lim.Burst) - tokens) / lim.Rate * float64(time.Second))
	return d
}

// peek reports the decision take would make for key without taking a token or creating a bucket.
func (l *rateLimiter) peek(key string, lim RateLimit) decision {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok || b.limit != lim {
		return decide(float64(lim.Burst), true, lim)
	}
	tokens := b.tokens
	if el := now.Sub(b.last).Seconds(); el > 0 {
		tokens = math.Min(float64(lim.Burst), tokens+el*lim.Rate)
	}
	return decide(tokens, tokens >= 1, lim)
}

// fill is the share of a bucket's burst it holds at now (1 = full).
func (b *bucket) fill(now time.Time) float64 {
	return math.Min(1, (b.tokens+now.Sub(b.last).Seconds()*b.limit.Rate)/float64(b.limit.Burst))
}

// sweep drops buckets that refilled completely (indistinguishable from new ones). If the map is
// still too large, the fullest buckets go until a quarter is free: they are the closest to a new
// bucket, so the emptied buckets of a flood are the last to be forgotten and no limit is reset as
// a whole.
func (l *rateLimiter) sweep(now time.Time) {
	l.lastSweep = now
	for k, b := range l.buckets {
		if b.fill(now) >= 1 {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) < maxBuckets {
		return
	}
	type entry struct {
		key  string
		fill float64
	}
	all := make([]entry, 0, len(l.buckets))
	for k, b := range l.buckets {
		all = append(all, entry{k, b.fill(now)})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].fill > all[j].fill })
	for _, e := range all[:len(all)-maxBuckets*3/4] {
		delete(l.buckets, e.key)
	}
}

func ceilSeconds(d time.Duration) int {
	s := int(math.Ceil(d.Seconds()))
	if s < 0 {
		return 0
	}
	return s
}

// rateLimit applies the tenant+environment bucket of the request class and sets the
// RateLimit-* headers. Checkout browser calls are limited per checkout session so a public
// page cannot exhaust the merchant's API budget.
func (s *Server) rateLimit(w http.ResponseWriter, r *http.Request, p *auth.Principal) error {
	lim, class := s.cfg.RateLimits.Read, "read"
	if isMutating(r.Method) {
		lim, class = s.cfg.RateLimits.Write, "write"
	}
	key := p.TenantID + "|" + p.Environment + "|" + class
	if p.Kind == auth.KindCheckout {
		key, class = "cs|"+p.CheckoutSessionID+"|"+class, "checkout"
	}
	d := s.limiter.take(r.Context(), key, lim)
	setRateHeaders(w, d)
	if !d.allowed {
		s.sec.limited.With(class).Inc()
		e := apierr.New("rate_limited", "too many requests; retry after the indicated delay")
		e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
		return e
	}
	return nil
}

func setRateHeaders(w http.ResponseWriter, d decision) {
	h := w.Header()
	h.Set("RateLimit-Limit", strconv.Itoa(d.limit))
	h.Set("RateLimit-Remaining", strconv.Itoa(max(0, d.remaining)))
	h.Set("RateLimit-Reset", strconv.Itoa(ceilSeconds(d.reset)))
}

// publicLimit applies a route's buckets (RoutePolicy.Public) to a caller that is not
// authenticated to a tenant. IPv6 clients are bucketed by /64, the block one subscriber gets.
func (s *Server) publicLimit(w http.ResponseWriter, r *http.Request, route string, lims []PublicLimit) error {
	for _, l := range lims {
		var v string
		if l.By == "ip" {
			v = clientBlock(r)
		} else {
			v = r.PathValue(l.By)
		}
		if v == "" {
			continue
		}
		d := s.publicLimiter.take(r.Context(), route+"|"+l.By+"|"+v, l.Limit)
		if !d.allowed {
			s.sec.limited.With("public").Inc()
			setRateHeaders(w, d)
			e := apierr.New("rate_limited", "too many requests; retry after the indicated delay")
			e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
			return e
		}
	}
	return nil
}

// clientBlock is the client's address for rate limits: an IPv6 one by /64, the block one subscriber
// gets.
func clientBlock(r *http.Request) string {
	ip := httpx.ClientIP(r)
	switch {
	case !ip.IsValid():
		return ""
	case ip.Is6() && !ip.Is4In6():
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.Unmap().String()
}

// wideBlock is the network of a clientBlock value for the network-wide sign-in bucket: an IPv4
// address by /24, an IPv6 one (or its /64) by /48. "" when it is neither.
func wideBlock(block string) string {
	if p, err := netip.ParsePrefix(block); err == nil {
		block = p.Addr().String()
	}
	ip, err := netip.ParseAddr(block)
	switch {
	case err != nil:
		return ""
	case ip.Is4():
		return netip.PrefixFrom(ip, 24).Masked().String()
	}
	return netip.PrefixFrom(ip, 48).Masked().String()
}

// presentsCredential reports a request carrying a credential the route would look up: an API key,
// a session cookie or (checkout routes) a client secret.
func (s *Server) presentsCredential(r *http.Request, pol RoutePolicy) bool {
	if bearer(r) != "" {
		return true
	}
	if pol.Auth == AuthClientSecret {
		return strings.TrimSpace(r.Header.Get(HeaderClientSecret)) != "" || r.URL.Query().Get("client_secret") != ""
	}
	c, err := r.Cookie(s.sessionCookieName(r))
	return err == nil && c.Value != ""
}

// credentialID is a short hash of the credential a request presents (API key, client secret or
// session cookie, as presentsCredential reads them), "" without one. Only the hash is kept.
func (s *Server) credentialID(r *http.Request, pol RoutePolicy) [16]byte {
	v := bearer(r)
	if v == "" && pol.Auth == AuthClientSecret {
		if v = strings.TrimSpace(r.Header.Get(HeaderClientSecret)); v == "" {
			v = r.URL.Query().Get("client_secret")
		}
	}
	if v == "" {
		if c, err := r.Cookie(s.sessionCookieName(r)); err == nil {
			v = c.Value
		}
	}
	var id [16]byte
	if v != "" {
		sum := sha256.Sum256([]byte("paymesh-credential\x00" + v))
		copy(id[:], sum[:])
	}
	return id
}

// acceptedCredentials remembers, for a while, credentials that authenticated: an address whose
// budget of refused credentials is spent (by a neighbour behind the same NAT, or a forgotten
// worker with a revoked key) still lets them through. A stranger cannot add one without a valid
// credential.
type acceptedCredentials struct {
	mu  sync.Mutex
	now func() time.Time
	at  map[[16]byte]time.Time
}

const (
	acceptedFor = 15 * time.Minute
	maxAccepted = 100_000
)

func newAcceptedCredentials(now func() time.Time) *acceptedCredentials {
	return &acceptedCredentials{now: now, at: map[[16]byte]time.Time{}}
}

func (a *acceptedCredentials) add(id [16]byte) {
	if id == ([16]byte{}) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if len(a.at) >= maxAccepted {
		for k, t := range a.at {
			if now.Sub(t) > acceptedFor {
				delete(a.at, k)
			}
		}
		for k := range a.at { // still full: forget the oldest-looking half (map order is random)
			if len(a.at) < maxAccepted/2 {
				break
			}
			delete(a.at, k)
		}
	}
	a.at[id] = now
}

func (a *acceptedCredentials) known(id [16]byte) bool {
	if id == ([16]byte{}) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.at[id]
	return ok && a.now().Sub(t) <= acceptedFor
}

// refusedCredential reports an authentication error that refused the credential sent (401).
func refusedCredential(err error) bool {
	ae, ok := apierr.As(err)
	return ok && ae.Status() == http.StatusUnauthorized
}

// authFailureGate refuses a credential from an address (clientBlock) whose budget of refused
// credentials (RateLimits.AuthFailure) is spent, before it is looked up. It only reads the bucket:
// the route takes a token when the credential turns out to be refused, so accepted credentials
// never use it up. Requests without a known address are not gated.
func (s *Server) authFailureGate(w http.ResponseWriter, block string) error {
	if block == "" {
		return nil
	}
	d := s.authFailures.peek(block, s.cfg.RateLimits.AuthFailure)
	if d.allowed {
		return nil
	}
	s.sec.limited.With("auth_failure").Inc()
	setRateHeaders(w, d)
	e := apierr.New("rate_limited", "too many requests with invalid credentials from this address; retry after the indicated delay")
	e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
	return e
}

// limitAccount slows distributed attempts against one address. A browser that signed in to it
// before has a budget of its own, so strangers cannot use up its owner's.
func (s *Server) limitAccount(w http.ResponseWriter, r *http.Request, kind, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	key := kind + "|" + email
	if c, err := r.Cookie(s.deviceCookieName(r)); err == nil && len(c.Value) <= 64 {
		known, err := s.cfg.Users.KnownBrowser(r.Context(), email, c.Value)
		if err != nil {
			return err
		}
		if known {
			sum := sha256.Sum256([]byte(c.Value))
			key += "|" + hex.EncodeToString(sum[:16])
		}
	}
	return s.limitLogin(w, key)
}

// limitLogin applies the brute-force limiter of unauthenticated credential endpoints. The
// shared store applies its own short timeout, so no request context is needed.
func (s *Server) limitLogin(w http.ResponseWriter, key string) error {
	d := s.loginLimiter.take(context.Background(), "login|"+key, s.cfg.RateLimits.Login)
	// Per-address keys ("ip|<block>", "reset-ip|<block>") also draw from the bucket of the wider
	// network (IPv4 /24, IPv6 /48), so many addresses of one network cannot keep the password
	// checks busy. Its budget is larger: offices and carriers share such networks.
	if kind, addr, ok := strings.Cut(key, "|"); d.allowed && ok && (kind == "ip" || kind == "reset-ip") {
		if wide := wideBlock(addr); wide != "" {
			d = s.loginLimiter.take(context.Background(), "login|"+kind+"-net|"+wide, s.cfg.RateLimits.LoginNetwork)
		}
	}
	if !d.allowed {
		s.sec.limited.With("login").Inc()
		setRateHeaders(w, d)
		e := apierr.New("rate_limited", "too many sign-in attempts; try again later")
		e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
		return e
	}
	return nil
}
