package idempotency

import (
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestLifecycle(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	s := &Store{DB: d}
	sc := db.Scope{TenantID: "ten_a", Environment: "test"}
	h1 := RequestHash("POST", "/v1/payments", []byte(`{"amount":100,"currency":"INR"}`))
	if h2 := RequestHash("POST", "/v1/payments", []byte(`{ "currency":"INR", "amount":100 }`)); string(h1) != string(h2) {
		t.Fatal("hash must be canonical over key order and whitespace")
	}
	r, err := s.Begin(ctx, sc, "k1", "POST", "/v1/payments", h1)
	if err != nil || r.Outcome != Proceed {
		t.Fatalf("%+v %v", r, err)
	}
	if r, _ := s.Begin(ctx, sc, "k1", "POST", "/v1/payments", h1); r.Outcome != InProgress {
		t.Fatalf("concurrent: %+v", r)
	}
	other := RequestHash("POST", "/v1/payments", []byte(`{"amount":200}`))
	if r, _ := s.Begin(ctx, sc, "k1", "POST", "/v1/payments", other); r.Outcome != Mismatch {
		t.Fatalf("mismatch: %+v", r)
	}
	if err := s.Complete(ctx, sc, "k1", 201, []byte(`{"id":"pay_1"}`), "pay_1"); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Begin(ctx, sc, "k1", "POST", "/v1/payments", h1)
	if r.Outcome != Replay || r.Status != 201 || r.ResourceID != "pay_1" {
		t.Fatalf("replay: %+v", r)
	}
	// Replays return the stored bytes verbatim (key order and spacing kept, TST-IDM-001).
	raw := `{"id":"pay_3", "object":"payment","amount":100}`
	_, _ = s.Begin(ctx, sc, "k3", "POST", "/v1/payments", h1)
	if err := s.Complete(ctx, sc, "k3", 201, []byte(raw), "pay_3"); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Begin(ctx, sc, "k3", "POST", "/v1/payments", h1); r.Outcome != Replay || string(r.Body) != raw {
		t.Fatalf("replayed body %q, want %q", r.Body, raw)
	}
	// Scope: other environment is independent.
	if r, _ := s.Begin(ctx, db.Scope{TenantID: "ten_a", Environment: "live"}, "k1", "POST", "/v1/payments", h1); r.Outcome != Proceed {
		t.Fatalf("env scope: %+v", r)
	}
	// Release before side effect frees the key; crash after resource → Resume.
	_, _ = s.Begin(ctx, sc, "k2", "POST", "/v1/payments", h1)
	_ = s.Release(ctx, sc, "k2")
	if r, _ := s.Begin(ctx, sc, "k2", "POST", "/v1/payments", h1); r.Outcome != Proceed {
		t.Fatalf("after release: %+v", r)
	}
	_ = d.Tenant(ctx, sc, func(tx db.Tx) error { return AttachResource(ctx, tx, sc, "k2", "pay_2") })
	_ = s.Unlock(ctx, sc, "k2")
	if r, _ := s.Begin(ctx, sc, "k2", "POST", "/v1/payments", h1); r.Outcome != Resume || r.ResourceID != "pay_2" {
		t.Fatalf("resume: %+v", r)
	}
}
