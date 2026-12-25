package checkout

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/httpx"
)

// orderFrom submits a payment page form from a client address.
func (h *harness) orderFrom(p *PageObject, form url.Values, addr string) (code int, body string) {
	h.t.Helper()
	r := httptest.NewRequest("POST", "/page/"+p.Slug, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r = r.WithContext(httpx.WithClientIP(r.Context(), netip.MustParseAddr(addr)))
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// One client guessing codes does not stop another client's valid code.
func TestCodeGuessingDoesNotBlockOtherBuyers(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 10000}}})
	h.coupon("SAVE20", 2000, 0)
	const attacker, buyer = "203.0.113.9", "2001:db8:5:6::1"
	for i := range clientCodeBurst {
		if status, body := h.orderFrom(p, url.Values{"coupon": {fmt.Sprintf("GUESS%d", i)}}, attacker); status != 422 || !strings.Contains(body, "not valid") {
			t.Fatalf("guess %d: %d", i, status)
		}
	}
	if status, body := h.orderFrom(p, url.Values{"coupon": {"SAVE20"}}, attacker); status != 422 || !strings.Contains(body, "Too many wrong discount codes") {
		t.Fatalf("the guesser's next code: %d", status)
	}
	// The same /64 is the same client.
	if status, _ := h.orderFrom(p, url.Values{"coupon": {"NOPE"}}, "2001:db8:5:6::2"); status != 422 {
		t.Fatalf("first guess of the buyer's network: %d", status)
	}
	if status, _ := h.orderFrom(p, url.Values{"coupon": {"SAVE20"}}, buyer); status != http.StatusSeeOther {
		t.Fatalf("another buyer's valid code: %d", status)
	}
	// Valid codes give their guess back: a buyer can use one again and again.
	for i := range clientCodeBurst + 2 {
		if status, _ := h.orderFrom(p, url.Values{"coupon": {"SAVE20"}, "apply": {"1"}}, buyer); status != 200 {
			t.Fatalf("valid code %d: %d", i, status)
		}
	}
}

// Parallel guesses cannot take more than the budget: checking and spending is one step.
func TestCodeGuardReserveIsAtomic(t *testing.T) {
	g := newCodeGuard()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	var got atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if g.reserve("t", "a", now) {
				got.Add(1)
			}
		}()
	}
	wg.Wait()
	if got.Load() != clientCodeBurst {
		t.Fatalf("%d guesses reserved, want %d", got.Load(), clientCodeBurst)
	}
}
