package analytics

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Business analytics (notes §10.47): what a merchant asks of its payment records rather than of its
// providers. They are computed from payments, refunds, disputes, checkout sessions and payment links
// directly, not from the attempt rollups, so they are exact and include what the rollups do not
// keep (refunds, customers, sources, card networks). Amounts are of one currency, the account's
// default unless one is asked for: amounts in different currencies are never added up. Payments
// count on the day they were created, refunds on the day they were made and disputes on the day
// they were opened, in the account's time zone.

// MaxBusinessRange is the longest range business analytics cover; the comparison with the period
// before reads as much again.
const MaxBusinessRange = 366 * 24 * time.Hour

// businessTimeout bounds one business analytics read: they scan the range's payments.
const businessTimeout = "60s"

// RevenueKPIs are the totals of a period.
type RevenueKPIs struct {
	Payments  int64 `json:"payments"`  // created in the period
	Succeeded int64 `json:"succeeded"` // of those, succeeded
	Failed    int64 `json:"failed"`
	// SuccessRate is succeeded / payments that reached a provider and ended.
	SuccessRate       float64 `json:"success_rate"`
	GrossVolume       int64   `json:"gross_volume"`        // captured amount of succeeded payments
	AverageOrderValue int64   `json:"average_order_value"` // gross_volume / succeeded, rounded down
	Refunds           int64   `json:"refunds"`             // refunds made in the period that succeeded
	RefundedAmount    int64   `json:"refunded_amount"`
	RefundRate        float64 `json:"refund_rate"` // refunded_amount / gross_volume
	Disputes          int64   `json:"disputes"`    // opened in the period
	DisputedAmount    int64   `json:"disputed_amount"`
	// DisputesLostAmount is the amount of the period's disputes that were lost or accepted.
	DisputesLostAmount int64   `json:"disputes_lost_amount"`
	DisputeRate        float64 `json:"dispute_rate"` // disputes / succeeded
	// NetVolume is gross_volume − refunded_amount − disputes_lost_amount.
	NetVolume int64 `json:"net_volume"`
	// FeesReported are the fees and taxes providers reported on the period's successes.
	FeesReported int64 `json:"fees_reported"`
	// EstimatedFees come from the fee schedules of the connections, by the day attempts ended.
	EstimatedFees int64 `json:"estimated_fees"`
	Customers     int64 `json:"customers"` // distinct customers with a succeeded payment
}

// RevenueChange compares a period with the one before. Changes of amounts and counts are fractions
// (0.12 is 12 % more), null when the period before had none; changes of rates are differences.
type RevenueChange struct {
	GrossVolume       *float64 `json:"gross_volume"`
	NetVolume         *float64 `json:"net_volume"`
	Succeeded         *float64 `json:"succeeded"`
	AverageOrderValue *float64 `json:"average_order_value"`
	Customers         *float64 `json:"customers"`
	SuccessRate       float64  `json:"success_rate"`
	RefundRate        float64  `json:"refund_rate"`
	DisputeRate       float64  `json:"dispute_rate"`
}

// RevenuePeriod is one day, week or month of the series.
type RevenuePeriod struct {
	Start             stamp.Time `json:"start"`
	End               stamp.Time `json:"end"`
	Payments          int64      `json:"payments"`
	Succeeded         int64      `json:"succeeded"`
	SuccessRate       float64    `json:"success_rate"`
	GrossVolume       int64      `json:"gross_volume"`
	RefundedAmount    int64      `json:"refunded_amount"`
	DisputesLost      int64      `json:"disputes_lost_amount"`
	NetVolume         int64      `json:"net_volume"`
	AverageOrderValue int64      `json:"average_order_value"`
}

// Revenue is GET /v1/admin/analytics/revenue.
type Revenue struct {
	Object   string          `json:"object"`
	Currency string          `json:"currency"`
	Timezone string          `json:"timezone"`
	Interval string          `json:"interval"`
	From     stamp.Time      `json:"from"`
	To       stamp.Time      `json:"to"`
	Current  RevenueKPIs     `json:"current"`
	Previous RevenueKPIs     `json:"previous"`
	Change   RevenueChange   `json:"change"`
	Periods  []RevenuePeriod `json:"periods"`
	Label    string          `json:"label"`
}

