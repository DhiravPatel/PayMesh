package subscriptions

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Metrics is GET /v1/admin/analytics/subscriptions: MRR now and its movements per period, in one
// currency (amounts in different currencies are never added up), with periods in the account's
// time zone.
type Metrics struct {
	Object   string          `json:"object"`
	Currency string          `json:"currency"`
	Timezone string          `json:"timezone"`
	Interval string          `json:"interval"`
	From     stamp.Time      `json:"from"`
	To       stamp.Time      `json:"to"`
	Current  MetricsNow      `json:"current"`
	Periods  []MetricsPeriod `json:"periods"`
}

// MetricsNow is the state at the moment of the request.
type MetricsNow struct {
	MRR           int64 `json:"mrr"`
	ARR           int64 `json:"arr"`
	Subscriptions int   `json:"subscriptions"` // subscriptions that count
	Customers     int   `json:"customers"`
	ARPU          int64 `json:"arpu"` // MRR per customer, rounded down
}

// MetricsPeriod is one day, week or month. Rates are fractions (0.05 is 5 %), null when the period
// started with nothing to lose.
type MetricsPeriod struct {
	Start                stamp.Time `json:"start"`
	End                  stamp.Time `json:"end"`
	MRRStart             int64      `json:"mrr_start"`
	MRREnd               int64      `json:"mrr_end"`
	New                  int64      `json:"new"`
	Expansion            int64      `json:"expansion"`
	Reactivation         int64      `json:"reactivation"`
	Contraction          int64      `json:"contraction"` // negative
	Churn                int64      `json:"churn"`       // negative
	NetNew               int64      `json:"net_new"`
	SubscriptionsStart   int        `json:"subscriptions_start"`
	SubscriptionsEnd     int        `json:"subscriptions_end"`
	NewSubscriptions     int        `json:"new_subscriptions"`
	ChurnedSubscriptions int        `json:"churned_subscriptions"`
	SubscriptionChurn    *float64   `json:"subscription_churn_rate"`
	RevenueChurn         *float64   `json:"revenue_churn_rate"` // (churn + contraction) / mrr_start
}

const maxMetricPeriods = 400

// truncate gives the start of the interval holding t in loc.
func truncate(t time.Time, interval string, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	switch interval {
	case "day":
		return dayStart(y, m, d, loc)
	case "week": // Monday
		wd := dayStart(y, m, d, loc).In(loc).Weekday()
		return dayStart(y, m, d-(int(wd)+6)%7, loc)
	}
	return dayStart(y, m, 1, loc)
}

// step gives the start of the interval after the one starting at t. It counts calendar days, not
// hours from t: AddDate would keep the hour of a day whose midnight the clocks skipped.
func step(t time.Time, interval string) time.Time {
	loc := t.Location()
	y, m, d := t.Date()
	switch interval {
	case "day":
		return dayStart(y, m, d+1, loc)
	case "week":
		return dayStart(y, m, d+7, loc)
	}
	return dayStart(y, m+1, 1, loc)
}

// dayStart is the first instant of a calendar day in loc (d may overflow the month). Where the
// clocks skip midnight, time.Date gives an instant of the day before (America/Santiago) or the
// first one after the gap (Asia/Beirut); the day then starts when the offset changes.
func dayStart(y int, m time.Month, d int, loc *time.Location) time.Time {
	y, m, d = time.Date(y, m, d, 12, 0, 0, 0, loc).Date() // normalised; noon always exists
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if t.Day() != d {
		if _, end := t.ZoneBounds(); !end.IsZero() {
			t = end
		}
	}
	return t
}

func rate(lost, base int64) *float64 {
	if base <= 0 {
		return nil
	}
	r := math.Round(float64(lost)/float64(base)*10000) / 10000
	return &r
}

