package analytics

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-4 }

func TestWilson(t *testing.T) {
	cases := []struct {
		k, n   int64
		lo, hi float64
	}{
		{5, 10, 0.236593, 0.763407},
		{90, 100, 0.825634, 0.944771},
		{0, 10, 0, 0.277533},
		{10, 10, 0.722467, 1},
		{0, 0, 0, 1},
		{12, 10, 0.722467, 1}, // clamped
	}
	for _, c := range cases {
		lo, hi := Wilson(c.k, c.n)
		if !near(lo, c.lo) || !near(hi, c.hi) {
			t.Errorf("Wilson(%d, %d) = [%f, %f], want [%f, %f]", c.k, c.n, lo, hi, c.lo, c.hi)
		}
	}
	if EnoughData(99) || !EnoughData(100) {
		t.Fatal("MinSample boundary")
	}
}

func TestPercentile(t *testing.T) {
	hist := make([]int64, HistBuckets)
	if _, ok := Percentile(hist, 0.5); ok {
		t.Fatal("empty histogram")
	}
	hist[LatencyBucket(150)] = 10 // [100, 200)
	if v, _ := Percentile(hist, 0.5); !near(v, 150) {
		t.Errorf("p50 = %f", v)
	}
	if v, _ := Percentile(hist, 1); !near(v, 200) {
		t.Errorf("p100 = %f", v)
	}
	hist[LatencyBucket(1200)] = 10 // [1000, 1500)
	if v, _ := Percentile(hist, 0.5); !near(v, 200) {
		t.Errorf("p50 two buckets = %f", v)
	}
	if v, _ := Percentile(hist, 0.95); !near(v, 1450) {
		t.Errorf("p95 = %f", v)
	}
	over := make([]int64, HistBuckets)
	over[LatencyBucket(90000)] = 3
	if v, ok := Percentile(over, 0.5); !ok || v != 60000 {
		t.Errorf("open bucket = %f", v)
	}
	for ms, want := range map[int64]int{0: 0, 4: 0, 5: 1, 99: 4, 100: 5, 59999: 19, 60000: 20} {
		if got := LatencyBucket(ms); got != want {
			t.Errorf("LatencyBucket(%d) = %d, want %d", ms, got, want)
		}
	}
}

type env struct {
	t    *testing.T
	ctx  context.Context
	d    *db.DB
	sc   db.Scope
	s    *Service
	conn string
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(e.ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) attempt(status, category string, amount int64, latency int, completed time.Time) {
	e.t.Helper()
	pay := ids.New(ids.Payment)
	payStatus := status
	if status == "unknown" {
		payStatus = "processing"
	}
	e.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, method_type,
			selected_connection_id, attempt_count, expires_at, created_at, amount_captured)
		VALUES ($1,$2,$3,$1,$4::bigint,'INR',$5::text,'automatic','upi',$6,1,$7,$7, CASE WHEN $5::text = 'succeeded' THEN $4::bigint ELSE 0 END)`,
		pay, e.sc.TenantID, e.sc.Environment, amount, payStatus, e.conn, completed)
	e.exec(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version,
			routing_decision_id, provider_reference, amount, currency, method_type, status, failure_category, latency_ms, completed_at,
			amount_captured)
		VALUES ($1,$2,$3,$4,1,$5,'sandbox','1','rd',$1,$6::bigint,'INR','upi',$7::text,NULLIF($8::text,''),$9,$10, CASE WHEN $7::text = 'succeeded' THEN $6::bigint ELSE 0 END)`,
		ids.New(ids.Attempt), pay, e.sc.TenantID, e.sc.Environment, e.conn, amount, status, category, latency, completed)
}

