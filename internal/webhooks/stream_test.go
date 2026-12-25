package webhooks

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/httpx"
)

func TestStreamAdmitCaps(t *testing.T) {
	h := newHub(nil)
	var rel []func()
	for i := range streamsPerCaller {
		r, ok := h.admit("ten_a|test", "key|a")
		if !ok {
			t.Fatalf("stream %d refused", i)
		}
		rel = append(rel, r)
	}
	if _, ok := h.admit("ten_a|test", "key|a"); ok {
		t.Fatal("a key opened more than its streams")
	}
	// Another key of the tenant fills the tenant's places, then the tenant is full.
	for i := streamsPerCaller; i < streamsPerScope; i++ {
		r, ok := h.admit("ten_a|test", "key|"+string(rune('b'+i/streamsPerCaller)))
		if !ok {
			t.Fatalf("tenant stream %d refused", i)
		}
		rel = append(rel, r)
	}
	if _, ok := h.admit("ten_a|test", "key|z"); ok {
		t.Fatal("a tenant opened more than its streams")
	}
	if r, ok := h.admit("ten_a|live", "key|z"); !ok {
		t.Fatal("the other environment is counted apart")
	} else {
		r()
	}
	rel[0]()
	rel[0]() // twice is harmless
	if _, ok := h.admit("ten_a|test", "key|a"); !ok {
		t.Fatal("a closed stream did not give its place back")
	}
	if _, ok := h.admit("ten_a|test", "key|a"); ok {
		t.Fatal("a double release gave two places back")
	}
	for _, r := range rel[1:] {
		r()
	}
	if len(h.open) != 2 { // the place taken after rel[0]: its scope and its caller
		t.Fatalf("open counts left: %v", h.open)
	}
}

// One key cannot hold more than its streams open; the next answers 429 with the rate-limit error
// and a closed stream frees its place.
func TestEventStreamPerKeyCap(t *testing.T) {
	h := newHarness(t)
	defer func(n int) { streamsPerCaller = n }(streamsPerCaller)
	streamsPerCaller = 2
	key := secretKey(h.sc)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := *key
		if id := r.Header.Get("X-Test-Key"); id != "" {
			p.KeyID = id
		}
		h.mux.ServeHTTP(w, r.WithContext(httpx.WithPrincipal(r.Context(), &p)))
	}))
	defer srv.Close()
	open := func(keyID string) (*http.Response, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/events/stream", nil)
		if keyID != "" {
			req.Header.Set("X-Test-Key", keyID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if resp.StatusCode == 200 { // wait until it holds its place
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() && sc.Text() != ": connected" {
			}
		}
		return resp, func() { cancel(); resp.Body.Close() }
	}
	a1, c1 := open("")
	defer c1()
	a2, c2 := open("")
	defer c2()
	if a1.StatusCode != 200 || a2.StatusCode != 200 {
		t.Fatalf("streams: %d %d", a1.StatusCode, a2.StatusCode)
	}
	a3, c3 := open("")
	defer c3()
	if a3.StatusCode != http.StatusTooManyRequests || a3.Header.Get("Retry-After") == "" {
		t.Fatalf("third stream of one key: %d", a3.StatusCode)
	}
	var b strings.Builder
	sc := bufio.NewScanner(a3.Body)
	for sc.Scan() {
		b.WriteString(sc.Text())
	}
	if !strings.Contains(b.String(), `"rate_limited"`) {
		t.Fatalf("body: %s", b.String())
	}
	if o, c := open("key_other"); o.StatusCode != 200 {
		c()
		t.Fatalf("another key: %d", o.StatusCode)
	} else {
		c()
	}
	c1()
	deadline := time.Now().Add(5 * time.Second)
	for {
		o, c := open("")
		code := o.StatusCode
		c()
		if code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a closed stream kept its place: %d", code)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