// SubscriptionMetrics computes the metrics of currency (the account's default when empty) from
// from to to.
func (s *Service) SubscriptionMetrics(ctx context.Context, sc db.Scope, currency, interval string, from, to time.Time) (*Metrics, error) {
	out := &Metrics{Object: "subscription_metrics", Interval: interval, Periods: []MetricsPeriod{}}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		var tz, def string
		if err := tx.QueryRow(ctx, `SELECT timezone, default_currency FROM tenants WHERE id = $1`, sc.TenantID).Scan(&tz, &def); err != nil {
			return err
		}
		if currency == "" {
			currency = strings.TrimSpace(def)
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			loc = time.UTC
		}
		out.Currency, out.Timezone = currency, loc.String()
		start := truncate(from, interval, loc)
		var bounds []time.Time
		for t := start; t.Before(to); t = step(t, interval) {
			if len(bounds) == maxMetricPeriods {
				return apierr.Invalid("from", "the range covers more than %d %ss; choose a longer interval", maxMetricPeriods, interval)
			}
			bounds = append(bounds, t)
		}
		if len(bounds) == 0 {
			bounds = append(bounds, start)
		}
		end := step(bounds[len(bounds)-1], interval)
		out.From, out.To = stamp.At(start), stamp.At(end)

		var c MetricsNow
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(mrr), 0), count(*), count(DISTINCT customer_id) FROM subscriptions
			WHERE tenant_id = $1 AND environment = $2 AND currency = $3 AND mrr > 0`, sc.TenantID, sc.Environment, currency).
			Scan(&c.MRR, &c.Subscriptions, &c.Customers); err != nil {
			return err
		}
		c.ARR = c.MRR * 12
		if c.Customers > 0 {
			c.ARPU = c.MRR / int64(c.Customers)
		}
		out.Current = c

		var mrr int64
		var subs int
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(mrr_delta), 0), coalesce(sum(subscriber_delta), 0) FROM subscription_mrr_movements
			WHERE tenant_id = $1 AND environment = $2 AND currency = $3 AND occurred_at < $4`, sc.TenantID, sc.Environment, currency, start).
			Scan(&mrr, &subs); err != nil {
			return err
		}
		periods := make([]MetricsPeriod, len(bounds))
		for i, b := range bounds {
			periods[i].Start, periods[i].End = stamp.At(b), stamp.At(step(b, interval))
		}
		// Summed per period and kind in the database: width_bucket gives the period of each movement
		// from the periods' starts, which are the account's local boundaries.
		starts := make([]time.Time, len(periods))
		for i := range periods {
			starts[i] = periods[i].Start.Time
		}
		rows, err := tx.Query(ctx, `SELECT width_bucket(occurred_at, $6::timestamptz[]), kind, sum(mrr_delta),
				count(*) FILTER (WHERE subscriber_delta > 0), count(*) FILTER (WHERE subscriber_delta < 0)
			FROM subscription_mrr_movements
			WHERE tenant_id = $1 AND environment = $2 AND currency = $3 AND occurred_at >= $4 AND occurred_at < $5
			GROUP BY 1, 2`, sc.TenantID, sc.Environment, currency, start, end, starts)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var bucket, started, stopped int
			var kind string
			var delta int64
			if err := rows.Scan(&bucket, &kind, &delta, &started, &stopped); err != nil {
				return err
			}
			if bucket < 1 || bucket > len(periods) {
				continue // cannot happen: the range is the periods'
			}
			p := &periods[bucket-1]
			switch kind {
			case MRRNew:
				p.New += delta
			case MRRExpansion:
				p.Expansion += delta
			case MRRReactivation:
				p.Reactivation += delta
			case MRRContraction:
				p.Contraction += delta
			case MRRChurn:
				p.Churn += delta
			}
			p.NewSubscriptions += started
			p.ChurnedSubscriptions += stopped
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range periods {
			p := &periods[i]
			p.MRRStart, p.SubscriptionsStart = mrr, subs
			p.NetNew = p.New + p.Expansion + p.Reactivation + p.Contraction + p.Churn
			mrr += p.NetNew
			subs += p.NewSubscriptions - p.ChurnedSubscriptions
			p.MRREnd, p.SubscriptionsEnd = mrr, subs
			p.SubscriptionChurn = rate(int64(p.ChurnedSubscriptions), int64(p.SubscriptionsStart))
			p.RevenueChurn = rate(-(p.Churn + p.Contraction), p.MRRStart)
		}
		out.Periods = periods
		return nil
	})
	return out, err
}

// Movement is one change of a subscription's MRR.
type Movement struct {
	ID              string     `json:"id"`
	Object          string     `json:"object"`
	SubscriptionID  string     `json:"subscription_id"`
	CustomerID      string     `json:"customer_id"`
	PlanID          string     `json:"plan_id"`
	Currency        string     `json:"currency"`
	Kind            string     `json:"kind"`
	MRRDelta        int64      `json:"mrr_delta"`
	MRRAfter        int64      `json:"mrr_after"`
	Status          string     `json:"status"`
	OccurredAt      stamp.Time `json:"occurred_at"`
	SubscriberDelta int        `json:"subscriber_delta"`
	Livemode        bool       `json:"livemode"`
}

