package db_test

import (
	"context"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// TST-TEN-008: RLS enabled: raw SQL as the app role without app.tenant_id set returns 0 rows.
// testdb connects as a NOSUPERUSER NOBYPASSRLS role that owns every table, so only FORCE ROW
// LEVEL SECURITY makes the policies apply to it (exactly the production setup).
func TestRLSWithoutTenantContextReturnsNoRows(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_rls_a")
	testdb.SeedTenant(t, d, "ten_rls_b")

	// Every table with a tenant_id column (except the audit log, readable by auditors across the
	// chain, and the tenant tree itself) has RLS enabled and forced with a policy.
	rows, err := d.Pool.Query(ctx, `SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
			EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind IN ('r','p') AND NOT c.relispartition
		  AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped)
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	exempt := map[string]bool{}
	var tables []string
	for rows.Next() {
		var name string
		var enabled, forced, policy bool
		if err := rows.Scan(&name, &enabled, &forced, &policy); err != nil {
			t.Fatal(err)
		}
		if !enabled || !forced || !policy {
			exempt[name] = true
			continue
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) < 30 {
		t.Fatalf("only %d RLS tables: %v", len(tables), tables)
	}
	// Tables with tenant_id but no RLS are a deliberate, short list (system-wide queues and logs
	// filtered in code); anything else is a missing policy.
	// memberships / user_invitations / user_sessions are read before a tenant is known (login, invite
	// acceptance).
	allowed := map[string]bool{"audit_events": true, "jobs": true, "memberships": true, "tenants": true,
		"user_invitations": true, "user_sessions": true}
	for name := range exempt {
		if !allowed[name] {
			t.Errorf("table %s has tenant_id but no forced RLS policy", name)
		}
	}

	insert := `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at)
		VALUES ($1,$2,$3,$1,100,'INR','created','automatic',now() + interval '1 hour')`
	if err := d.System(ctx, func(tx db.Tx) error {
		for _, r := range [][3]string{{"pay_rls_1", "ten_rls_a", "test"}, {"pay_rls_2", "ten_rls_b", "test"}, {"pay_rls_3", "ten_rls_a", "live"}} {
			if _, err := tx.Exec(ctx, insert, r[0], r[1], r[2]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sandbox_clocks (tenant_id, offset_seconds) VALUES ('ten_rls_a', 60)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO customers (id, tenant_id, environment) VALUES ('cus_rls_1','ten_rls_a','test')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, `SELECT count(*) FROM payments`).Scan(&n) }); err != nil || n != 3 {
		t.Fatalf("seeded rows visible to system scope: %d %v", n, err)
	}

	// Raw SQL on a pooled connection: no app.tenant_id, no bypass → nothing on any tenant table.
	var role string
	var super, bypass bool
	if err := d.Pool.QueryRow(ctx, `SELECT current_user, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).
		Scan(&role, &super, &bypass); err != nil || super || bypass {
		t.Fatalf("test role %s super=%v bypassrls=%v %v", role, super, bypass, err)
	}
	for _, tbl := range tables {
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM `+tbl).Scan(&n); err != nil || n != 0 {
			t.Errorf("SELECT from %s without app.tenant_id: %d rows, %v", tbl, n, err)
		}
	}
	// Writes are refused too (WITH CHECK).
	if _, err := d.Pool.Exec(ctx, insert, "pay_rls_4", "ten_rls_a", "test"); err == nil {
		t.Fatal("insert without tenant context succeeded")
	}
	if tag, err := d.Pool.Exec(ctx, `UPDATE payments SET description = 'x'`); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("update without tenant context: %v %v", tag, err)
	}

	// A transaction that sets only part of the context sees nothing either.
	for name, q := range map[string]string{
		"tenant without environment": `SELECT set_config('app.tenant_id', 'ten_rls_a', true)`,
		"environment without tenant": `SELECT set_config('app.environment', 'test', true)`,
		"bypass off":                 `SELECT set_config('app.bypass_rls', 'off', true)`,
		"empty tenant":               `SELECT set_config('app.tenant_id', '', true), set_config('app.environment', 'test', true)`,
	} {
		tx, err := d.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM payments`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d rows %v", name, n, err)
		}
		_ = tx.Rollback(ctx)
	}
	// Control: with the full context the tenant sees exactly its rows of that environment. The
	// filter names both tenants (the tenant guard wants a tenant_id parameter), so excluding
	// ten_rls_b's row and the live row is still left to row-level security.
	if err := d.TenantRead(ctx, db.Scope{TenantID: "ten_rls_a", Environment: "test"}, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE tenant_id = ANY($1)`, []string{"ten_rls_a", "ten_rls_b"}).Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("scoped read: %d %v", n, err)
	}
	// Tables without an environment column (sandbox_clocks: one clock per tenant) are isolated by
	// tenant only.
	for tenant, want := range map[string]int{"ten_rls_a": 1, "ten_rls_b": 0} {
		if err := d.TenantRead(ctx, db.Scope{TenantID: tenant, Environment: "live"}, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM sandbox_clocks WHERE tenant_id = ANY($1)`, []string{"ten_rls_a", "ten_rls_b"}).Scan(&n)
		}); err != nil || n != want {
			t.Fatalf("sandbox_clocks seen by %s: %d %v, want %d", tenant, n, err, want)
		}
	}
}
