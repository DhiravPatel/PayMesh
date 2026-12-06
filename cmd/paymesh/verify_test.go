package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// syntheticPayments is the dataset size of TestInvariantsSyntheticDataset: the roadmap's
// phase 4 exit criterion uses 1M payments (PAYMESH_TEST_FULL=1); the default run uses 100k.
func syntheticPayments() int {
	if os.Getenv("PAYMESH_TEST_FULL") == "1" {
		return 1_000_000
	}
	return 100_000
}

// synthesize generates n payments consistent with 03 §3.15, with attempts, routing decisions,
// refunds, outbox events and inbound webhooks. Payment categories by i % 20:
//
//	0–11 succeeded · 12–13 failed · 14 requires_customer_action · 15 expired · 16 authorized
//	17 succeeded with a duplicate capture (refunded automatically, outside the payment totals)
//	18 succeeded after failover (attempt 1 failed on connection A, attempt 2 on B) · 19 cancelled
//
// Each payment has its latest event in the outbox (older ones are past retention).
// Captured payments get a succeeded refund of amount/2 when i%3=0, a reserved
// (pending/processing/unknown) refund of amount/4 when i%5=0 and a failed one when i%7=0.
func synthesize(ctx context.Context, d *db.DB, tenant string, n int) error {
	stmts := []string{
		`SET LOCAL statement_timeout = 0`,
		`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
			VALUES ('conn_syn_a', $1, 'test', 'sandbox', 'A', 'active', '{}', '{INR}'),
			       ('conn_syn_b', $1, 'test', 'sandbox', 'B', 'active', '{}', '{INR}')`,
		`CREATE TEMP TABLE syn ON COMMIT DROP AS
			SELECT i, 1000 + (i % 9000) * 10 AS amount,
				CASE WHEN i % 20 <= 11 OR i % 20 IN (17, 18) THEN 'succeeded' WHEN i % 20 IN (12, 13) THEN 'failed'
				     WHEN i % 20 = 14 THEN 'requires_customer_action' WHEN i % 20 = 15 THEN 'expired'
				     WHEN i % 20 = 16 THEN 'authorized' ELSE 'cancelled' END AS status
			FROM generate_series(1, $1::int) i`,
		`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, amount_capturable,
				amount_captured, amount_refunded, amount_refund_pending, current_attempt_id, attempt_count, expires_at)
			SELECT 'pay_syn_' || i, $1, 'test', 'ord_' || i, amount, 'INR', status,
				CASE WHEN status = 'authorized' THEN 'manual' ELSE 'automatic' END,
				CASE WHEN status = 'authorized' THEN amount ELSE 0 END,
				CASE WHEN status = 'succeeded' THEN amount ELSE 0 END,
				CASE WHEN status = 'succeeded' AND i % 3 = 0 THEN amount / 2 ELSE 0 END,
				CASE WHEN status = 'succeeded' AND i % 5 = 0 THEN amount / 4 ELSE 0 END,
				CASE WHEN i % 20 = 18 THEN 'att_syn_' || i || '_2' ELSE 'att_syn_' || i || '_1' END,
				CASE WHEN i % 20 IN (17, 18) THEN 2 ELSE 1 END, now() + interval '1 hour'
			FROM syn`,
		`INSERT INTO routing_decisions (id, tenant_id, environment, payment_id, inputs, result)
			SELECT 'rd_syn_' || i, $1, 'test', 'pay_syn_' || i, '{}', '{}' FROM syn`,
		`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
				routing_decision_id, provider_reference, amount, currency, status, amount_captured)
			SELECT 'att_syn_' || i || '_1', 'pay_syn_' || i, $1, 'test', 1, 'conn_syn_a', 'sandbox', '1.0.0', 'rd_syn_' || i,
				'ref_' || i || '_1', amount, 'INR',
				CASE WHEN i % 20 = 18 THEN 'failed' WHEN status = 'requires_customer_action' THEN 'requires_action' ELSE status END,
				CASE WHEN status = 'succeeded' AND i % 20 <> 18 THEN amount ELSE 0 END
			FROM syn`,
		`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
				routing_decision_id, provider_reference, amount, currency, status, amount_captured, duplicate_capture)
			SELECT 'att_syn_' || i || '_2', 'pay_syn_' || i, $1, 'test', 2, 'conn_syn_b', 'sandbox', '1.0.0', 'rd_syn_' || i,
				'ref_' || i || '_2', amount, 'INR', 'succeeded', amount, i % 20 = 17
			FROM syn WHERE i % 20 IN (17, 18)`,
		// Refunds on the primary captured attempt.
		`INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status, provider_reference)
			SELECT 'rfd_syn_' || i || '_' || k, $1, 'test', 'pay_syn_' || i,
				'att_syn_' || i || CASE WHEN i % 20 = 18 THEN '_2' ELSE '_1' END,
				CASE WHEN i % 20 = 18 THEN 'conn_syn_b' ELSE 'conn_syn_a' END,
				CASE k WHEN 'a' THEN amount / 2 ELSE amount / 4 END, 'INR',
				CASE k WHEN 'a' THEN 'succeeded' WHEN 'c' THEN 'failed'
				       ELSE (ARRAY['pending','processing','unknown'])[1 + i % 3] END,
				'rref_' || i || '_' || k
			FROM syn CROSS JOIN (VALUES ('a', 3), ('b', 5), ('c', 7)) v(k, m)
			WHERE status = 'succeeded' AND i % m = 0`,
		// The duplicate capture refunded in full (origin duplicate_auto).
		`INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status,
				provider_reference, origin)
			SELECT 'rfd_syn_' || i || '_dup', $1, 'test', 'pay_syn_' || i, 'att_syn_' || i || '_2', 'conn_syn_b', amount, 'INR',
				'succeeded', 'rref_' || i || '_dup', 'duplicate_auto'
			FROM syn WHERE i % 20 = 17`,
		`INSERT INTO outbox_events (id, tenant_id, environment, type, object_type, object_id, sequence, payload)
			SELECT 'evt_syn_' || i, $1, 'test', 'payment.' || CASE status WHEN 'requires_customer_action' THEN 'requires_action'
				ELSE status END, 'payment', 'pay_syn_' || i, 2, '{}'
			FROM syn`,
		`INSERT INTO inbound_webhooks (tenant_id, environment, connection_id, dedupe_key, status)
			SELECT $1, 'test', CASE WHEN i % 20 = 18 THEN 'conn_syn_b' ELSE 'conn_syn_a' END, 'sbxevt_' || i, 'processed'
			FROM syn WHERE status = 'succeeded'`,
	}
	return d.System(ctx, func(tx db.Tx) error {
		for _, q := range stmts {
			var args []any
			switch {
			case strings.Contains(q, "generate_series"):
				args = []any{n}
			case strings.Contains(q, "$1"):
				args = []any{tenant}
			}
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `ANALYZE`)
		return err
	})
}

