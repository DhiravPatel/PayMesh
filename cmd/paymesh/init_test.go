package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/config"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// `paymesh sandbox start` sets up on the first start and reuses everything afterwards, with a
// database URL as the only setting.
func TestSandboxStartSetupIsIdempotent(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	home := t.TempDir()
	env := map[string]string{"HOME": home, "PAYMESH_DATABASE_URL": d.Pool.Config().ConnString(), "PAYMESH_DATABASE_MAX_CONNS": "4"}
	c, err := config.Load(config.Options{Getenv: func(k string) string { return env[k] }, Local: true, Defaults: sandboxDefaults})
	if err != nil {
		t.Fatal(err)
	}
	if c.MasterKeyFile != filepath.Join(home, ".paymesh", "master.key") {
		t.Fatalf("master key file %s", c.MasterKeyFile)
	}
	o := initOptions{tenantName: "Default", country: "in", currency: "inr", adminEmail: "admin@localhost", sandboxConnection: true}
	for range 2 {
		if err := runInit(ctx, c, o); err != nil {
			t.Fatal(err)
		}
	}
	var keys, weak int
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM api_keys), (SELECT count(*) FROM provider_connections
			WHERE adapter_code = 'sandbox' AND settings->'sandbox_profile'->>'idempotency' = 'weak')`).Scan(&keys, &weak)
	}); err != nil {
		t.Fatal(err)
	}
	if keys != 2 || weak != 1 {
		t.Fatalf("after two starts: %d API keys (want 2), %d sandbox connections (want 1)", keys, weak)
	}
	o.currency = "XQZ"
	if err := runInit(ctx, c, o); err == nil || !strings.Contains(err.Error(), "--currency") {
		t.Fatalf("unknown currency: %v", err)
	}
}
