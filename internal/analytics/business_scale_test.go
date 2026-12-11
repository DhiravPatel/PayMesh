package analytics

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

// TestBusinessAnalyticsScale times the business analytics over a year of payments. It runs only with
// PAYMESH_ANALYTICS_SCALE set to the number of payments (for example 500000).
func TestBusinessAnalyticsScale(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("PAYMESH_ANALYTICS_SCALE"))
	if n <= 0 {
		t.Skip("set PAYMESH_ANALYTICS_SCALE to the number of payments")
	}
	d := testdb.New(t)
	e := &env{t: t, ctx: context.Background(), d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_scale"), Environment: "test"},
		s: New(d, nil), conn: ids.New(ids.Connection)}
	e.exec(`UPDATE tenants SET timezone = 'Asia/Kolkata', default_currency = 'INR' WHERE id = $1`, e.sc.TenantID)
	e.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ($1,$2,$3,'sandbox','S','active','{"upi":["intent"]}','{INR}')`, e.conn, e.sc.TenantID, e.sc.Environment)
	seed := func(q string, args ...any) {
		t.Helper()
		if err := d.System(e.ctx, func(tx db.Tx) error {
			if _, err := tx.Exec(e.ctx, `SET LOCAL statement_timeout = 0`); err != nil {
				return err
			}
			_, err := tx.Exec(e.ctx, q, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Another account's payments share the tables.
	other := testdb.SeedTenant(t, d, "ten_scale_other")
	now := time.Now().UTC()
	start := time.Now()
	for _, tenant := range []string{e.sc.TenantID, other} {
		seed(`INSERT INTO customers (id, tenant_id, environment, created_at)
			SELECT 'cus_s' || $1 || i, $1, 'test', $2::timestamptz - interval '400 days' FROM generate_series(1, $3::int / 20) i`, tenant, now, n)
		seed(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, method_type,
				selected_connection_id, attempt_count, expires_at, created_at, amount_captured, customer_id, current_attempt_id)
			SELECT 'pay_s' || $1 || i, $1, 'test', 'o' || i, 1000 + i % 9000, 'INR',
				(ARRAY['succeeded','succeeded','succeeded','failed','expired'])[1 + i % 5], 'automatic',
				(ARRAY['upi','card','netbanking','wallet'])[1 + i % 4], $2, 1 + (i % 7 = 0)::int,
				$3::timestamptz - (i % 365) * interval '1 day' - (i % 1440) * interval '1 minute',
				$3::timestamptz - (i % 365) * interval '1 day' - (i % 1440) * interval '1 minute',
				CASE WHEN i % 5 < 3 THEN 1000 + i % 9000 ELSE 0 END,
				CASE WHEN i % 3 > 0 THEN 'cus_s' || $1 || (1 + i % ($4::int / 20)) END, 'att_s' || $1 || i
			FROM generate_series(1, $4::int) i`, tenant, e.conn, now, n)
		seed(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
				routing_decision_id, provider_reference, amount, currency, method_type, status, method_details, created_at)
			SELECT current_attempt_id, id, tenant_id, environment, 1, $2, 'sandbox', '1', 'rd', current_attempt_id, amount, currency, method_type,
				status, CASE WHEN method_type = 'card' THEN '{"card_network":"visa"}'::jsonb ELSE '{"upi_app":"gpay"}'::jsonb END, created_at
			FROM payments WHERE tenant_id = $1`, tenant, e.conn)
	}
	seed(`ANALYZE`)
	t.Logf("seeded %d payments per account in %s", n, time.Since(start).Round(time.Millisecond))
	from, to := now.AddDate(-1, 0, 0), now
	timed := func(name string, fn func() error) {
		t.Helper()
		s := time.Now()
		if err := fn(); err != nil {
			t.Fatal(name, err)
		}
		t.Logf("%-28s %s", name, time.Since(s).Round(time.Millisecond))
	}
	p := BusinessParams{From: from, To: to, Interval: "month"}
	timed("revenue (year, monthly)", func() error { _, err := e.s.Revenue(e.ctx, e.sc, p); return err })
	p30 := BusinessParams{From: now.AddDate(0, 0, -30), To: now}
	timed("revenue (30 days, daily)", func() error { _, err := e.s.Revenue(e.ctx, e.sc, p30); return err })
	for _, dim := range []string{"method", "source", "card_network", "weekday_hour", "failure_code"} {
		timed("breakdown "+dim+" (year)", func() error { _, err := e.s.Breakdown(e.ctx, e.sc, dim, p); return err })
	}
	timed("customers (year)", func() error { _, err := e.s.Customers(e.ctx, e.sc, p); return err })
	timed("customers (30 days)", func() error { _, err := e.s.Customers(e.ctx, e.sc, p30); return err })
	timed("funnel (year)", func() error { _, err := e.s.Funnel(e.ctx, e.sc, from, to); return err })
}
