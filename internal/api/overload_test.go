package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// While requests wait seconds for a database connection, new API calls are turned away at once
// and can be retried; health checks are still answered.
func TestOverloadedDatabaseTurnsRequestsAway(t *testing.T) {
	it := newITest(t)
	d, err := db.Open(it.ctx, db.Options{URL: it.d.Pool.Config().ConnString(), MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	it.srv.cfg.DB = d

	hold, done := make(chan struct{}), make(chan error, 2)
	for range 2 { // one holds the only connection, the other waits for it
		go func() { done <- d.System(it.ctx, func(db.Tx) error { <-hold; return nil }) }()
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		it.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	for deadline := time.Now().Add(10 * time.Second); !d.Overloaded(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the pool never reported overload")
		}
	}
	w := get("/v1/payments")
	var body struct {
		Error struct{ Code string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusServiceUnavailable || body.Error.Code != "service_unavailable" || w.Header().Get("Retry-After") != "1" {
		t.Errorf("%d %s, Retry-After %q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	if w := get("/health/live"); w.Code != http.StatusOK {
		t.Errorf("/health/live: %d while overloaded", w.Code)
	}

	close(hold)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if w := get("/v1/payments"); w.Code != http.StatusUnauthorized {
		t.Errorf("%d after the backlog cleared, want 401 for a request without a key", w.Code)
	}
}
