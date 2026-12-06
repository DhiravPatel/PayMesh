package vault

import (
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// TST-SEC-002: a ciphertext copied to another tenant's row (or another environment, owner or
// field of the same tenant, where the DEK is the same and only the AAD differs) fails to
// decrypt.
func TestCiphertextCopiedToAnotherRowFailsAAD(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_aad_a")
	testdb.SeedTenant(t, d, "ten_aad_b")
	v := New(d, kek(t))
	sa := db.Scope{TenantID: "ten_aad_a", Environment: "test"}
	sb := db.Scope{TenantID: "ten_aad_b", Environment: "test"}
	ref := SecretRef{Scope: sa, OwnerType: "connection", OwnerID: "conn_a"}
	if err := d.Tenant(ctx, sa, func(tx db.Tx) error {
		return v.PutSecrets(ctx, tx, ref, map[string][]byte{"key_secret": []byte("tenant-a-secret"), "webhook_secret": []byte("wh-a")}, 0)
	}); err != nil {
		t.Fatal(err)
	}
	// Tenant B owns a connection too (so it has its own DEK v1).
	if err := d.Tenant(ctx, sb, func(tx db.Tx) error {
		return v.PutSecrets(ctx, tx, SecretRef{Scope: sb, OwnerType: "connection", OwnerID: "conn_b"},
			map[string][]byte{"key_secret": []byte("tenant-b-secret")}, 0)
	}); err != nil {
		t.Fatal(err)
	}

	// copyTo forges a secrets row with A's nonce/ciphertext/versions under other coordinates.
	copyTo := func(id, tenant, env, ownerID, field string) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, environment, owner_type, owner_id, field_name, version, dek_version, nonce, ciphertext, status)
				SELECT $1, $2, $3, owner_type, $4, $5, version, dek_version, nonce, ciphertext, 'active'
				FROM secrets WHERE tenant_id = 'ten_aad_a' AND owner_id = 'conn_a' AND field_name = 'key_secret' AND status = 'active'`,
				id, tenant, env, ownerID, field)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	copyTo("sec_aad_1", "ten_aad_b", "test", "conn_b2", "key_secret")     // another tenant
	copyTo("sec_aad_2", "ten_aad_a", "live", "conn_a_live", "key_secret") // another environment, same DEK
	copyTo("sec_aad_3", "ten_aad_a", "test", "conn_a2", "key_secret")     // another owner, same DEK
	copyTo("sec_aad_4", "ten_aad_a", "test", "conn_a3", "api_key")        // another owner and field
	for _, c := range []struct {
		name  string
		ref   SecretRef
		field string
	}{
		{"other tenant", SecretRef{Scope: sb, OwnerType: "connection", OwnerID: "conn_b2"}, "key_secret"},
		{"other environment", SecretRef{Scope: db.Scope{TenantID: "ten_aad_a", Environment: "live"}, OwnerType: "connection", OwnerID: "conn_a_live"}, "key_secret"},
		{"other owner", SecretRef{Scope: sa, OwnerType: "connection", OwnerID: "conn_a2"}, "key_secret"},
		{"other field", SecretRef{Scope: sa, OwnerType: "connection", OwnerID: "conn_a3"}, "api_key"},
	} {
		s, err := v.Credentials(c.ref).Get(ctx, c.field)
		if err == nil {
			t.Fatalf("%s: copied ciphertext decrypted to %q", c.name, s.Reveal())
		}
	}
	// Field encryption: A's email blob pasted into B's customer row.
	var blob []byte
	if err := d.Tenant(ctx, sa, func(tx db.Tx) error {
		var err error
		blob, err = v.EncryptField(ctx, tx, sa, "customers", "cus_aad", "email_enc", []byte("a@example.com"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.TenantRead(ctx, sb, func(tx db.Tx) error {
		if pt, err := v.DecryptField(ctx, tx, sb, "customers", "cus_aad", "email_enc", blob); err == nil {
			t.Fatalf("A's field decrypted in tenant B: %q", pt)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.TenantRead(ctx, db.Scope{TenantID: "ten_aad_a", Environment: "live"}, func(tx db.Tx) error {
		if pt, err := v.DecryptField(ctx, tx, db.Scope{TenantID: "ten_aad_a", Environment: "live"}, "customers", "cus_aad", "email_enc", blob); err == nil {
			t.Fatalf("test field decrypted in live: %q", pt)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Control: the original still decrypts.
	s, err := v.Credentials(ref).Get(ctx, "key_secret")
	if err != nil || s.Reveal() != "tenant-a-secret" {
		t.Fatalf("original: %v", err)
	}
	s.Close()
}
