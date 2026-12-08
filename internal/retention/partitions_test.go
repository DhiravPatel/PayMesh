package retention

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/testdb"
)

// The worker keeps partitions of payments ready ahead of time, also when it connects as the
// application role, which may not create tables.
func TestPaymentPartitionsAreMaintained(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	partitions := func() (n int) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'payments'::regclass`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	month := func(i int) string {
		now := time.Now().UTC()
		return time.Date(now.Year(), now.Month()+time.Month(i), 1, 0, 0, 0, 0, time.UTC).Format("payments_y2006m01")
	}
	before := partitions()
	// The state some months after installation: only this month's partition exists.
	for i := 1; i <= 3; i++ {
		exec(`DROP TABLE ` + month(i))
	}
	r := jobs.NewRunner(d, 1, slog.Default())
	New(d, nil).Register(r)
	rctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(rctx) }()
	for end := time.Now().Add(20 * time.Second); partitions() != before && time.Now().Before(end); {
		exec(`UPDATE jobs SET run_at = now() WHERE kind = $1 AND claimed_until IS NULL AND run_at > now()`, JobPartitions) // due at noon otherwise
		time.Sleep(50 * time.Millisecond)
	}
	stop()
	<-done
	if n := partitions(); n != before {
		t.Fatalf("%d partitions after the job, want %d", n, before)
	}
	// The new ones have the keys, indexes and triggers of the others.
	var same bool
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT array_agg(pg_get_indexdef(i.indexrelid) ~ 'UNIQUE' ORDER BY i.indkey::text) FROM pg_index i WHERE i.indrelid = $1::regclass)
			= (SELECT array_agg(pg_get_indexdef(i.indexrelid) ~ 'UNIQUE' ORDER BY i.indkey::text) FROM pg_index i WHERE i.indrelid = $2::regclass)
			AND (SELECT count(*) FROM pg_trigger WHERE tgrelid = $1::regclass) = (SELECT count(*) FROM pg_trigger WHERE tgrelid = $2::regclass)
			AND (SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass) = (SELECT count(*) FROM pg_constraint WHERE conrelid = $2::regclass)`,
			month(0), month(2)).Scan(&same)
	}); err != nil || !same {
		t.Fatalf("new partitions differ from the ones migration 0001 made: %v %v", same, err)
	}

	// A month with payments in the default partition is skipped, the others are still made.
	tenant := testdb.SeedTenant(t, d, "ten_part")
	exec(`DROP TABLE ` + month(2))
	exec(`DROP TABLE ` + month(3))
	exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at, created_at)
		VALUES ($1,$2,'test','o1',1,'INR','created','automatic',now(), date_trunc('month', now()) + interval '2 months 1 day')`, ids.New(ids.Payment), tenant)
	if n, err := d.EnsurePartitions(ctx, 3); err != nil || n != 1 {
		t.Fatalf("created %d, %v", n, err)
	}

	// As a role without CREATE on the schema (a predefined one, so the test adds no roles).
	exec(`DROP TABLE ` + month(3))
	cfg, err := pgx.ParseConfig(testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = d.Pool.Config().ConnConfig.Database
	admin, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, `SET ROLE pg_read_all_stats`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `CREATE TABLE x ()`); err == nil {
		t.Skip("every role may create tables here (PostgreSQL 14 or older)")
	}
	var n int
	if err := admin.QueryRow(ctx, `SELECT pm_create_payment_partitions(3)`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("as a role that may not create tables: created %d, %v", n, err)
	}
}
