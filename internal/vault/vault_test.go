package vault

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func kek(t *testing.T) *LocalKEK {
	k, _ := GenerateKey()
	l, err := NewLocalKEK(k)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "master.key")
	k, _ := GenerateKey()
	if err := os.WriteFile(p, k, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKeyFile(p); err == nil {
		t.Fatal("TST-SEC-005: world-readable key file must be rejected")
	}
	_ = os.Chmod(p, 0o400)
	got, err := LoadKeyFile(p)
	if err != nil || !bytes.Equal(got, k) {
		t.Fatalf("load: %v", err)
	}
	if _, err := NewLocalKEK(make([]byte, 32)); err == nil {
		t.Fatal("zero key accepted")
	}
	l, _ := NewLocalKEK(k)
	if err := Probe(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	other := kek(t)
	w, _ := l.Wrap(context.Background(), k)
	if _, err := other.Unwrap(context.Background(), w); err == nil {
		t.Fatal("wrong KEK unwrapped DEK")
	}
}

func TestVaultIntegration(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_a")
	testdb.SeedTenant(t, d, "ten_b")
	k1 := kek(t)
	v := New(d, k1)
	sa := db.Scope{TenantID: "ten_a", Environment: "test"}
	ref := SecretRef{Scope: sa, OwnerType: "connection", OwnerID: "conn_1"}

	if err := d.Tenant(ctx, sa, func(tx db.Tx) error {
		return v.PutSecrets(ctx, tx, ref, map[string][]byte{"key_secret": []byte("s3cret-1"), "webhook_secret": []byte("wh-1")}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	s, err := v.Credentials(ref).Get(ctx, "key_secret")
	if err != nil || s.Reveal() != "s3cret-1" {
		t.Fatalf("get: %v", err)
	}
	s.Close()

	// Rotation with overlap: both webhook secrets verify during overlap.
	if err := d.Tenant(ctx, sa, func(tx db.Tx) error {
		return v.PutSecrets(ctx, tx, ref, map[string][]byte{"webhook_secret": []byte("wh-2")}, 24*time.Hour)
	}); err != nil {
		t.Fatal(err)
	}
	_ = d.Tenant(ctx, sa, func(tx db.Tx) error {
		vs, err := v.GetSecretVersions(ctx, tx, ref, "webhook_secret")
		if err != nil || len(vs) != 2 || vs[0].Reveal() != "wh-2" || vs[1].Reveal() != "wh-1" {
			t.Fatalf("versions: %v %d", err, len(vs))
		}
		return nil
	})

	// AAD binding: copying the ciphertext to another owner must fail to decrypt.
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, environment, owner_type, owner_id, field_name, version, dek_version, nonce, ciphertext, status)
			SELECT 'sec_copy', tenant_id, environment, owner_type, 'conn_2', field_name, version, dek_version, nonce, ciphertext, 'active'
			FROM secrets WHERE owner_id = 'conn_1' AND field_name = 'key_secret' AND status = 'active'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Credentials(SecretRef{Scope: sa, OwnerType: "connection", OwnerID: "conn_2"}).Get(ctx, "key_secret"); err == nil {
		t.Fatal("copied ciphertext decrypted under another owner (AAD not bound)")
	}
	// Rotation fails closed on an undecryptable secret; remove the forged row first.
	_ = d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, `DELETE FROM secrets WHERE id = 'sec_copy'`); return err })

	// RLS: tenant B cannot see tenant A's secret rows. The filter names both tenants (the tenant
	// guard wants a tenant_id parameter), so hiding tenant A's rows is left to row-level security.
	sb := db.Scope{TenantID: "ten_b", Environment: "test"}
	both := []string{"ten_a", "ten_b"}
	var n int
	_ = d.Tenant(ctx, sb, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM secrets WHERE tenant_id = ANY($1)`, both).Scan(&n)
	})
	if n != 0 {
		t.Fatalf("RLS leak: tenant B sees %d secret rows", n)
	}
	// Environment isolation.
	_ = d.Tenant(ctx, db.Scope{TenantID: "ten_a", Environment: "live"}, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM secrets WHERE tenant_id = ANY($1)`, both).Scan(&n)
	})
	if n != 0 {
		t.Fatalf("RLS leak across environments: %d", n)
	}

	// Field encryption + DEK rotation + re-encryption.
	var blob []byte
	if err := d.Tenant(ctx, sa, func(tx db.Tx) error {
		b, err := v.EncryptField(ctx, tx, sa, "customers", "cus_1", "email_enc", []byte("a@example.com"))
		if err != nil {
			return err
		}
		blob = b
		_, err = tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment, email_enc) VALUES ('cus_1',$2,'test',$1)`, b, sa.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ver, err := v.RotateDEK(ctx, "ten_a")
	if err != nil || ver != 2 {
		t.Fatalf("rotate: %v %d", err, ver)
	}
	s, err = v.Credentials(ref).Get(ctx, "key_secret")
	if err != nil || s.Reveal() != "s3cret-1" {
		t.Fatalf("after DEK rotation: %v", err)
	}
	if n, err := v.ReencryptFields(ctx, "ten_a"); err != nil || n != 1 {
		t.Fatalf("reencrypt fields: %d %v", n, err)
	}
	_ = d.Tenant(ctx, sa, func(tx db.Tx) error {
		var nb []byte
		if err := tx.QueryRow(ctx, `SELECT email_enc FROM customers WHERE id='cus_1' AND tenant_id=$1`, sa.TenantID).Scan(&nb); err != nil {
			t.Fatal(err)
		}
		if FieldDEKVersion(nb) != 2 || FieldDEKVersion(blob) != 1 {
			t.Fatalf("versions %d %d", FieldDEKVersion(nb), FieldDEKVersion(blob))
		}
		pt, err := v.DecryptField(ctx, tx, sa, "customers", "cus_1", "email_enc", nb)
		if err != nil || string(pt) != "a@example.com" {
			t.Fatalf("decrypt: %v", err)
		}
		if _, err := v.DecryptField(ctx, tx, sa, "customers", "cus_2", "email_enc", nb); err == nil {
			t.Fatal("field blob decrypted under another row id")
		}
		return nil
	})

	// KEK rotation: new primary, old as extra; rewrap; then works with new only.
	k2 := kek(t)
	v2 := New(d, k2, k1)
	if n, err := v2.RewrapAll(ctx); err != nil || n == 0 {
		t.Fatalf("rewrap: %d %v", n, err)
	}
	v3 := New(d, k2)
	if err := v3.CheckDecryptable(ctx); err != nil {
		t.Fatal(err)
	}
	s, err = v3.Credentials(ref).Get(ctx, "key_secret")
	if err != nil || s.Reveal() != "s3cret-1" {
		t.Fatalf("after KEK rotation: %v", err)
	}
	if err := New(d, kek(t)).CheckDecryptable(ctx); err == nil {
		t.Fatal("wrong master key passed readiness")
	}
}
