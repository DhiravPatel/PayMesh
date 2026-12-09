package analytics

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// RecordsLabel reminds readers that analytics are PayMesh records, not settlement (14 §14.3.2).
const RecordsLabel = "PayMesh records, not bank settlement, until reconciled. Estimated fees come from your configured fee schedules."

// GroupKeys are the supported summary dimensions.
var GroupKeys = []string{"connection", "method", "currency"}

var groupColumn = map[string]string{"connection": "r.connection_id", "method": "r.method", "currency": "r.currency"}

// SummaryParams selects a summary.
type SummaryParams struct {
	From, To     time.Time
	GroupBy      []string // subset of GroupKeys; currency is always grouped
	ConnectionID string
	Method       string
	Currency     string
}

// SummaryRow is one segment (notes §6 analytics summary).
type SummaryRow struct {
	ConnectionID    string     `json:"connection_id,omitempty"`
	Provider        string     `json:"provider,omitempty"`
	Method          string     `json:"method,omitempty"`
	Currency        string     `json:"currency"`
	Attempts        int64      `json:"attempts"`
	Succeeded       int64      `json:"succeeded"`
	Failed          int64      `json:"failed"`
	Abandoned       int64      `json:"abandoned"`
	Declined        int64      `json:"declined"`
	ProviderErrors  int64      `json:"provider_errors"`
	Failovers       int64      `json:"failovers"`
	Unknown         int64      `json:"unknown"`
	SuccessRate     float64    `json:"success_rate"`
	SuccessRateCI   [2]float64 `json:"success_rate_ci"`
	EnoughData      bool       `json:"enough_data"`
	LatencyP50      *float64   `json:"latency_p50_ms,omitempty"`
	LatencyP95      *float64   `json:"latency_p95_ms,omitempty"`
	AmountSucceeded int64      `json:"amount_succeeded"`
	EstimatedFees   int64      `json:"estimated_fees"`
}

// Summary is the provider comparison summary.
type Summary struct {
	Object      string     `json:"object"`
	From        stamp.Time `json:"from"`
	To          stamp.Time `json:"to"`
	Granularity string     `json:"granularity"`
	Timezone    string     `json:"timezone"`
	// CountedUntil is set while days are still being counted (after an upgrade): later ones are not
	// complete yet.
	CountedUntil *stamp.Time  `json:"counted_until,omitempty"`
	GroupBy      []string     `json:"group_by"`
	Rows         []SummaryRow `json:"rows"`
	Label        string       `json:"label"`
}

// alignRange widens [from, to) to whole buckets of a granularity: the bucket keys and the instants
// they cover. They differ for local days, whose keys are dates.
func alignRange(from, to time.Time, gran string, loc *time.Location) (keyFrom, keyTo, start, end time.Time) {
	keyFrom, keyTo = truncate(from, gran, loc), truncate(to, gran, loc)
	if instant(keyTo, gran, loc).Before(to) {
		keyTo = step(keyTo, gran)
	}
	return keyFrom, keyTo, instant(keyFrom, gran, loc), instant(keyTo, gran, loc)
}

// instant is when a bucket starts. Where a clock change skips midnight, a day starts at 01:00.
func instant(key time.Time, gran string, loc *time.Location) time.Time {
	if gran != LocalDay {
		return key
	}
	t := time.Date(key.Year(), key.Month(), key.Day(), 0, 0, 0, 0, loc)
	for i := 0; i < 4 && t.Day() != key.Day(); i++ {
		t = t.Add(30 * time.Minute)
	}
	return t.UTC()
}

// localDays reports whether from and to are both midnights in loc.
func localDays(from, to time.Time, loc *time.Location) bool {
	for _, t := range []time.Time{from, to} {
		if !instant(truncate(t, LocalDay, loc), LocalDay, loc).Equal(t) {
			return false
		}
	}
	return true
}

