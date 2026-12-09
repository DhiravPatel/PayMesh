// Package anomaly looks for unusual business activity (ASVS V11.1.7, V11.1.8). It only reports:
// nothing is ever blocked here.
//
// Refund bursts: money leaves through refunds, so a stolen key or account shows up as many refunds
// in a short time. Every 5 minutes the worker compares the refunds each tenant created in the last
// hour, per environment, with that tenant's own busy hours of the 28 days before. The usual busy
// hour is the third-highest of the 28 daily peaks: a weekly refund run counts as usual, one or two
// earlier bursts do not. The last hour is a burst when either
//
//   - it has at least 20 refunds and more than 3 times the refunds of the usual busy hour, or
//   - in one currency it has at least 3 refunds, worth more than 3 times the usual busy hour and at
//     least 20 average refunds. This needs 10 earlier refunds in the currency.
//
// Refunds PayMesh made for duplicate captures and refunds the provider reported on its own are left
// out: provider outages cause many of those.
package anomaly

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/notify"
)

const (
	// JobRefundBurst is the recurring check.
	JobRefundBurst = "security.refund_burst"
	// ActionRefundBurst is the audit event of a burst, at most one per tenant and environment an hour.
	ActionRefundBurst = "security.refund_burst"

	checkEvery   = 5 * time.Minute
	window       = time.Hour
	baselineDays = 28
	usualRank    = 2 // index of the usual busy hour among the daily peaks, highest first

	minRefunds      = 20 // by count
	minValueRefunds = 3  // by value
	minHistory      = 10 // earlier refunds needed for an average value
	factor          = 3
)

// Detector finds refund bursts.
type Detector struct {
	DB   *db.DB
	Mail *notify.Mailer
	Log  *slog.Logger
	Now  func() time.Time
}

var burstsTotal = metrics.Default.NewCounterVec(metrics.RefundBurstsTotal,
	"Refund bursts detected (internal/anomaly), by environment.", "environment")

// Register adds the recurring check to a worker.
func (d *Detector) Register(r *jobs.Runner) {
	// Prometheus sees no increase in a series that starts at 1.
	burstsTotal.With("live")
	burstsTotal.With("test")
	r.Handle(JobRefundBurst, 2*time.Minute, func(ctx context.Context, _ *jobs.Job) error { return d.Check(ctx) })
	r.Every(jobs.Cron{Kind: JobRefundBurst, Interval: checkEvery})
}

// bucket is the refunds of one currency in one hour; hour counts back from the start of the window.
type bucket struct {
	hour     int
	currency string
	count    int
	amount   float64 // minor units
}

// burst describes what was unusual about the last hour.
type burst struct {
	refunds, usual int
	// byValue: the currencies whose value alone is unusual.
	byValue []string
	byCount bool
	amounts map[string]int64 // minor units, per currency
}

// usualHour is the third-highest daily peak of the hourly values (by hours before the window).
func usualHour(hours map[int]float64) float64 {
	peaks := make([]float64, baselineDays)
	for h, v := range hours {
		if day := h / 24; day >= 0 && day < baselineDays {
			peaks[day] = math.Max(peaks[day], v)
		}
	}
	slices.Sort(peaks)
	return peaks[baselineDays-1-usualRank]
}

// judge compares the last hour with the history; nil when it is not unusual.
func judge(last, history []bucket) *burst {
	b := &burst{amounts: map[string]int64{}}
	counts := map[int]float64{}
	for _, h := range history {
		counts[h.hour] += float64(h.count)
	}
	b.usual = int(usualHour(counts))
	for _, l := range last {
		b.refunds += l.count
		b.amounts[l.currency] = int64(l.amount)
		if l.count < minValueRefunds {
			continue
		}
		values, n, total := map[int]float64{}, 0, 0.0
		for _, h := range history {
			if h.currency == l.currency {
				values[h.hour] += h.amount
				n += h.count
				total += h.amount
			}
		}
		if n >= minHistory && l.amount > factor*usualHour(values) && l.amount >= minRefunds*total/float64(n) {
			b.byValue = append(b.byValue, l.currency)
		}
	}
	b.byCount = b.refunds >= minRefunds && b.refunds > factor*b.usual
	if !b.byCount && len(b.byValue) == 0 {
		return nil
	}
	slices.Sort(b.byValue)
	return b
}

