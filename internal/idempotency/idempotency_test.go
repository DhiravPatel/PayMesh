package idempotency

import (
	"bytes"
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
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

// TestReplayOnlyToTheCaller: a stored response goes back only to the key or user that sent the
// request (or a key of the same roll, which the API passes as another caller); records stored
// before callers were kept replay to anybody, as before.
func TestReplayOnlyToTheCaller(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	s := &Store{DB: d}
	sc := db.Scope{TenantID: "ten_a", Environment: "test"}
	h := RequestHash("POST", "/v1/refunds", []byte(`{"payment_id":"pay_1"}`))
	if r, err := s.Begin(ctx, sc, "refund-order-1", "POST", "/v1/refunds", h, "key_a"); err != nil || r.Outcome != Proceed {
		t.Fatalf("%+v %v", r, err)
	}
	if r, _ := s.Begin(ctx, sc, "refund-order-1", "POST", "/v1/refunds", h, "key_b"); r.Outcome != OtherCaller {
		t.Fatalf("other caller while in progress: %+v", r)
	}
	if err := s.Complete(ctx, sc, "refund-order-1", 201, []byte(`{"id":"re_1"}`), "re_1"); err != nil {
		t.Fatal(err)
	}
	for _, callers := range [][]string{{"key_b"}, {"usr_x"}} {
		if r, _ := s.Begin(ctx, sc, "refund-order-1", "POST", "/v1/refunds", h, callers...); r.Outcome != OtherCaller || r.Body != nil || r.ResourceID != "" {
			t.Fatalf("replay to %v: %+v", callers, r)
		}
	}
	for _, callers := range [][]string{{"key_a"}, {"key_new", "key_a", "key_new"}} {
		if r, _ := s.Begin(ctx, sc, "refund-order-1", "POST", "/v1/refunds", h, callers...); r.Outcome != Replay || string(r.Body) != `{"id":"re_1"}` {
			t.Fatalf("replay to %v: %+v", callers, r)
		}
	}
	// A record from before callers were stored.
	if _, err := s.Begin(ctx, sc, "old", "POST", "/v1/refunds", h); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(ctx, sc, "old", 201, []byte(`{"id":"re_0"}`), "re_0"); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Begin(ctx, sc, "old", "POST", "/v1/refunds", h, "key_b"); r.Outcome != Replay {
		t.Fatalf("legacy record: %+v", r)
	}
}

// TestSealedReplay: with a sealer the stored response is encrypted with the tenant's data key
// (it can hold customer data for the whole retention period) and still replays byte for byte.
func TestSealedReplay(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{DB: d, Sealer: vault.New(d, kek)}
	sc := db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_seal"), Environment: "test"}
	h := RequestHash("POST", "/v1/customers", []byte(`{"email":"asha@example.com"}`))
	raw := `{"id":"cus_1", "email":"asha@example.com","phone":"+919800000001"}`
	if r, err := s.Begin(ctx, sc, "k1", "POST", "/v1/customers", h); err != nil || r.Outcome != Proceed {
		t.Fatalf("%+v %v", r, err)
	}
	if err := s.Complete(ctx, sc, "k1", 201, []byte(raw), "cus_1"); err != nil {
		t.Fatal(err)
	}
	var body, sealed []byte
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT response_body::text::bytea, response_enc FROM idempotency_records WHERE key='k1'`).Scan(&body, &sealed)
	}); err != nil {
		t.Fatal(err)
	}
	if body != nil || len(sealed) == 0 || bytes.Contains(sealed, []byte("asha")) {
		t.Fatalf("stored in plaintext: body=%q sealed=%d bytes", body, len(sealed))
	}
	r, err := s.Begin(ctx, sc, "k1", "POST", "/v1/customers", h)
	if err != nil || r.Outcome != Replay || r.Status != 201 || string(r.Body) != raw {
		t.Fatalf("replay %+v %v", r, err)
	}
	// Another environment of the tenant cannot open the record's ciphertext (AAD-bound).
	if _, err := s.Sealer.DecryptField(ctx, nil, db.Scope{TenantID: sc.TenantID, Environment: "live"}, SealTable, "k1", SealColumn, sealed); err == nil {
		t.Fatal("ciphertext opened under another environment")
	}
	// A store without a sealer refuses to replay an encrypted record instead of returning junk.
	if _, err := (&Store{DB: d}).Begin(ctx, sc, "k1", "POST", "/v1/customers", h); err == nil {
		t.Fatal("unsealed store replayed an encrypted record")
	}
}

// A DEK rotation re-encrypts stored responses (vault.EncryptedColumns lists them) and keeps the
// old version until none is left, so a replay after `paymesh keys rotate-dek` still decrypts.
func TestSealedReplaySurvivesDEKRotation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	s := &Store{DB: d, Sealer: v}
	tenant := testdb.SeedTenant(t, d, "ten_seal_rot")
	raw := `{"id":"cus_1","email":"asha@example.com"}`
	h := RequestHash("POST", "/v1/customers", []byte(`{"email":"asha@example.com"}`))
	// The same key in both environments: the re-encryption must update each row on its own.
	for _, env := range []string{"test", "live"} {
		sc := db.Scope{TenantID: tenant, Environment: env}
		if r, err := s.Begin(ctx, sc, "k1", "POST", "/v1/customers", h); err != nil || r.Outcome != Proceed {
			t.Fatalf("%s: %+v %v", env, r, err)
		}
		if err := s.Complete(ctx, sc, "k1", 201, []byte(raw), "cus_1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := v.RotateDEK(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	// Before re-encryption the old version is still referenced by the stored responses.
	if destroyed, err := v.DestroyRetired(ctx, tenant); err != nil || len(destroyed) != 0 {
		t.Fatalf("destroyed %v while stored responses use it (err %v)", destroyed, err)
	}
	if n, err := v.ReencryptFields(ctx, tenant); err != nil || n < 2 {
		t.Fatalf("re-encrypted %d values: %v", n, err)
	}
	if destroyed, err := v.DestroyRetired(ctx, tenant); err != nil || len(destroyed) != 1 {
		t.Fatalf("destroyed %v: %v", destroyed, err)
	}
	for _, env := range []string{"test", "live"} {
		r, err := s.Begin(ctx, db.Scope{TenantID: tenant, Environment: env}, "k1", "POST", "/v1/customers", h)
		if err != nil || r.Outcome != Replay || string(r.Body) != raw {
			t.Fatalf("%s replay after rotation: %+v %v", env, r, err)
		}
	}
}