// countedUntil is how far local days are counted, when that is before end and behind the other
// granularities: the second pass is still catching up.
func countedUntil(ctx context.Context, tx db.Tx, end time.Time) (*stamp.Time, error) {
	var local, main *time.Time
	err := tx.QueryRow(ctx, `SELECT (SELECT last_event_created_at FROM analytics_cursor WHERE name=$1), (SELECT last_event_created_at FROM analytics_cursor WHERE name=$2)`,
		passes[1].cursor, passes[0].cursor).Scan(&local, &main)
	if err != nil || main == nil || local != nil && (!local.Before(end) || !local.Before(main.Add(-time.Hour))) {
		return nil, err
	}
	t := time.Time{}
	if local != nil {
		t = *local
	}
	return stamp.Ptr(&t), nil
}

// zone reads the account's time zone.
func zone(ctx context.Context, tx db.Tx, sc db.Scope) (*time.Location, error) {
	var tz string
	if err := tx.QueryRow(ctx, `SELECT timezone FROM tenants WHERE id=$1`, sc.TenantID).Scan(&tz); err != nil {
		return nil, err
	}
	return location(tz), nil
}

func rowKey(conn, method, cur string) string { return conn + "\x00" + method + "\x00" + cur }

// Summary aggregates attempt rollups by the requested dimensions. Success rate is
// succeeded / (ended − customer-abandoned) with a 95% Wilson interval; enough_data requires
// n ≥ 100 (14 §14.3.2). Latency percentiles are estimated from the rollup histograms.
func (s *Service) Summary(ctx context.Context, sc db.Scope, p SummaryParams) (*Summary, error) {
	var loc *time.Location
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) { loc, err = zone(ctx, tx, sc); return err }); err != nil {
		return nil, err
	}
	// Whole days in the account's time zone are counted by local days; so are long ranges.
	gran := "hour"
	if p.To.Sub(p.From) > 31*24*time.Hour || localDays(p.From, p.To, loc) {
		gran = LocalDay
	}
	from, to, start, end := alignRange(p.From, p.To, gran, loc)
	grouped := map[string]bool{"currency": true}
	for _, g := range p.GroupBy {
		grouped[g] = true
	}
	var sel, groupCols []string
	for _, k := range GroupKeys {
		if grouped[k] {
			sel = append(sel, groupColumn[k])
			groupCols = append(groupCols, groupColumn[k])
		} else {
			sel = append(sel, "''")
		}
	}
	where := `r.tenant_id=$1 AND r.environment=$2 AND r.granularity=$3 AND r.kind='attempt' AND r.bucket >= $4 AND r.bucket < $5
		AND ($6 = '' OR r.connection_id=$6) AND ($7 = '' OR r.method=$7) AND ($8 = '' OR r.currency=$8)`
	args := []any{sc.TenantID, sc.Environment, gran, from, to, p.ConnectionID, p.Method, p.Currency}
	out := &Summary{Object: "analytics_summary", From: stamp.At(start), To: stamp.At(end), Granularity: granName(gran), Timezone: loc.String(), GroupBy: groupByList(grouped), Rows: []SummaryRow{},
		Label: RecordsLabel}
	rows := map[string]*SummaryRow{}
	hists := map[string][]int64{}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if gran == LocalDay {
			var err error
			if out.CountedUntil, err = countedUntil(ctx, tx, end); err != nil {
				return err
			}
		}
		q, err := tx.Query(ctx, `SELECT `+strings.Join(sel, ", ")+`, sum(total)::bigint, sum(succeeded)::bigint, sum(failed)::bigint,
				sum(abandoned)::bigint, sum(declined)::bigint, sum(provider_errors)::bigint, sum(failovers)::bigint, sum(unknown)::bigint,
				sum(amount_succeeded)::bigint, sum(fees_estimated)::bigint
			FROM analytics_rollups r WHERE `+where+` GROUP BY `+strings.Join(groupCols, ", "), args...)
		if err != nil {
			return err
		}
		for q.Next() {
			var r SummaryRow
			if err := q.Scan(&r.ConnectionID, &r.Method, &r.Currency, &r.Attempts, &r.Succeeded, &r.Failed, &r.Abandoned, &r.Declined,
				&r.ProviderErrors, &r.Failovers, &r.Unknown, &r.AmountSucceeded, &r.EstimatedFees); err != nil {
				q.Close()
				return err
			}
			r.Currency = strings.TrimSpace(r.Currency)
			rows[rowKey(r.ConnectionID, r.Method, r.Currency)] = &r
		}
		q.Close()
		if err := q.Err(); err != nil {
			return err
		}
		h, err := tx.Query(ctx, `SELECT `+strings.Join(sel, ", ")+`, u.i, sum(u.v)::bigint
			FROM analytics_rollups r CROSS JOIN LATERAL unnest(r.latency_hist) WITH ORDINALITY AS u(v, i)
			WHERE `+where+` GROUP BY `+strings.Join(append(groupCols, "u.i"), ", "), args...)
		if err != nil {
			return err
		}
		for h.Next() {
			var conn, method, cur string
			var i, v int64
			if err := h.Scan(&conn, &method, &cur, &i, &v); err != nil {
				h.Close()
				return err
			}
			k := rowKey(conn, method, strings.TrimSpace(cur))
			if hists[k] == nil {
				hists[k] = make([]int64, HistBuckets)
			}
			if i >= 1 && int(i) <= HistBuckets {
				hists[k][i-1] += v
			}
		}
		h.Close()
		if err := h.Err(); err != nil {
			return err
		}
		if grouped["connection"] && len(rows) > 0 {
			var connIDs []string
			for _, r := range rows {
				if r.ConnectionID != "" {
					connIDs = append(connIDs, r.ConnectionID)
				}
			}
			c, err := tx.Query(ctx, `SELECT id, adapter_code FROM provider_connections WHERE id = ANY($1) AND tenant_id = $2 AND environment = $3`,
				connIDs, sc.TenantID, sc.Environment)
			if err != nil {
				return err
			}
			codes := map[string]string{}
			for c.Next() {
				var id, code string
				if err := c.Scan(&id, &code); err != nil {
					c.Close()
					return err
				}
				codes[id] = code
			}
			c.Close()
			if err := c.Err(); err != nil {
				return err
			}
			for _, r := range rows {
				r.Provider = codes[r.ConnectionID]
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for k, r := range rows {
		n := r.Attempts - r.Abandoned
		r.SuccessRate = rate(r.Succeeded, n)
		lo, hi := Wilson(r.Succeeded, n)
		r.SuccessRateCI = [2]float64{round4(lo), round4(hi)}
		r.EnoughData = EnoughData(n)
		if p50, ok := Percentile(hists[k], 0.50); ok {
			v := round1(p50)
			r.LatencyP50 = &v
		}
		if p95, ok := Percentile(hists[k], 0.95); ok {
			v := round1(p95)
			r.LatencyP95 = &v
		}
		out.Rows = append(out.Rows, *r)
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Attempts != b.Attempts {
			return a.Attempts > b.Attempts
		}
		return rowKey(a.ConnectionID, a.Method, a.Currency) < rowKey(b.ConnectionID, b.Method, b.Currency)
	})
	return out, nil
}