// runChecker runs checkInvariants and returns the number of failed invariants and its output.
func runChecker(t *testing.T, d *db.DB) (int, string) {
	t.Helper()
	return runCheckerWithin(t, d, defaultCheckTimeout)
}

func runCheckerWithin(t *testing.T, d *db.DB, timeout time.Duration) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	n, cerr := checkInvariantsWithin(context.Background(), d, timeout)
	os.Stdout = saved
	_ = w.Close()
	text := <-out
	if cerr != nil {
		t.Fatal(cerr)
	}
	return n, text
}

// The checker is a batch job over whole tables: each check runs read-only under its own time
// limit, not the pool's statement timeout (15 s by default), which a 1M-payment database
// exceeded for INV-02 and INV-06.
func TestInvariantChecksUseTheirOwnTimeLimitReadOnly(t *testing.T) {
	base := testdb.New(t)
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{URL: base.Pool.Config().ConnConfig.ConnString(), MaxConns: 2, StatementTimeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	saved := invariants
	t.Cleanup(func() { invariants = saved })

	invariants = []invariant{{"INV-T1", "slower than the pool's statement timeout", `SELECT 0 FROM pg_sleep(0.6)`}}
	if failed, out := runCheckerWithin(t, d, time.Minute); failed != 0 {
		t.Fatalf("a check slower than the pool timeout failed under a 1 min limit:\n%s", out)
	}
	if failed, out := runCheckerWithin(t, d, 100*time.Millisecond); failed != 1 || !strings.Contains(out, "statement timeout") {
		t.Fatalf("the per-check limit was not applied (%d failed):\n%s", failed, out)
	}
	invariants = []invariant{{"INV-T2", "writes", `WITH x AS (UPDATE tenants SET name = name RETURNING 1) SELECT count(*) - count(*) FROM x`}}
	if failed, out := runCheckerWithin(t, d, time.Minute); failed != 1 || !strings.Contains(out, "read-only transaction") {
		t.Fatalf("a check could write (%d failed):\n%s", failed, out)
	}
}

// Roadmap phase 4 exit criterion: the invariants checker (paymesh verify invariants, 03 §3.15)
// is clean on a synthetic consistent dataset (1M payments with PAYMESH_TEST_FULL=1, 100k by
// default) and detects deliberately injected violations.
func TestInvariantsSyntheticDataset(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_syn")
	other := testdb.SeedTenant(t, d, "ten_syn_other")
	n := syntheticPayments()

	start := time.Now()
	if err := synthesize(ctx, d, tenant, n); err != nil {
		t.Fatal(err)
	}
	generated := time.Since(start)
	var payments, attempts, refunds int64
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM payments), (SELECT count(*) FROM payment_attempts),
			(SELECT count(*) FROM refunds)`).Scan(&payments, &attempts, &refunds)
	}); err != nil {
		t.Fatal(err)
	}
	if payments != int64(n) {
		t.Fatalf("generated %d payments, want %d", payments, n)
	}

	start = time.Now()
	failed, out := runChecker(t, d)
	checked := time.Since(start)
	t.Logf("synthetic dataset: %d payments, %d attempts, %d refunds generated in %s; invariants checked in %s",
		payments, attempts, refunds, generated.Round(time.Millisecond), checked.Round(time.Millisecond))
	if failed != 0 || strings.Contains(out, "FAIL") || strings.Contains(out, "ERROR") {
		t.Fatalf("checker not clean on a consistent dataset (%d failed):\n%s", failed, out)
	}
	if got := strings.Count(out, "  ok    "); got != len(invariants) {
		t.Fatalf("%d of %d checks reported ok:\n%s", got, len(invariants), out)
	}

	// Inject one violation per invariant, as a broken restore or manual SQL would: the
	// constraints that normally prevent them are dropped first.
	inject := []struct{ id, sql string }{
		{"INV-02", `DO $$ DECLARE c text; BEGIN
			SELECT conname INTO c FROM pg_constraint WHERE conrelid = 'payments'::regclass AND contype = 'c'
				AND pg_get_constraintdef(oid) LIKE '%amount_refund_pending%';
			EXECUTE format('ALTER TABLE payments DROP CONSTRAINT %I', c);
			UPDATE payments SET amount_refund_pending = amount_captured + 1 WHERE id = 'pay_syn_1'; END $$`},
		{"INV-03", `DROP INDEX one_primary_success_per_payment;
			UPDATE payment_attempts SET status = 'succeeded' WHERE id = 'att_syn_18_1'`},
		{"INV-04", `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
				VALUES ('conn_syn_other', '` + other + `', 'test', 'sandbox', 'Other', 'active', '{}', '{INR}');
			UPDATE payment_attempts SET connection_id = 'conn_syn_other' WHERE id = 'att_syn_2_1'`},
		{"INV-07", `ALTER TABLE payments DISABLE TRIGGER trg_payments_immutable`},
		{"INV-09", `UPDATE payment_attempts SET routing_decision_id = 'rd_missing' WHERE id = 'att_syn_3_1'`},
	}
	for _, x := range inject {
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, x.sql); return err }); err != nil {
			t.Fatalf("inject %s: %v", x.id, err)
		}
	}
	failed, out = runChecker(t, d)
	// INV-02 is violated twice: the cap, and the bookkeeping (pending no longer matches the refunds).
	if failed != len(inject)+1 {
		t.Fatalf("checker reported %d failed invariants, want %d:\n%s", failed, len(inject)+1, out)
	}
	for _, x := range inject {
		if !strings.Contains(out, "FAIL  "+x.id) {
			t.Errorf("injected %s not detected:\n%s", x.id, out)
		}
	}
	if strings.Count(out, "FAIL  INV-02") != 2 {
		t.Errorf("INV-02 cap and bookkeeping not both reported:\n%s", out)
	}
}
