package retention

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestPurge(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, q, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := d.System(ctx, func(tx db.Tx) error { return tx.QueryRow(ctx, q).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tenant := testdb.SeedTenant(t, d, "ten_ret")
	now := time.Now().UTC()
	old, fresh := now.AddDate(0, 0, -8), now.Add(-time.Hour)

	// request_logs: 7 rows past retention, 1 fresh. A batch size of 3 forces several batches.
	for i := range 8 {
		at := old
		if i == 7 {
			at = fresh
		}
		exec(`INSERT INTO request_logs (id, tenant_id, environment, method, path, status, duration_ms, created_at)
			VALUES ($1,$2,'test','GET','/v1/payments',200,1,$3)`, ids.New("req_"), tenant, at)
	}
	// Rollups: minute rows expire after 7 days, hour rows after 25 months.
	for _, r := range []struct {
		gran string
		at   time.Time
	}{{"minute", old}, {"minute", fresh}, {"hour", old}, {"hour", now.AddDate(0, -26, 0)}, {"day", now.AddDate(0, -26, 0)}} {
		exec(`INSERT INTO analytics_rollups (tenant_id, environment, granularity, bucket, kind, currency)
			VALUES ($1,'test',$2,$3,'attempt','INR')`, tenant, r.gran, r.at)
	}
	// Reconciliation: an old completed run with a resolved and an open item, and an old record.
	conn := ids.New(ids.Connection)
	exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ($1,$2,'test','sandbox','S','active','{}','{INR}')`, conn, tenant)
	ancient := now.AddDate(-3, 0, 0)
	run1, run2 := ids.New(ids.ReconRun), ids.New(ids.ReconRun)
	for _, r := range []string{run1, run2} {
		exec(`INSERT INTO reconciliation_runs (id, tenant_id, environment, connection_id, source, period_start, period_end, status, created_at)
			VALUES ($1,$2,'test',$3,'provider_api',$4::date,$4::date,'completed',$5)`, r, tenant, conn, ancient, ancient)
	}
	exec(`INSERT INTO reconciliation_items (id, tenant_id, environment, run_id, outcome, details, status, created_at)
		VALUES ($1,$2,'test',$3,'matched','{}','resolved',$5), ($4,$2,'test',$6,'amount_mismatch','{}','open',$5)`,
		ids.New(ids.ReconItem), tenant, run1, ids.New(ids.ReconItem), ancient, run2)
	exec(`INSERT INTO recon_records (tenant_id, environment, connection_id, source, source_key, kind, amount, currency, created_at)
		VALUES ($1,'test',$2,'provider_txn','k1','payment',1,'INR',$3), ($1,'test',$2,'provider_txn','k2','payment',1,'INR',now())`,
		tenant, conn, ancient)
	// Routing counters serve the current day's caps only.
	for slot, at := range []time.Time{now, now.AddDate(0, 0, -9), now.AddDate(0, 0, -10)} {
		exec(`INSERT INTO routing_counter_shards (tenant_id, environment, day, connection_id, slot) VALUES ($1,'test',$2::timestamptz::date,$3,$4)`,
			tenant, at, conn, slot)
		exec(`INSERT INTO routing_currency_counters (tenant_id, environment, day, connection_id, currency, slot) VALUES ($1,'test',$2::timestamptz::date,$3,'INR',$4)`,
			tenant, at, conn, slot)
		exec(`INSERT INTO routing_counters (tenant_id, environment, day, connection_id) VALUES ($1,'test',$2::timestamptz::date,$3)`, tenant, at, conn)
	}
	// Velocity counters: the longest rule window is 24 hours.
	exec(`INSERT INTO velocity_events (tenant_id, environment, dimension, key_hash, amount, currency, at)
		SELECT $1,'test','ip','k',1,'INR',at FROM unnest($2::timestamptz[]) at`, tenant,
		[]time.Time{now, now.Add(-23 * time.Hour), old, old, old, old})
	// Sandbox webhooks: delivered long ago (purged), and live-environment rows are never touched.
	for _, envName := range []string{"test", "live"} {
		exec(`INSERT INTO sandbox_webhooks (tenant_id, environment, connection_id, object_id, body, deliver_at, delivered_at, created_at)
			VALUES ($1,$2,$3,'o','{}',$4,$4,$4)`, tenant, envName, conn, now.AddDate(0, 0, -40))
	}

	s := New(d, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	s.Config.BatchSize = 3
	rep, err := s.Purge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"request_logs": 7, "analytics_rollups_minute": 1, "analytics_rollups": 2, "recon_records": 1,
		"reconciliation_items": 1, "reconciliation_runs": 1, "sandbox_webhooks": 1,
		"routing_currency_counters": 2, "routing_counter_shards": 2, "routing_counters": 2, "velocity_events": 4}
	for k, v := range want {
		if rep[k] != v {
			t.Errorf("%s purged %d, want %d (report %v)", k, rep[k], v, rep)
		}
	}
	if n := count(`SELECT count(*) FROM request_logs`); n != 1 {
		t.Errorf("request_logs left %d", n)
	}
	if n := count(`SELECT count(*) FROM reconciliation_items WHERE status='open'`); n != 1 {
		t.Errorf("open items must be kept: %d", n)
	}
	if n := count(`SELECT count(*) FROM reconciliation_runs`); n != 1 {
		t.Errorf("runs left %d (the run with an open item stays)", n)
	}
	if n := count(`SELECT count(*) FROM sandbox_webhooks WHERE environment='live'`); n != 1 {
		t.Errorf("live sandbox rows touched")
	}
	// A second sweep finds nothing.
	rep, err = s.Purge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range rep {
		if v != 0 && k != "user_sessions" && k != "idempotency_records" {
			t.Errorf("second sweep purged %d %s", v, k)
		}
	}
}
