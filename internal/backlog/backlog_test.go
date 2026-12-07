package backlog

import (
	"context"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/metrics/metricstest"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestSampler(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	ten := testdb.SeedTenant(t, d, "ten_backlog")
	exec := func(q string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	r := metrics.NewRegistry()
	s := &Sampler{DB: d, Kinds: []string{"known"}, Providers: []string{"sandbox"}, Registry: r, Log: slog.New(slog.DiscardHandler),
		Timeout: 300 * time.Millisecond, now: func() time.Time { return now }}
	s.Register()
	const errs = "paymesh_metric_sample_errors_total"
	check := func(what string, want map[string]float64) {
		t.Helper()
		got := metricstest.Samples(t, r)
		maps.DeleteFunc(got, func(k string, v float64) bool { return strings.HasPrefix(k, errs) && v == 0 })
		// The lag grows while the test runs.
		if v := got[metrics.OutboxLagSeconds]; v > 90 && v < 120 {
			got[metrics.OutboxLagSeconds] = 90
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", what, got, want)
		}
	}
	check("before the first sample", map[string]float64{})

	idle := map[string]float64{`paymesh_jobs_pending{kind="known"}`: 0, `paymesh_attempts_unknown{provider="sandbox"}`: 0,
		"paymesh_outbox_lag_seconds": 0, "paymesh_webhook_dlq_size": 0}
	s.Once(ctx)
	check("idle", idle)

	// Due and waiting (also after a lost lease) counts; scheduled, running and dead jobs do not.
	exec(`INSERT INTO jobs (payload, kind, run_at, claimed_until, failed_at) VALUES
		('{}', 'busy', now() - interval '1 minute', NULL, NULL), ('{}', 'busy', now() - interval '1 minute', now() - interval '1 second', NULL),
		('{}', 'busy', now() + interval '1 hour', NULL, NULL), ('{}', 'busy', now() - interval '1 minute', now() + interval '1 minute', NULL),
		('{}', 'busy', now() - interval '1 minute', NULL, now())`)
	exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ('conn_x',$1,'test','sandbox','Sandbox','active','{}','{INR}')`, ten)
	for _, a := range []struct{ adapter, status, next string }{{"razorpay", "unknown", "now()"}, {"razorpay", "unknown", "now()"},
		{"sandbox", "processing", "now()"}, {"sandbox", "unknown", "NULL"}} {
		exec(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
				routing_decision_id, provider_reference, amount, currency, status, next_status_check_at)
			VALUES ($1,$2,$3,'test',1,'conn_x',$4,'1','rd_test',$1,100,'INR',$5,`+a.next+`)`, ids.New(ids.Attempt), ids.New(ids.Payment), ten, a.adapter, a.status)
	}
	exec(`INSERT INTO outbox_events (id, tenant_id, environment, type, object_type, object_id, sequence, payload, created_at)
		VALUES ('evt_1',$1,'test','payment.succeeded','payment','pay_1',1,'{}', now() - interval '90 seconds')`, ten)
	exec(`INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, status, api_version)
		VALUES ('we_1',$1,'test','https://merchant.example/hook','{*}','active','2026-01-01')`, ten)
	exec(`INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status) VALUES ($1,'test','we_1','evt_1','dead')`, ten)
	s.Once(ctx)
	busy := map[string]float64{`paymesh_jobs_pending{kind="known"}`: 0, `paymesh_jobs_pending{kind="busy"}`: 2,
		`paymesh_attempts_unknown{provider="sandbox"}`: 0, `paymesh_attempts_unknown{provider="razorpay"}`: 2,
		"paymesh_outbox_lag_seconds": 90, "paymesh_webhook_dlq_size": 1}
	check("busy", busy)

	// A locked table: its gauge disappears, the others stay.
	lock, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(ctx, `LOCK TABLE jobs IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	s.Once(ctx)
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	locked := maps.Clone(busy)
	maps.DeleteFunc(locked, func(k string, _ float64) bool { return strings.HasPrefix(k, "paymesh_jobs_pending") })
	locked[errs+`{metric="paymesh_jobs_pending"}`] = 1
	check("jobs locked", locked)

	// Emptied labels disappear or go to 0.
	exec(`DELETE FROM jobs`)
	exec(`UPDATE payment_attempts SET status = 'failed' WHERE tenant_id = $1 AND environment = 'test'`, ten)
	exec(`UPDATE outbox_events SET dispatched_at = now() WHERE tenant_id = $1 AND environment = 'test'`, ten)
	exec(`UPDATE webhook_deliveries SET status = 'succeeded' WHERE tenant_id = $1 AND environment = 'test'`, ten)
	s.Once(ctx)
	idle[errs+`{metric="paymesh_jobs_pending"}`] = 1
	check("emptied", idle)

	now = now.Add(2 * time.Minute)
	check("sampler stopped", map[string]float64{errs + `{metric="paymesh_jobs_pending"}`: 1})
}

// The samples run every 15 s in every process: none may read a whole table.
func TestQueriesUseIndexes(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	s := &Sampler{DB: d, Registry: metrics.NewRegistry()}
	s.Register()
	for _, sm := range s.samples {
		var plan []string
		if err := d.System(ctx, func(tx db.Tx) error {
			// Small tables are always scanned whole: price that out, as their production size would.
			if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `EXPLAIN `+sm.query)
			if err != nil {
				return err
			}
			plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if p := strings.Join(plan, "\n"); strings.Contains(p, "Seq Scan") || !strings.Contains(p, "Index") {
			t.Errorf("%s:\n%s", sm.name, p)
		} else {
			t.Logf("%s:\n%s", sm.name, p)
		}
	}
}
