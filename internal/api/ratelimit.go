package api

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
)

// rateLimiter holds in-memory token buckets keyed by an opaque string. Limits are per process
// (04 §4.1.5 "self-hosted operators configure limits"): with N API replicas behind a load
// balancer the effective tenant limit is up to N times the configured one.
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
	d := decision{limit: lim.Burst}
	if b.tokens >= 1 {
		b.tokens--
		d.allowed = true
	} else {
		d.retryAfter = time.Duration((1 - b.tokens) / lim.Rate * float64(time.Second))
	}
	d.remaining = int(math.Floor(b.tokens))
	d.reset = time.Duration((float64(lim.Burst) - b.tokens) / lim.Rate * float64(time.Second))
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
		key = "cs|" + p.CheckoutSessionID + "|" + class
	}
	d := s.limiter.take(key, lim)
	setRateHeaders(w, d)
	if !d.allowed {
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

// limitLogin applies the brute-force limiter of unauthenticated credential endpoints.
func (s *Server) limitLogin(w http.ResponseWriter, key string) error {
	d := s.loginLimiter.take("login|"+key, s.cfg.RateLimits.Login)
	if !d.allowed {
		setRateHeaders(w, d)
		e := apierr.New("rate_limited", "too many sign-in attempts; try again later")
		e.RetryAfter = max(1, ceilSeconds(d.retryAfter))
		return e
	}
	return nil
}
