package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"net/netip"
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

// maxBuckets bounds memory; idle (full) buckets are swept first.
const maxBuckets = 200000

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

// sweep drops buckets that refilled completely (indistinguishable from new ones); if the map
// is still too large it is reset, which only ever errs on the permissive side.
func (l *rateLimiter) sweep(now time.Time) {
	l.lastSweep = now
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*b.limit.Rate >= float64(b.limit.Burst) {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= maxBuckets {
		l.buckets = map[string]*bucket{}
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
	if !d.allowed {
		s.sec.limited.With("login").Inc()
		setRateHeaders(w, d)
		e := apierr.New("rate_limited", "too many sign-in attempts; try again later")
		e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
		return e
	}
	return nil
}