func TestRollupAndQueries(t *testing.T) {
	d := testdb.New(t)
	e := &env{t: t, ctx: context.Background(), d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_an"), Environment: "test"},
		s: New(d, nil), conn: ids.New(ids.Connection)}
	e.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, fees)
		VALUES ($1,$2,$3,'sandbox','Sandbox','active','{"upi":["intent"]}','{INR}','[{"method":"upi","percent_bps":200,"fixed":100}]')`,
		e.conn, e.sc.TenantID, e.sc.Environment)
	now := time.Now().UTC()
	at := now.Add(-10 * time.Minute)
	for range 8 {
		e.attempt("succeeded", "", 10000, 150, at) // fee 2% + 1.00 = 300
	}
	e.attempt("failed", "declined", 10000, 1200, at)
	e.attempt("failed", "customer_abandoned", 10000, 1200, at)
	// Ended within the lag: not yet folded in.
	e.attempt("succeeded", "", 10000, 150, now.Add(-30*time.Second))

	n, err := e.s.Rollup(e.ctx)
	if err != nil || n != 10 {
		t.Fatalf("rollup %d %v", n, err)
	}
	if n, err := e.s.Rollup(e.ctx); err != nil || n != 0 {
		t.Fatalf("second rollup %d %v (must be incremental)", n, err)
	}
	var rows int
	if err := d.System(e.ctx, func(tx db.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT count(*) FROM analytics_rollups`).Scan(&rows)
	}); err != nil || rows < 3 {
		t.Fatalf("rollup rows %d %v", rows, err)
	}

	sum, err := e.s.Summary(e.ctx, e.sc, SummaryParams{From: now.Add(-2 * time.Hour), To: now, GroupBy: []string{"connection", "method"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Rows) != 1 {
		t.Fatalf("rows %+v", sum.Rows)
	}
	r := sum.Rows[0]
	// Abandonment is excluded from the denominator: 8 / (8 + 1).
	if r.Attempts != 10 || r.Succeeded != 8 || r.Failed != 1 || r.Abandoned != 1 || r.Declined != 1 || r.ConnectionID != e.conn ||
		r.Provider != "sandbox" || r.Method != "upi" || r.Currency != "INR" {
		t.Fatalf("row %+v", r)
	}
	lo, hi := Wilson(8, 9)
	if !near(r.SuccessRate, 8.0/9) || !near(r.SuccessRateCI[0], lo) || !near(r.SuccessRateCI[1], hi) || r.EnoughData {
		t.Fatalf("rate %+v", r)
	}
	if r.AmountSucceeded != 80000 || r.EstimatedFees != 2400 {
		t.Fatalf("amounts %+v", r)
	}
	if r.LatencyP50 == nil || r.LatencyP95 == nil || *r.LatencyP50 < 100 || *r.LatencyP50 > 200 || *r.LatencyP95 < 1000 {
		t.Fatalf("latency p50 %v p95 %v", r.LatencyP50, r.LatencyP95)
	}

	ts, err := e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "success_rate", Interval: "hour", From: now.Add(-3 * time.Hour), To: now})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, p := range ts.Points {
		total += p.N
		if p.N > 0 && !near(p.Value, 8.0/9) {
			t.Errorf("point %+v", p)
		}
	}
	if total != 9 || len(ts.Points) < 3 {
		t.Fatalf("points %+v", ts.Points)
	}
	vol, err := e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "volume", Interval: "day", From: now.AddDate(0, 0, -2), To: now})
	if err != nil {
		t.Fatal(err)
	}
	var payments float64
	for _, p := range vol.Points {
		payments += p.Value
	}
	if payments != 11 {
		t.Fatalf("volume %+v", vol.Points)
	}
	if _, err := e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "success_rate", Interval: "minute", From: now.AddDate(0, 0, -5), To: now}); err == nil {
		t.Fatal("minute series over 5 days accepted")
	}

	e.exec(`INSERT INTO connection_health (tenant_id, environment, connection_id, method, breaker_state, opened_at, window_stats)
		VALUES ($1,$2,$3,'upi','open',now(),'{}')`, e.sc.TenantID, e.sc.Environment, e.conn)
	// 07 §7.2.3: endpoints PayMesh disabled automatically are surfaced to the owner on the
	// dashboard home; paused endpoints and other environments are not counted.
	for _, st := range []string{"disabled", "paused", "active"} {
		var reason *string
		if st == "disabled" {
			r := "no successful delivery for 3 days"
			reason = &r
		}
		e.exec(`INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, api_version, status, disabled_reason)
			VALUES ($1,$2,$3,'https://m.example/hooks','{payment.*}','2026-12-01',$4,$5)`,
			"we_ov_"+st, e.sc.TenantID, e.sc.Environment, st, reason)
	}
	other := "live"
	if e.sc.Environment == "live" {
		other = "test"
	}
	e.exec(`INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, api_version, status, disabled_reason)
		VALUES ('we_ov_other',$1,$2,'https://m.example/hooks','{payment.*}','2026-12-01','disabled','no successful delivery for 3 days')`,
		e.sc.TenantID, other)
	e.exec(`INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status, last_attempt_at)
		VALUES ($1,$2,'we_ov_active','evt_ov','failed',now()), ($1,$2,'we_ov_paused','evt_ov','dead',now())`, e.sc.TenantID, e.sc.Environment)
	ov, err := e.s.Overview(e.ctx, e.sc)
	if err != nil {
		t.Fatal(err)
	}
	if w := ov.WebhookHealth; w.Pending != 1 || w.DLQ != 1 || w.Failed24h != 2 {
		t.Fatalf("a retry and a dead letter: %+v", w)
	}
	if ov.Today.Currency != "INR" || len(ov.BreakersOpen) != 1 || ov.BreakersOpen[0].ConnectionID != e.conn {
		t.Fatalf("overview %+v", ov)
	}
	if ov.WebhookHealth.DisabledEndpoints != 1 {
		t.Fatalf("disabled endpoints %d, want 1", ov.WebhookHealth.DisabledEndpoints)
	}
	e.s.Breakers = func(context.Context, string, string) ([]BreakerState, error) { return []BreakerState{}, nil }
	if ov, err := e.s.Overview(e.ctx, e.sc); err != nil || len(ov.BreakersOpen) != 0 {
		t.Fatalf("injected breakers: %+v %v", ov, err)
	}

	// HTTP: scope check and group_by validation.
	mux := http.NewServeMux()
	e.s.Routes(mux)
	get := func(p *auth.Principal, url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
		rec := httptest.NewRecorder()
		contract.Handler(t, mux).ServeHTTP(rec, req)
		return rec
	}
	ro := &auth.Principal{Kind: auth.KindUser, TenantID: e.sc.TenantID, Environment: "test", UserID: "usr_ro", Role: auth.RoleReadOnly}
	rec := get(ro, "/v1/admin/analytics/summary?group_by=method")
	if rec.Code != http.StatusOK {
		t.Fatalf("summary: %d %s", rec.Code, rec.Body)
	}
	var body Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Rows) != 1 || body.Rows[0].ConnectionID != "" {
		t.Fatalf("summary body %s", rec.Body)
	}
	// The range the contract names: from and to.
	rec = get(ro, "/v1/admin/analytics/summary?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Rows) != 0 || !body.From.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("from and to ignored: %s", rec.Body)
	}
	if rec := get(ro, "/v1/admin/analytics/summary?group_by=network"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad group_by: %d", rec.Code)
	}
	restricted := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: e.sc.TenantID, Environment: "test",
		KeyID: "key_r", Scopes: []string{auth.ScopePaymentsRead}}
	if rec := get(restricted, "/v1/admin/analytics/overview"); rec.Code != http.StatusForbidden {
		t.Fatalf("restricted key: %d", rec.Code)
	}
}