func groupByList(grouped map[string]bool) []string {
	var out []string
	for _, k := range GroupKeys {
		if grouped[k] {
			out = append(out, k)
		}
	}
	return out
}

// Metrics served by Timeseries.
var Metrics = []string{"success_rate", "volume", "amount", "latency_p95", "unknown_rate", "estimated_fees"}

// Intervals served by Timeseries, with the longest range each allows (minute rollups are
// retained for three days).
var intervalMax = map[string]time.Duration{"minute": 48 * time.Hour, "hour": 62 * 24 * time.Hour, "day": 800 * 24 * time.Hour}

// TimeseriesParams selects a time series.
type TimeseriesParams struct {
	Metric       string
	Interval     string
	From, To     time.Time
	ConnectionID string
	Method       string
	Currency     string
}

// Point is one bucket: value and the sample size behind it.
type Point struct {
	T     stamp.Time `json:"t"`
	Value float64    `json:"value"`
	N     int64      `json:"n"`
}

// Timeseries is a metric over time (notes §6).
type Timeseries struct {
	Object   string `json:"object"`
	Metric   string `json:"metric"`
	Interval string `json:"interval"`
	Timezone string `json:"timezone"`
	// CountedUntil: see Summary.
	CountedUntil *stamp.Time `json:"counted_until,omitempty"`
	From         stamp.Time  `json:"from"`
	To           stamp.Time  `json:"to"`
	Currency     string      `json:"currency,omitempty"`
	Points       []Point     `json:"points"`
	Label        string      `json:"label"`
}

