package checkout

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/httpx"
)

// Wrong discount codes on payment pages are budgeted (codes belong to the account, not to a page):
// the page answers whether a code is valid, which would let anybody guess codes like SAVE20 one
// request at a time. Every code checked first reserves a guess from two budgets, taken together
// under one lock so parallel requests cannot overshoot:
//
//   - the client's (account, environment, client address; IPv6 by /64): small, so one client
//     cannot guess much, nor use up what other buyers need;
//   - the account's (account, environment): large, a backstop against guessing from many
//     addresses.
//
// A valid code gives its guess back. Once either budget is spent no code is checked for that
// client until it refills, so the answers stop telling anything; buyers can still order without a
// code. The budgets are per instance: a few instances only multiply small numbers.
const (
	clientCodeBurst = 10               // wrong codes one client tries before its codes are not checked
	clientCodeEvery = 60 * time.Second // one more wrong code per client and interval
	tenantCodeBurst = 300              // wrong codes of the account from every client
	tenantCodeEvery = 10 * time.Second // one more for the account per interval
	maxCodeBuckets  = 100000
)

type codeBucket struct {
	tokens float64
	at     time.Time
	burst  float64
	every  time.Duration
}

func (b *codeBucket) refill(now time.Time) {
	b.tokens = min(b.burst, b.tokens+now.Sub(b.at).Seconds()/b.every.Seconds())
	b.at = now
}

type codeGuard struct {
	mu      sync.Mutex
	buckets map[string]*codeBucket
}

func newCodeGuard() *codeGuard { return &codeGuard{buckets: map[string]*codeBucket{}} }

// bucket returns the refilled bucket of key. Caller holds g.mu.
func (g *codeGuard) bucket(key string, burst float64, every time.Duration, now time.Time) *codeBucket {
	if g.buckets == nil {
		g.buckets = map[string]*codeBucket{}
	}
	b, ok := g.buckets[key]
	if !ok {
		if len(g.buckets) >= maxCodeBuckets {
			g.evict(now)
		}
		b = &codeBucket{tokens: burst, at: now, burst: burst, every: every}
		g.buckets[key] = b
	}
	b.refill(now)
	return b
}

// evict drops the full buckets (they hold no information) and, if the map is still full, half of
// the clients' buckets: a forgotten client starts again, still within the account's budget, which
// is never dropped while it holds information.
func (g *codeGuard) evict(now time.Time) {
	for k, x := range g.buckets {
		if x.tokens+now.Sub(x.at).Seconds()/x.every.Seconds() >= x.burst {
			delete(g.buckets, k)
		}
	}
	n := len(g.buckets) - maxCodeBuckets/2
	for k, x := range g.buckets {
		if n <= 0 {
			break
		}
		if x.burst == clientCodeBurst {
			delete(g.buckets, k)
			n--
		}
	}
}

func codeKeys(tenant, client string) (string, string) {
	return "t|" + tenant, "c|" + tenant + "|" + client
}

// reserve takes one guess from the account's (tenant: "ten_..|env") and the client's budget, or
// none and reports false when either is spent.
func (g *codeGuard) reserve(tenant, client string, now time.Time) bool {
	tk, ck := codeKeys(tenant, client)
	g.mu.Lock()
	defer g.mu.Unlock()
	t := g.bucket(tk, tenantCodeBurst, tenantCodeEvery, now)
	c := g.bucket(ck, clientCodeBurst, clientCodeEvery, now)
	if t.tokens < 1 || c.tokens < 1 {
		return false
	}
	t.tokens--
	c.tokens--
	return true
}

// refund gives back a guess reserved for a code that was valid.
func (g *codeGuard) refund(tenant, client string, now time.Time) {
	tk, ck := codeKeys(tenant, client)
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range []string{tk, ck} {
		if b, ok := g.buckets[k]; ok {
			b.refill(now)
			b.tokens = min(b.burst, b.tokens+1)
		}
	}
}

// codeClient is the client of a page request for its budget: the address the trusted proxies
// report, an IPv6 one by /64 (the block one subscriber gets).
func codeClient(r *http.Request) string {
	ip := httpx.ClientIP(r)
	switch {
	case !ip.IsValid():
		return ""
	case ip.Is6() && !ip.Is4In6():
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.Unmap().String()
}