// Days are the account's: in India a day starts at 18:30 UTC the day before.
func TestLocalDays(t *testing.T) {
	d := testdb.New(t)
	e := &env{t: t, ctx: context.Background(), d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_ld"), Environment: "test"},
		s: New(d, nil), conn: ids.New(ids.Connection)}
	e.exec(`UPDATE tenants SET timezone = 'Asia/Kolkata' WHERE id = $1`, e.sc.TenantID)
	e.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ($1,$2,$3,'sandbox','Sandbox','active','{"upi":["intent"]}','{INR}')`, e.conn, e.sc.TenantID, e.sc.Environment)
	ist := time.FixedZone("IST", 5*3600+1800)
	day := time.Date(2026, 12, 5, 0, 0, 0, 0, ist)
	e.attempt("succeeded", "", 10000, 100, day.Add(-time.Minute)) // 4 December in India, 5 December in UTC
	e.attempt("succeeded", "", 20000, 100, day.Add(time.Minute))
	e.attempt("failed", "declined", 30000, 100, day.Add(23*time.Hour+59*time.Minute))
	// Before the second pass catches up, the answer says so.
	e.exec(`INSERT INTO analytics_cursor (name, last_event_created_at, last_event_id) VALUES ('rollup:attempts', now(), 'x')`)
	if ts, err := e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "amount", Interval: "day", From: day.AddDate(0, 0, -1), To: day.AddDate(0, 0, 1)}); err != nil ||
		ts.CountedUntil == nil {
		t.Fatalf("%+v %v", ts, err)
	}
	e.exec(`DELETE FROM analytics_cursor`)
	if _, err := e.s.Rollup(e.ctx); err != nil {
		t.Fatal(err)
	}
	ts, err := e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "amount", Interval: "day", From: day.AddDate(0, 0, -1), To: day.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if ts.CountedUntil != nil {
		t.Fatalf("counted: %v", ts.CountedUntil)
	}
	if ts.Timezone != "Asia/Kolkata" || len(ts.Points) != 2 || !ts.Points[1].T.Equal(day) || ts.Points[0].Value != 10000 || ts.Points[1].Value != 20000 {
		t.Fatalf("%+v", ts)
	}
	sum, err := e.s.Summary(e.ctx, e.sc, SummaryParams{From: day, To: day.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Granularity != "day" || len(sum.Rows) != 1 || sum.Rows[0].Attempts != 2 || sum.Rows[0].Succeeded != 1 {
		t.Fatalf("%+v", sum)
	}
	vol, err := e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "volume", Interval: "day", From: day, To: day.AddDate(0, 0, 1)})
	if err != nil || len(vol.Points) != 1 || vol.Points[0].Value != 2 {
		t.Fatalf("volume %+v %v", vol, err)
	}
	// After a change of time zone the days counted before keep their dates.
	e.exec(`UPDATE tenants SET timezone = 'UTC' WHERE id = $1`, e.sc.TenantID)
	utc := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	if ts, err = e.s.Timeseries(e.ctx, e.sc, TimeseriesParams{Metric: "amount", Interval: "day", From: utc.AddDate(0, 0, -1), To: utc.AddDate(0, 0, 1)}); err != nil ||
		len(ts.Points) != 2 || ts.Points[0].Value != 10000 || ts.Points[1].Value != 20000 || !ts.Points[1].T.Equal(utc) {
		t.Fatalf("after the change %+v %v", ts, err)
	}
}

// In Santiago the clocks jump from 00:00 to 01:00 on 6 September 2026: that day starts at 01:00.
func TestDayWithoutMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skip(err)
	}
	key := time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC)
	if got := instant(key, LocalDay, loc).In(loc); got.Day() != 6 || got.Hour() != 1 {
		t.Fatalf("%v", got)
	}
	if !localDays(instant(key, LocalDay, loc), instant(key.AddDate(0, 0, 1), LocalDay, loc), loc) {
		t.Fatal("not a whole day")
	}
}