// BusinessParams selects the range and currency of business analytics.
type BusinessParams struct {
	From, To time.Time
	Currency string
	Interval string // day, week or month (revenue)
	Limit    int    // rows (breakdown, customers)
	// Before, when set, starts the period that From–To is compared with (it ends at From); by
	// default that period is as long as From–To. A report of a calendar month compares it with the
	// month before, which is shorter or longer.
	Before time.Time
}

// dayAgg is one local day of the payment records.
type dayAgg struct {
	payments, succeeded, failed, ended, gross, feesReported int64
	refunds, refunded, disputes, disputed, disputesLost     int64
	feesEstimated                                           int64
}

func (a *dayAgg) add(b *dayAgg) {
	a.payments += b.payments
	a.succeeded += b.succeeded
	a.failed += b.failed
	a.ended += b.ended
	a.gross += b.gross
	a.feesReported += b.feesReported
	a.refunds += b.refunds
	a.refunded += b.refunded
	a.disputes += b.disputes
	a.disputed += b.disputed
	a.disputesLost += b.disputesLost
	a.feesEstimated += b.feesEstimated
}

func (a *dayAgg) kpis(customers int64) RevenueKPIs {
	k := RevenueKPIs{Payments: a.payments, Succeeded: a.succeeded, Failed: a.failed, SuccessRate: rate(a.succeeded, a.ended),
		GrossVolume: a.gross, Refunds: a.refunds, RefundedAmount: a.refunded, RefundRate: rate(a.refunded, a.gross),
		Disputes: a.disputes, DisputedAmount: a.disputed, DisputesLostAmount: a.disputesLost, DisputeRate: rate(a.disputes, a.succeeded),
		NetVolume: a.gross - a.refunded - a.disputesLost, FeesReported: a.feesReported, EstimatedFees: a.feesEstimated, Customers: customers}
	if a.succeeded > 0 {
		k.AverageOrderValue = a.gross / a.succeeded
	}
	return k
}

