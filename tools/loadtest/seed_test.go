package main

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

// seed.sql had an interval literal PostgreSQL refuses ('5 to 15 minutes'), so it stopped after the
// customers and the documented way to get a realistic dataset did not work. It runs with psql as a
// role that bypasses row-level security, as its header says.
func TestSeedSQLRuns(t *testing.T) {
	admin := os.Getenv("PAYMESH_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("PAYMESH_TEST_DATABASE_URL not set")
	}
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql not installed")
	}
	ctx := context.Background()
	d := testdb.New(t)
	tenant := testdb.SeedTenant(t, d, ids.New(ids.Tenant))
	s := db.Scope{TenantID: tenant, Environment: "test"}
	var name string
	if err := d.Tenant(ctx, s, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status,
			enabled_methods, currencies, credentials_status) VALUES ($1,$2,'test','sandbox','Sandbox','active','{}','{INR}','valid')`,
			ids.New(ids.Connection), tenant); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT current_database()`).Scan(&name)
	}); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	out, err := exec.CommandContext(ctx, psql, u.String(), "-q", "-v", "payments=300", "-f", "seed.sql").CombinedOutput()
	if err != nil {
		t.Fatalf("seed.sql: %v\n%s", err, out)
	}

	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var payments, attempts, operations, decisions int
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM payments WHERE tenant_id = $1), (SELECT count(*) FROM payment_attempts WHERE tenant_id = $1),
		(SELECT count(*) FROM operations WHERE tenant_id = $1), (SELECT count(*) FROM routing_decisions WHERE tenant_id = $1)`, tenant).
		Scan(&payments, &attempts, &operations, &decisions); err != nil {
		t.Fatal(err)
	}
	if payments != 300 || attempts != 300 || operations != 300 || decisions != 300 {
		t.Fatalf("seeded %d payments, %d attempts, %d operations, %d routing decisions; want 300 of each", payments, attempts, operations, decisions)
	}
	var expiresAfterCreate bool
	if err := conn.QueryRow(ctx, `SELECT bool_and(expires_at > created_at) FROM payments WHERE tenant_id = $1`, tenant).Scan(&expiresAfterCreate); err != nil {
		t.Fatal(err)
	}
	if !expiresAfterCreate {
		t.Fatal("a seeded payment expires before it was created")
	}
}