// Check looks at every tenant once. A tenant that fails does not stop the others.
func (d *Detector) Check(ctx context.Context) error {
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	last := map[db.Scope][]bucket{}
	err := d.DB.System(ctx, func(tx db.Tx) error {
		// One index range per tenant and environment: refunds has no index on created_at alone.
		rows, err := tx.Query(ctx, `SELECT t.id, e.env, r.currency, r.n, r.amount FROM tenants t CROSS JOIN (VALUES ('test'), ('live')) e(env)
			CROSS JOIN LATERAL (SELECT currency, count(*) AS n, sum(amount)::float8 AS amount FROM refunds
				WHERE tenant_id = t.id AND environment = e.env AND created_at > $1 AND created_at <= $2 AND origin = 'merchant'
				GROUP BY currency) r`, now.Add(-window), now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sc db.Scope
			var b bucket
			if err := rows.Scan(&sc.TenantID, &sc.Environment, &b.currency, &b.count, &b.amount); err != nil {
				return err
			}
			last[sc] = append(last[sc], b)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var errs []error
	for sc, l := range last {
		n := 0
		for _, b := range l {
			n += b.count
		}
		if n < minValueRefunds {
			continue
		}
		if err := d.checkTenant(ctx, sc, l, now); err != nil {
			errs = append(errs, err)
			d.Log.Error("refund burst check failed", "tenant_id", sc.TenantID, "environment", sc.Environment, "error", err)
		}
	}
	return errors.Join(errs...)
}

func (d *Detector) checkTenant(ctx context.Context, sc db.Scope, last []bucket, now time.Time) error {
	history, err := d.history(ctx, sc, now.Add(-window))
	if err != nil {
		return err
	}
	b := judge(last, history)
	if b == nil {
		return nil
	}
	details := map[string]any{"refunds": b.refunds, "usual_busy_hour": b.usual, "amounts": b.amounts,
		"window_start": now.Add(-window).UTC().Format(time.RFC3339), "window_end": now.UTC().Format(time.RFC3339)}
	if b.byCount {
		details["by_count"] = true
	}
	if len(b.byValue) > 0 {
		details["by_value"] = b.byValue
	}
	var top string
	reported := false
	err = d.DB.System(ctx, func(tx db.Tx) error {
		// A retried and a scheduled run may overlap: one of them reports.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, ActionRefundBurst+":"+sc.TenantID+":"+sc.Environment); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events WHERE tenant_id = $1 AND action = $2 AND environment = $3 AND created_at > $4)`,
			sc.TenantID, ActionRefundBurst, sc.Environment, now.Add(-window)).Scan(&reported); err != nil || reported {
			return err
		}
		// Who created most of them: the first thing an investigation needs.
		var n int
		if err := tx.QueryRow(ctx, `SELECT coalesce(created_by, ''), count(*) FROM refunds
			WHERE tenant_id = $1 AND environment = $2 AND created_at > $3 AND created_at <= $4 AND origin = 'merchant'
			GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 1`, sc.TenantID, sc.Environment, now.Add(-window), now).Scan(&top, &n); err != nil {
			return err
		}
		if top != "" {
			details["top_actor"], details["top_actor_refunds"] = top, n
		}
		// Test refunds move no money: they are recorded, not e-mailed.
		if sc.Environment == "live" {
			if err := d.mailOwners(ctx, tx, sc, b, now, top, n); err != nil {
				return err
			}
		}
		// Last, because it holds the audit chain's lock until the commit.
		_, err := audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem,
			Action: ActionRefundBurst, ObjectType: "tenant", ObjectID: sc.TenantID, Details: details})
		return err
	})
	if err != nil || reported {
		return err
	}
	burstsTotal.With(sc.Environment).Inc()
	d.Log.Warn("refund burst", "tenant_id", sc.TenantID, "environment", sc.Environment, "refunds", b.refunds, "usual_busy_hour", b.usual,
		"amounts", b.amounts, "by_count", b.byCount, "by_value", b.byValue, "top_actor", top)
	return nil
}

// history returns the hourly refunds of the 28 days before start.
func (d *Detector) history(ctx context.Context, sc db.Scope, start time.Time) ([]bucket, error) {
	var out []bucket
	err := d.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT floor(extract(epoch FROM $3::timestamptz - created_at) / 3600)::int, currency, count(*), sum(amount)::float8
			FROM refunds WHERE tenant_id = $1 AND environment = $2 AND created_at <= $3 AND created_at > $4 AND origin = 'merchant'
			GROUP BY 1, 2`, sc.TenantID, sc.Environment, start, start.Add(-baselineDays*24*time.Hour))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b bucket
			if err := rows.Scan(&b.hour, &b.currency, &b.count, &b.amount); err != nil {
				return err
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	return out, err
}

func (d *Detector) mailOwners(ctx context.Context, tx db.Tx, sc db.Scope, b *burst, now time.Time, top string, topRefunds int) error {
	if !d.Mail.Enabled() {
		return nil
	}
	n := notify.RefundBurst{TenantID: sc.TenantID, Since: now.Add(-window), Until: now, Refunds: b.refunds, UsualBusyHour: b.usual, TopActor: top, TopActorRefunds: topRefunds}
	for cur, a := range b.amounts {
		dec, err := sdk.FormatDecimal(a, cur)
		if err != nil {
			continue // a currency this build does not know: the count says enough
		}
		n.Amounts = append(n.Amounts, cur+" "+dec)
	}
	slices.Sort(n.Amounts)
	rows, err := tx.Query(ctx, `SELECT u.email, t.name FROM memberships m JOIN users u ON u.id = m.user_id JOIN tenants t ON t.id = m.tenant_id
		WHERE m.tenant_id = $1 AND m.role = 'owner' AND u.status = 'active' ORDER BY u.id`, sc.TenantID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email, &n.Tenant); err != nil {
			return err
		}
		owners = append(owners, email)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, n.To = range owners {
		// An owner without a deliverable address (admin@localhost) must not keep it from the others.
		if err := d.Mail.RefundBurst(ctx, tx, n); err != nil && !errors.Is(err, notify.ErrRecipient) {
			return err
		}
	}
	return nil
}
