package testdb

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
)

func TestGuardReferencedTables(t *testing.T) {
	g := NewTenantGuard()
	for _, tb := range []string{"payments", "payment_attempts", "refunds", "outbox_events"} {
		g.tables[tb] = true
	}
	cases := map[string][]string{
		`SELECT id FROM payments WHERE id = $1`:                                                 {"payments"},
		`select a.id from payment_attempts a join refunds r on r.attempt_id = a.id`:             {"payment_attempts", "refunds"},
		`UPDATE public.payments SET status = 'x' WHERE id = $1`:                                 {"payments"},
		`INSERT INTO outbox_events (id) VALUES ($1)`:                                            {"outbox_events"},
		`DELETE FROM refunds USING payments WHERE refunds.payment_id = payments.id`:             {"payments", "refunds"},
		`SELECT 1 FROM payments p, refunds r`:                                                   {"payments", "refunds"},
		`SELECT 'from payments' AS label FROM tenants`:                                          nil, // string literal
		`SELECT extract(epoch FROM created_at) FROM tenants -- from payments`:                   nil, // comment
		`SELECT id FROM tenants WHERE id = $1 /* JOIN refunds */`:                               nil,
		`SELECT set_config('app.tenant_id', $1, true), set_config('app.environment', $2, true)`: nil,
	}
	for sql, want := range cases {
		if got := g.referenced(sql); !slices.Equal(got, want) && (len(got) != 0 || len(want) != 0) {
			t.Errorf("referenced(%q) = %v, want %v", sql, got, want)
		}
	}
	if !bindsValue([]any{"x", []string{"a", "ten_1"}}, "ten_1") || !bindsValue([]any{pgx.NamedArgs{"t": "ten_1"}}, "ten_1") ||
		bindsValue([]any{"ten_10", []byte("ten_1")}, "ten_1") {
		t.Fatal("bindsValue")
	}
}

// TST-TEN-003 (hook): the test-only interceptor fails statements on tenant tables that lack a
// tenant_id bound parameter in tenant scopes, and leaves system scopes alone.
func TestTenantGuardRejectsUnscopedStatements(t *testing.T) {
	d, g := NewGuarded(t)
	g.Reject = true // this test checks rejection, also under PAYMESH_TEST_TENANT_GUARD=report
	ctx := context.Background()
	SeedTenant(t, d, "ten_ga")
	SeedTenant(t, d, "ten_gb")
	if !slices.Contains(g.Tables(), "payments") || !slices.Contains(g.Tables(), "secrets") || slices.Contains(g.Tables(), "tenants") {
		t.Fatalf("guarded tables: %v", g.Tables())
	}
	insert := `INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at)
		VALUES ($1,$2,'test',$1,100,'INR','created','automatic',now() + interval '1 hour')`
	if err := d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, insert, "pay_ga", "ten_ga"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, insert, "pay_gb", "ten_gb")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sa := db.Scope{TenantID: "ten_ga", Environment: "test"}

	// Allowed: tenant predicate bound to the scope's tenant.
	var n int
	if err := d.TenantRead(ctx, sa, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE tenant_id = $1 AND environment = $2`, sa.TenantID, sa.Environment).Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("scoped query: %d %v", n, err)
	}
	if len(g.Violations()) != 0 {
		t.Fatalf("false positive: %v", g.Violations())
	}

	reject := func(name string, fn func(tx db.Tx) error, scoped func(context.Context, func(db.Tx) error) error) {
		t.Helper()
		g.Reset()
		err := scoped(ctx, fn)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: statement not rejected: %v", name, err)
		}
		if len(g.Violations()) != 1 {
			t.Fatalf("%s: violations %v", name, g.Violations())
		}
	}
	tenant := func(ctx context.Context, fn func(db.Tx) error) error { return d.Tenant(ctx, sa, fn) }
	read := func(ctx context.Context, fn func(db.Tx) error) error { return d.TenantRead(ctx, sa, fn) }
	switched := func(ctx context.Context, fn func(db.Tx) error) error {
		return d.System(ctx, func(tx db.Tx) error {
			if err := db.SetScope(ctx, tx, sa); err != nil {
				return err
			}
			return fn(tx)
		})
	}
	reject("no tenant_id", func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE id = $1`, "pay_ga").Scan(&n)
	}, read)
	reject("tenant_id bound to another tenant", func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE tenant_id = $1`, "ten_gb").Scan(&n)
	}, read)
	reject("tenant_id as a literal, not a parameter", func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE tenant_id = 'ten_ga'`).Scan(&n)
	}, read)
	reject("update without tenant_id", func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE payments SET description = 'x' WHERE id = $1`, "pay_ga")
		return err
	}, tenant)
	reject("system transaction switched to a tenant", func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM payments WHERE id = $1`, "pay_ga")
		return err
	}, switched)
	reject("batch", func(tx db.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`SELECT count(*) FROM payments WHERE tenant_id = $1`, sa.TenantID)
		b.Queue(`SELECT count(*) FROM payment_attempts WHERE payment_id = $1`, "pay_ga")
		return tx.SendBatch(ctx, b).Close()
	}, tenant)
	// API keys and request logs also need the scope's environment (a test key must not see
	// live ones on a connection that bypasses RLS).
	reject("api_keys without environment", func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM api_keys WHERE tenant_id = $1`, sa.TenantID).Scan(&n)
	}, read)
	reject("request_logs with another environment", func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM request_logs WHERE tenant_id = $1 AND environment = $2`, sa.TenantID, "live").Scan(&n)
	}, read)
	g.Reset()
	if err := d.TenantRead(ctx, sa, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM request_logs l LEFT JOIN api_keys k ON k.id = l.api_key_id
			WHERE l.tenant_id = $1 AND l.environment = $2`, sa.TenantID, sa.Environment).Scan(&n)
	}); err != nil || len(g.Violations()) != 0 {
		t.Fatalf("environment-scoped query: %v %v", err, g.Violations())
	}
	g.Reset()

	// Rejected statements never reached the server.
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM payments WHERE description = 'x'`).Scan(&n)
	}); err != nil || n != 0 {
		t.Fatalf("a rejected update ran: %d %v", n, err)
	}
	// System scope spans tenants legitimately: not checked.
	if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, `SELECT count(*) FROM payments`).Scan(&n) }); err != nil || n != 2 {
		t.Fatalf("system query: %d %v", n, err)
	}
	// The connection is back to unscoped after commit: a pool-level statement is not checked.
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM payments`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("pool query without scope (RLS hides every row): %d %v", n, err)
	}
	if len(g.Violations()) != 0 {
		t.Fatalf("unexpected violations: %v", g.Violations())
	}
}