var mrrKinds = []string{MRRNew, MRRExpansion, MRRContraction, MRRChurn, MRRReactivation}

// ListMovements lists movements newest first.
func (s *Service) ListMovements(ctx context.Context, sc db.Scope, pg httpx.Page, currency, kind, subscription string, from, to *time.Time) ([]Movement, bool, error) {
	out := []Movement{}
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q := `SELECT id, subscription_id, customer_id, plan_id, currency, kind, mrr_delta, mrr_after, status, occurred_at, subscriber_delta
			FROM subscription_mrr_movements WHERE tenant_id = $1 AND environment = $2`
		args := []any{sc.TenantID, sc.Environment}
		arg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT occurred_at FROM subscription_mrr_movements WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
				pg.StartingAfter, sc.TenantID, sc.Environment).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			q += ` AND (occurred_at, id) < (` + arg(at) + `, ` + arg(pg.StartingAfter) + `)`
		}
		if currency != "" {
			q += ` AND currency = ` + arg(currency)
		}
		if kind != "" {
			q += ` AND kind = ` + arg(kind)
		}
		if subscription != "" {
			q += ` AND subscription_id = ` + arg(subscription)
		}
		if from != nil {
			q += ` AND occurred_at >= ` + arg(*from)
		}
		if to != nil {
			q += ` AND occurred_at <= ` + arg(*to)
		}
		q += fmt.Sprintf(` ORDER BY occurred_at DESC, id DESC LIMIT %d`, pg.Limit+1)
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m := Movement{Object: "mrr_movement", Livemode: sc.Environment == "live"}
			var at time.Time
			if err := rows.Scan(&m.ID, &m.SubscriptionID, &m.CustomerID, &m.PlanID, &m.Currency, &m.Kind, &m.MRRDelta, &m.MRRAfter,
				&m.Status, &at, &m.SubscriberDelta); err != nil {
				return err
			}
			m.Currency, m.OccurredAt = strings.TrimSpace(m.Currency), stamp.At(at)
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	return out, more, nil
}

// ---------------- HTTP ----------------

func readCurrency(r *http.Request) (string, error) {
	cur := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
	if cur != "" && len(cur) != 3 {
		return "", apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
	}
	return cur, nil
}

func (s *Service) handleMetrics(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	cur, err := readCurrency(r)
	if err != nil {
		return err
	}
	interval := r.URL.Query().Get("interval")
	switch interval {
	case "":
		interval = "month"
	case "day", "week", "month":
	default:
		return apierr.Invalid("interval", "interval must be day, week or month")
	}
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	now := s.now()
	if to == nil {
		to = &now
	}
	if from == nil {
		f := to.AddDate(-1, 0, 0)
		if interval != "month" {
			f = to.AddDate(0, 0, -30)
		}
		from = &f
	}
	if !to.After(*from) {
		return apierr.Invalid("to", "to must be after from")
	}
	m, err := s.SubscriptionMetrics(r.Context(), httpx.Scope(r), cur, interval, *from, *to)
	if err != nil {
		return err
	}
	httpx.OK(w, m)
	return nil
}

func (s *Service) handleMovements(w http.ResponseWriter, r *http.Request) error {
	if err := allow(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	if pg.StartingAfter != "" && !ids.Valid(pg.StartingAfter, ids.MRRMovement) {
		return apierr.Invalid("starting_after", "starting_after must be an mrrm_ id")
	}
	cur, err := readCurrency(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	if kind != "" && !slices.Contains(mrrKinds, kind) {
		return apierr.Invalid("kind", "kind must be one of %s", strings.Join(mrrKinds, ", "))
	}
	sub := q.Get("subscription_id")
	if sub != "" && !ids.Valid(sub, ids.Subscription) {
		return apierr.Invalid("subscription_id", "subscription_id must be a sub_ id")
	}
	from, to, err := httpx.TimeRange(r, "created")
	if err != nil {
		return err
	}
	out, more, err := s.ListMovements(r.Context(), httpx.Scope(r), pg, cur, kind, sub, from, to)
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}