// businessScope opens the account's read: its time zone and the currency (the default when empty).
func (s *Service) businessRead(ctx context.Context, sc db.Scope, currency string, fn func(tx db.Tx, loc *time.Location, cur string) error) error {
	return s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '`+businessTimeout+`'`); err != nil {
			return err
		}
		var tz, def string
		if err := tx.QueryRow(ctx, `SELECT timezone, default_currency FROM tenants WHERE id=$1`, sc.TenantID).Scan(&tz, &def); err != nil {
			return err
		}
		if currency == "" {
			currency = strings.TrimSpace(def)
		}
		return fn(tx, location(tz), currency)
	})
}

// dateKey is a local date as a UTC midnight, the form Postgres dates scan into.
func dateKey(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// days reads the records of [from, to) per local day.
func days(ctx context.Context, tx db.Tx, sc db.Scope, loc *time.Location, cur string, from, to time.Time) (map[time.Time]*dayAgg, error) {
	out := map[time.Time]*dayAgg{}
	day := func(t time.Time) *dayAgg {
		k := dateKey(t)
		if out[k] == nil {
			out[k] = &dayAgg{}
		}
		return out[k]
	}
	tz := loc.String()
	rows, err := tx.Query(ctx, `SELECT (p.created_at AT TIME ZONE $6)::date, count(*),
			count(*) FILTER (WHERE p.status = 'succeeded'), count(*) FILTER (WHERE p.status = 'failed'),
			count(*) FILTER (WHERE p.status IN ('succeeded','failed','expired','cancelled') AND p.attempt_count > 0),
			coalesce(sum(p.amount_captured) FILTER (WHERE p.status = 'succeeded'), 0)::bigint,
			coalesce(sum(a.provider_fee + coalesce(a.provider_tax, 0)) FILTER (WHERE p.status = 'succeeded'), 0)::bigint
		FROM payments p LEFT JOIN payment_attempts a ON a.id = p.current_attempt_id AND a.provider_fee IS NOT NULL
		WHERE p.tenant_id=$1 AND p.environment=$2 AND p.currency=$3 AND p.created_at >= $4 AND p.created_at < $5
		GROUP BY 1`, sc.TenantID, sc.Environment, cur, from, to, tz)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t time.Time
		var a dayAgg
		if err := rows.Scan(&t, &a.payments, &a.succeeded, &a.failed, &a.ended, &a.gross, &a.feesReported); err != nil {
			rows.Close()
			return nil, err
		}
		day(t).add(&a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT (created_at AT TIME ZONE $6)::date, count(*), coalesce(sum(amount), 0)::bigint FROM refunds
		WHERE tenant_id=$1 AND environment=$2 AND currency=$3 AND created_at >= $4 AND created_at < $5 AND status = 'succeeded'
		GROUP BY 1`, sc.TenantID, sc.Environment, cur, from, to, tz)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t time.Time
		var a dayAgg
		if err := rows.Scan(&t, &a.refunds, &a.refunded); err != nil {
			rows.Close()
			return nil, err
		}
		day(t).add(&a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT (created_at AT TIME ZONE $6)::date, count(*), coalesce(sum(amount), 0)::bigint,
			coalesce(sum(amount) FILTER (WHERE status IN ('lost','accepted')), 0)::bigint
		FROM disputes WHERE tenant_id=$1 AND environment=$2 AND currency=$3 AND created_at >= $4 AND created_at < $5
			AND status NOT IN ('warning_needs_response','warning_closed')
		GROUP BY 1`, sc.TenantID, sc.Environment, cur, from, to, tz)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t time.Time
		var a dayAgg
		if err := rows.Scan(&t, &a.disputes, &a.disputed, &a.disputesLost); err != nil {
			rows.Close()
			return nil, err
		}
		day(t).add(&a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Estimated fees are kept per day the attempt ended: whole days, so the first and last day of
	// a range that does not start or end at midnight count in full.
	rows, err = tx.Query(ctx, `SELECT bucket, sum(fees_estimated)::bigint FROM analytics_rollups
		WHERE tenant_id=$1 AND environment=$2 AND granularity=$3 AND kind='attempt' AND currency=$4 AND bucket >= $5 AND bucket < $6
		GROUP BY bucket`, sc.TenantID, sc.Environment, LocalDay, cur, dateKey(from.In(loc)), dateKey(to.Add(-time.Nanosecond).In(loc)).AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var t time.Time
		var a dayAgg
		if err := rows.Scan(&t, &a.feesEstimated); err != nil {
			rows.Close()
			return nil, err
		}
		day(t).add(&a)
	}
	rows.Close()
	return out, rows.Err()
}

// payingCustomers counts the distinct customers with a succeeded payment in [from, to).
func payingCustomers(ctx context.Context, tx db.Tx, sc db.Scope, cur string, from, to time.Time) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, `SELECT count(DISTINCT customer_id) FROM payments WHERE tenant_id=$1 AND environment=$2 AND currency=$3
		AND created_at >= $4 AND created_at < $5 AND status = 'succeeded' AND customer_id IS NOT NULL`,
		sc.TenantID, sc.Environment, cur, from, to).Scan(&n)
	return n, err
}

// periodKey is the date that starts the day, week (Monday) or month holding a date key.
func periodKey(d time.Time, interval string) time.Time {
	switch interval {
	case "week":
		return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
	case "month":
		return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return d
}

func nextPeriod(d time.Time, interval string) time.Time {
	switch interval {
	case "week":
		return d.AddDate(0, 0, 7)
	case "month":
		return d.AddDate(0, 1, 0)
	}
	return d.AddDate(0, 0, 1)
}

// localStart is when a local date starts in loc (where the clocks skip midnight, when the day
// starts).
func localStart(d time.Time, loc *time.Location) time.Time {
	return instant(d, LocalDay, loc)
}

// maxRevenuePeriods bounds the series.
const maxRevenuePeriods = 400

func checkRange(from, to time.Time) error {
	if to.Sub(from) > MaxBusinessRange {
		return apierr.Invalid("from", "the range covers at most 366 days")
	}
	return nil
}

// Revenue computes the revenue of [from, to) in a currency, per interval, with the period of the
// same length before it (or from p.Before) for comparison.
func (s *Service) Revenue(ctx context.Context, sc db.Scope, p BusinessParams) (*Revenue, error) {
	if err := checkRange(p.From, p.To); err != nil {
		return nil, err
	}
	switch p.Interval {
	case "":
		p.Interval = "day"
	case "day", "week", "month":
	default:
		return nil, apierr.Invalid("interval", "interval must be day, week or month")
	}
	out := &Revenue{Object: "analytics_revenue", Interval: p.Interval, From: stamp.At(p.From), To: stamp.At(p.To),
		Periods: []RevenuePeriod{}, Label: RecordsLabel}
	err := s.businessRead(ctx, sc, p.Currency, func(tx db.Tx, loc *time.Location, cur string) error {
		out.Currency, out.Timezone = cur, loc.String()
		prevFrom := p.From.Add(-p.To.Sub(p.From))
		if !p.Before.IsZero() && p.Before.Before(p.From) {
			prevFrom = p.Before
		}
		cd, err := days(ctx, tx, sc, loc, cur, p.From, p.To)
		if err != nil {
			return err
		}
		pd, err := days(ctx, tx, sc, loc, cur, prevFrom, p.From)
		if err != nil {
			return err
		}
		cc, err := payingCustomers(ctx, tx, sc, cur, p.From, p.To)
		if err != nil {
			return err
		}
		pc, err := payingCustomers(ctx, tx, sc, cur, prevFrom, p.From)
		if err != nil {
			return err
		}
		var curTotal, prevTotal dayAgg
		for _, a := range cd {
			curTotal.add(a)
		}
		for _, a := range pd {
			prevTotal.add(a)
		}
		out.Current, out.Previous = curTotal.kpis(cc), prevTotal.kpis(pc)
		out.Change = change(out.Current, out.Previous)
		periods := map[time.Time]*dayAgg{}
		for d, a := range cd {
			k := periodKey(d, p.Interval)
			if periods[k] == nil {
				periods[k] = &dayAgg{}
			}
			periods[k].add(a)
		}
		first, last := periodKey(dateKey(p.From.In(loc)), p.Interval), dateKey(p.To.Add(-time.Nanosecond).In(loc))
		for k := first; !k.After(last); k = nextPeriod(k, p.Interval) {
			if len(out.Periods) == maxRevenuePeriods {
				return apierr.Invalid("from", "the range covers more than %d %ss; choose a longer interval", maxRevenuePeriods, p.Interval)
			}
			start, end := localStart(k, loc), localStart(nextPeriod(k, p.Interval), loc)
			if start.Before(p.From) {
				start = p.From
			}
			if end.After(p.To) {
				end = p.To
			}
			a := periods[k]
			if a == nil {
				a = &dayAgg{}
			}
			kp := a.kpis(0)
			out.Periods = append(out.Periods, RevenuePeriod{Start: stamp.At(start), End: stamp.At(end), Payments: kp.Payments,
				Succeeded: kp.Succeeded, SuccessRate: kp.SuccessRate, GrossVolume: kp.GrossVolume, RefundedAmount: kp.RefundedAmount,
				DisputesLost: kp.DisputesLostAmount, NetVolume: kp.NetVolume, AverageOrderValue: kp.AverageOrderValue})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// growth is (cur − prev) / prev, null when prev is not positive.
func growth(cur, prev int64) *float64 {
	if prev <= 0 {
		return nil
	}
	v := round4(float64(cur-prev) / math.Abs(float64(prev)))
	return &v
}

func change(cur, prev RevenueKPIs) RevenueChange {
	return RevenueChange{GrossVolume: growth(cur.GrossVolume, prev.GrossVolume), NetVolume: growth(cur.NetVolume, prev.NetVolume),
		Succeeded: growth(cur.Succeeded, prev.Succeeded), AverageOrderValue: growth(cur.AverageOrderValue, prev.AverageOrderValue),
		Customers: growth(cur.Customers, prev.Customers), SuccessRate: round4(cur.SuccessRate - prev.SuccessRate),
		RefundRate: round4(cur.RefundRate - prev.RefundRate), DisputeRate: round4(cur.DisputeRate - prev.DisputeRate)}
}
