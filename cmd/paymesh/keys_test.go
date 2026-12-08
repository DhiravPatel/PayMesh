package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// TST-SEC-004 (CLI): `paymesh keys rotate-dek` destroys DEK v1 and customer search keeps
// working; `paymesh keys reindex-lookups --rotate` replaces the lookup key.
func TestKeysRotateDEKAndReindexLookupsCLI(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_cli_keys")
	raw, _ := vault.GenerateKey()
	keyFile := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(keyFile, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	k, err := vault.NewLocalKEK(raw)
	if err != nil {
		t.Fatal(err)
	}
	store := &customers.Store{Vault: vault.New(d, k)}
	s := db.Scope{TenantID: tenant, Environment: "test"}
	email := "cli.keys@example.com"
	var id string
	if err := d.Tenant(ctx, s, func(tx db.Tx) error {
		c, err := store.Create(ctx, tx, s, customers.Params{Email: &email})
		if c != nil {
			id = c.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	search := func(stage string) {
		t.Helper()
		fresh := &customers.Store{Vault: vault.New(d, k)} // cold key cache
		if err := d.TenantRead(ctx, s, func(tx db.Tx) error {
			list, _, err := fresh.List(ctx, tx, s, customers.ListFilter{Email: email})
			if err == nil && (len(list) != 1 || list[0].ID != id) {
				t.Fatalf("%s: search found %d customers", stage, len(list))
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, q, tenant).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	env := map[string]string{
		"PAYMESH_ENVIRONMENT_MODE": "development",
		"PAYMESH_DATABASE_URL":     d.Pool.Config().ConnString(),
		"PAYMESH_HTTP_ADDR":        "127.0.0.1:0",
		"PAYMESH_PUBLIC_BASE_URL":  "http://localhost:8080",
		"PAYMESH_KEK_PROVIDER":     "file",
		"PAYMESH_MASTER_KEY_FILE":  keyFile,
	}

	code, out := runPaymesh(t, "keys rotate-dek --tenant "+tenant, env)
	if code != 0 || !strings.Contains(out, "retired versions destroyed: [1]") {
		t.Fatalf("rotate-dek: exit %d: %s", code, out)
	}
	if count(`SELECT count(*) FROM data_keys WHERE tenant_id = $1 AND version = 1 AND status = 'destroyed' AND length(wrapped_dek) = 0`) != 1 {
		t.Fatal("DEK v1 not destroyed by rotate-dek")
	}
	search("after rotate-dek")

	code, out = runPaymesh(t, "keys reindex-lookups --tenant "+tenant+" --rotate", env)
	if code != 0 || !strings.Contains(out, tenant+": 1 lookup hash(es) rewritten") {
		t.Fatalf("reindex-lookups: exit %d: %s", code, out)
	}
	if count(`SELECT count(*) FROM lookup_keys WHERE tenant_id = $1 AND ((version = 1 AND status = 'destroyed') OR (version = 2 AND status = 'active'))`) != 2 {
		t.Fatal("lookup key not rotated")
	}
	search("after reindex-lookups --rotate")
	if count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action IN ('vault.dek_rotated', 'vault.lookups_reindexed')`) != 2 {
		t.Fatal("key operations not audited")
	}

	if code, out := runPaymesh(t, "keys reindex-lookups", env); code == 0 {
		t.Fatalf("reindex-lookups without --tenant/--all succeeded: %s", out)
	}
	if code, out := runPaymesh(t, "keys rotate-dek --tenant ten_nope", env); code != 1 || !strings.Contains(out, `no tenant "ten_nope"`) {
		t.Fatalf("unknown tenant: exit %d: %s", code, out)
	}
}