// step is the next bucket key.
func step(t time.Time, interval string) time.Time {
	switch interval {
	case "minute":
		return t.Add(time.Minute)
	case "hour":
		return t.Add(time.Hour)
	}
	return t.AddDate(0, 0, 1)
}

// granName is the granularity as the API names it: days are the account's days.
func granName(gran string) string {
	if gran == LocalDay {
		return "day"
	}
	return gran
}

// DefaultRange returns the default window ending at now for an interval.
func DefaultRange(interval string) time.Duration {
	switch interval {
	case "minute":
		return time.Hour
	case "day":
		return 30 * 24 * time.Hour
	}
	return 24 * time.Hour
}

type bucketAgg struct {
	total, succeeded, abandoned, unknown, amount, fees, latencyCount, volume int64
	hist                                                                     []int64
}

// Timeseries computes one metric per bucket. Metrics: success_rate (succeeded / ended attempts
// excluding abandonment, n = that denominator), volume (payments created, by created_at),
// amount (amount of succeeded attempts by completion, n = successes), latency_p95 (ms, n =
// samples), unknown_rate (ended attempts that passed through unknown / ended attempts) and
// estimated_fees (n = successes). Empty buckets are returned with value 0 and n 0.
func (s *Service) Timeseries(ctx context.Context, sc db.Scope, p TimeseriesParams) (*Timeseries, error) {
	if !slices.Contains(Metrics, p.Metric) {
		return nil, apierr.Invalid("metric", "metric must be one of %s", strings.Join(Metrics, ", "))
	}
	maxRange, ok := intervalMax[p.Interval]
	if !ok {
		return nil, apierr.Invalid("interval", "interval must be minute, hour or day")
	}
	var loc *time.Location
	if err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) { loc, err = zone(ctx, tx, sc); return err }); err != nil {
		return nil, err
	}
	gran := p.Interval
	if gran == "day" {
		gran = LocalDay // the account's days
	}
	from, to, start, end := alignRange(p.From, p.To, gran, loc)
	if end.Sub(start) > maxRange {
		return nil, apierr.Invalid("from", "the %s interval covers at most %s", p.Interval, maxRange)
	}
	out := &Timeseries{Object: "analytics_timeseries", Metric: p.Metric, Interval: p.Interval, Timezone: loc.String(), From: stamp.At(start), To: stamp.At(end),
		Points: []Point{}, Label: RecordsLabel}
	buckets := map[time.Time]*bucketAgg{}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		cur := p.Currency
		if cur == "" && (p.Metric == "amount" || p.Metric == "estimated_fees") {
			// Amounts are only additive within one currency: default to the tenant's.
			if err := tx.QueryRow(ctx, `SELECT default_currency FROM tenants WHERE id=$1`, sc.TenantID).Scan(&cur); err != nil {
				return err
			}
			cur = strings.TrimSpace(cur)
		}
		out.Currency = cur
		if gran == LocalDay && p.Metric != "volume" { // volume is counted from payments
			var err error
			if out.CountedUntil, err = countedUntil(ctx, tx, end); err != nil {
				return err
			}
		}
		if p.Metric == "volume" {
			tz := "UTC" // the bucket keys: UTC minutes and hours, local dates
			if gran == LocalDay {
				tz = loc.String()
			}
			q, err := tx.Query(ctx, `SELECT date_trunc($3, created_at AT TIME ZONE $9) AT TIME ZONE 'UTC', count(*) FROM payments
				WHERE tenant_id=$1 AND environment=$2 AND created_at >= $4 AND created_at < $5
				  AND ($6 = '' OR selected_connection_id=$6) AND ($7 = '' OR method_type=$7) AND ($8 = '' OR currency=$8)
				GROUP BY 1`, sc.TenantID, sc.Environment, p.Interval, start, end, p.ConnectionID, p.Method, cur, tz)
			if err != nil {
				return err
			}
			defer q.Close()
			for q.Next() {
				var t time.Time
				var n int64
				if err := q.Scan(&t, &n); err != nil {
					return err
				}
				buckets[t.UTC()] = &bucketAgg{volume: n}
			}
			return q.Err()
		}
		where := `tenant_id=$1 AND environment=$2 AND granularity=$3 AND kind='attempt' AND bucket >= $4 AND bucket < $5
			AND ($6 = '' OR connection_id=$6) AND ($7 = '' OR method=$7) AND ($8 = '' OR currency=$8)`
		args := []any{sc.TenantID, sc.Environment, gran, from, to, p.ConnectionID, p.Method, cur}
		q, err := tx.Query(ctx, `SELECT bucket, sum(total)::bigint, sum(succeeded)::bigint, sum(abandoned)::bigint, sum(unknown)::bigint,
				sum(amount_succeeded)::bigint, sum(fees_estimated)::bigint, sum(latency_count)::bigint
			FROM analytics_rollups WHERE `+where+` GROUP BY bucket`, args...)
		if err != nil {
			return err
		}
		for q.Next() {
			var t time.Time
			b := &bucketAgg{}
			if err := q.Scan(&t, &b.total, &b.succeeded, &b.abandoned, &b.unknown, &b.amount, &b.fees, &b.latencyCount); err != nil {
				q.Close()
				return err
			}
			buckets[t.UTC()] = b
		}
		q.Close()
		if err := q.Err(); err != nil {
			return err
		}
		if p.Metric != "latency_p95" {
			return nil
		}
		h, err := tx.Query(ctx, `SELECT bucket, u.i, sum(u.v)::bigint
			FROM analytics_rollups CROSS JOIN LATERAL unnest(latency_hist) WITH ORDINALITY AS u(v, i)
			WHERE `+where+` GROUP BY bucket, u.i`, args...)
		if err != nil {
			return err
		}
		defer h.Close()
		for h.Next() {
			var t time.Time
			var i, v int64
			if err := h.Scan(&t, &i, &v); err != nil {
				return err
			}
			b := buckets[t.UTC()]
			if b == nil {
				continue
			}
			if b.hist == nil {
				b.hist = make([]int64, HistBuckets)
			}
			if i >= 1 && int(i) <= HistBuckets {
				b.hist[i-1] += v
			}
		}
		return h.Err()
	})
	if err != nil {
		return nil, err
	}
	for t := from; t.Before(to); t = step(t, gran) {
		b := buckets[t]
		pt := Point{T: stamp.At(instant(t, gran, loc))}
		if b != nil {
			pt.Value, pt.N = metricValue(p.Metric, b)
		}
		out.Points = append(out.Points, pt)
	}
	return out, nil
}

func metricValue(metric string, b *bucketAgg) (float64, int64) {
	switch metric {
	case "success_rate":
		n := b.total - b.abandoned
		return rate(b.succeeded, n), n
	case "volume":
		return float64(b.volume), b.volume
	case "amount":
		return float64(b.amount), b.succeeded
	case "estimated_fees":
		return float64(b.fees), b.succeeded
	case "unknown_rate":
		return rate(b.unknown, b.total), b.total
	case "latency_p95":
		v, ok := Percentile(b.hist, 0.95)
		if !ok {
			return 0, 0
		}
		return round1(v), b.latencyCount
	}
	panic(fmt.Sprintf("analytics: unknown metric %q", metric))
}
