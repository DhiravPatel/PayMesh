// Package reports e-mails scheduled reports: a summary of the business (sales, refunds, disputes,
// customers, payment methods and failures) or an export of the records, for the last day, week or
// month in the account's time zone.
//
// Reports go only to members of the account who may see what they hold: the summary needs
// analytics:read, an export exports:write. Who may is looked up again for every report, so a member
// who left or lost the permission gets nothing. An export is not attached: the e-mail links to the
// dashboard, where it is downloaded after signing in.
//
// Each period of a schedule is sent once: the cron that finds due schedules writes the report's run
// row (unique per schedule and period) and moves the schedule on in one transaction, and the e-mails
// are queued in the transaction that marks the run sent.
package reports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/analytics"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Kinds of report.
const (
	KindSummary = "summary"
	KindExport  = "export"
)

// Frequencies.
const (
	Daily   = "daily"
	Weekly  = "weekly"
	Monthly = "monthly"
)

const (
	maxSchedules  = 20 // per account and environment
	maxRecipients = 20
	maxManualHour = 10 // "send now" per account an hour
)

// Service manages schedules and sends reports.
type Service struct {
	DB        *db.DB
	Tenants   *tenant.Cache
	Analytics *analytics.Service
	Exports   *exports.Service
	Mail      *notify.Mailer
	Log       *slog.Logger
	Now       func() time.Time // tests
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// scopeOf is the permission a recipient of a kind of report needs.
func scopeOf(kind string) string {
	if kind == KindExport {
		return auth.ScopeExports
	}
	return auth.ScopeAnalyticsRead
}

// schedule is a report_schedules row.
type schedule struct {
	ID, Name, Kind, Frequency, Status string
	sc                                db.Scope
	Weekday, MonthDay                 *int
	Hour                              int
	Currency, Format                  string
	Objects, Recipients               []string
	NextRunAt                         *time.Time
	CreatedAt, UpdatedAt              time.Time
}

const scheduleCols = `id, tenant_id, environment, name, kind, frequency, weekday, month_day, hour, coalesce(currency,''), objects,
	coalesce(format,''), recipients, status, next_run_at, created_at, updated_at`

func scanSchedule(row pgx.Row) (*schedule, error) {
	var x schedule
	err := row.Scan(&x.ID, &x.sc.TenantID, &x.sc.Environment, &x.Name, &x.Kind, &x.Frequency, &x.Weekday, &x.MonthDay, &x.Hour, &x.Currency,
		&x.Objects, &x.Format, &x.Recipients, &x.Status, &x.NextRunAt, &x.CreatedAt, &x.UpdatedAt)
	x.Currency = strings.TrimSpace(x.Currency)
	return &x, db.NotFound(err)
}

// ScheduleObject is the report_schedule representation.
type ScheduleObject struct {
	ID         string      `json:"id"`
	Object     string      `json:"object"`
	Name       string      `json:"name"`
	Kind       string      `json:"kind"`
	Frequency  string      `json:"frequency"`
	Weekday    *int        `json:"weekday,omitempty"`
	MonthDay   *int        `json:"month_day,omitempty"`
	Hour       int         `json:"hour"`
	Currency   string      `json:"currency,omitempty"`
	Objects    []string    `json:"objects,omitempty"`
	Format     string      `json:"format,omitempty"`
	Recipients []string    `json:"recipients"`
	Status     string      `json:"status"`
	NextRunAt  *stamp.Time `json:"next_run_at"`
	Livemode   bool        `json:"livemode"`
	CreatedAt  stamp.Time  `json:"created_at"`
	UpdatedAt  stamp.Time  `json:"updated_at"`
}

func (x *schedule) render() *ScheduleObject {
	o := &ScheduleObject{ID: x.ID, Object: "report_schedule", Name: x.Name, Kind: x.Kind, Frequency: x.Frequency, Weekday: x.Weekday,
		MonthDay: x.MonthDay, Hour: x.Hour, Currency: x.Currency, Objects: x.Objects, Format: x.Format, Recipients: x.Recipients,
		Status: x.Status, Livemode: x.sc.Environment == "live", CreatedAt: stamp.At(x.CreatedAt), UpdatedAt: stamp.At(x.UpdatedAt)}
	if x.Status == "active" {
		o.NextRunAt = stamp.Ptr(x.NextRunAt)
	}
	return o
}

// ---------------- when ----------------

// location is the account's time zone.
func location(t *tenant.Tenant) *time.Location {
	if t != nil && t.Timezone != "" {
		if loc, err := time.LoadLocation(t.Timezone); err == nil {
			return loc
		}
	}
	return time.UTC
}

func day(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

// next is the first time after `after` that x is due: its hour on a day it runs, in loc. A local
// hour that a clock change skips runs at the hour after it.
func (x *schedule) next(after time.Time, loc *time.Location) time.Time {
	d := day(after, loc)
	for range 64 {
		if x.runsOn(d) {
			at := time.Date(d.Year(), d.Month(), d.Day(), x.Hour, 0, 0, 0, loc)
			if at.Hour() != x.Hour { // the hour does not exist that day: Go may move it back
				at = time.Date(d.Year(), d.Month(), d.Day(), x.Hour+1, 0, 0, 0, loc)
			}
			if at.After(after) {
				return at.UTC()
			}
		}
		d = time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
	}
	return after.Add(24 * time.Hour) // not reached: every schedule runs within 31 days
}

// latest is the last time x was due at or before now, counting from its next_run_at: after an
// outage of the cron, only the report of the latest period is sent, not that of the first one missed.
func (x *schedule) latest(now time.Time, loc *time.Location) time.Time {
	at := *x.NextRunAt
	for n := x.next(at, loc); !n.After(now); n = x.next(n, loc) {
		at = n
	}
	return at
}

// frequencyOf is the frequency whose period [from, until) is, local midnights in its location; def
// when it is none of them.
func frequencyOf(from, until time.Time, def string) string {
	switch {
	case from.AddDate(0, 0, 1).Equal(until):
		return Daily
	case from.AddDate(0, 0, 7).Equal(until):
		return Weekly
	case from.AddDate(0, 1, 0).Equal(until):
		return Monthly
	}
	return def
}

// previous starts the period of a frequency before the one starting at from (a local midnight).
func previous(frequency string, from time.Time) time.Time {
	switch frequency {
	case Weekly:
		return from.AddDate(0, 0, -7)
	case Monthly:
		return from.AddDate(0, -1, 0)
	}
	return from.AddDate(0, 0, -1)
}

func (x *schedule) runsOn(d time.Time) bool {
	switch x.Frequency {
	case Weekly:
		wd := int(d.Weekday())
		if wd == 0 {
			wd = 7
		}
		return x.Weekday != nil && wd == *x.Weekday
	case Monthly:
		return x.MonthDay != nil && d.Day() == *x.MonthDay
	}
	return true
}

// period is what a report sent at `at` covers: the day, the week (Monday to Sunday) or the calendar
// month before the day it is sent, in loc.
func (x *schedule) period(at time.Time, loc *time.Location) (from, to time.Time) {
	d := day(at, loc)
	switch x.Frequency {
	case Weekly:
		wd := int(d.Weekday())
		if wd == 0 {
			wd = 7
		}
		to = time.Date(d.Year(), d.Month(), d.Day()-(wd-1), 0, 0, 0, 0, loc)
		from = time.Date(to.Year(), to.Month(), to.Day()-7, 0, 0, 0, 0, loc)
	case Monthly:
		to = time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, loc)
		from = time.Date(to.Year(), to.Month()-1, 1, 0, 0, 0, 0, loc)
	default:
		to = d
		from = time.Date(d.Year(), d.Month(), d.Day()-1, 0, 0, 0, 0, loc)
	}
	return from.UTC(), to.UTC()
}

// ---------------- checks ----------------

// check validates a schedule, as created or changed. Recipients are checked when they are new: a
// member who left later is skipped when a report is sent, and does not stop the schedule from being
// changed or paused.
func (s *Service) check(ctx context.Context, x *schedule, recipients bool) error {
	x.Name = strings.TrimSpace(x.Name)
	if n := utf8.RuneCountInString(x.Name); n == 0 || n > 100 || sdk.ContainsPAN(x.Name) {
		return apierr.Invalid("name", "name must be 1 to 100 characters")
	}
	switch x.Kind {
	case KindSummary:
		if len(x.Objects) > 0 || x.Format != "" {
			return apierr.Invalid("objects", "objects and format are for reports of kind export")
		}
		if x.Currency = strings.ToUpper(x.Currency); x.Currency != "" && !sdk.ValidCurrency(x.Currency) {
			return apierr.Param("currency_invalid", "currency", "currency must be an ISO 4217 code")
		}
	case KindExport:
		if x.Currency != "" {
			return apierr.Invalid("currency", "currency is for reports of kind summary")
		}
		if len(x.Objects) == 0 {
			return apierr.Invalid("objects", "objects must list at least one of %s", strings.Join(exports.Objects, ", "))
		}
		seen := map[string]bool{}
		for _, o := range x.Objects {
			if !slices.Contains(exports.Objects, o) || seen[o] {
				return apierr.Invalid("objects", "objects must list each of %s at most once", strings.Join(exports.Objects, ", "))
			}
			seen[o] = true
		}
		if x.Format == "" {
			x.Format = "csv"
		}
		if x.Format != "csv" && x.Format != "jsonl" {
			return apierr.Invalid("format", "format must be csv or jsonl")
		}
	default:
		return apierr.Invalid("kind", "kind must be summary or export")
	}
	switch x.Frequency {
	case Daily:
		if x.Weekday != nil || x.MonthDay != nil {
			return apierr.Invalid("frequency", "a daily report has no weekday or month_day")
		}
	case Weekly:
		if x.Weekday == nil || *x.Weekday < 1 || *x.Weekday > 7 || x.MonthDay != nil {
			return apierr.Invalid("weekday", "a weekly report needs weekday, 1 (Monday) to 7 (Sunday), and no month_day")
		}
	case Monthly:
		if x.MonthDay == nil || *x.MonthDay < 1 || *x.MonthDay > 28 || x.Weekday != nil {
			return apierr.Invalid("month_day", "a monthly report needs month_day, 1 to 28, and no weekday")
		}
	default:
		return apierr.Invalid("frequency", "frequency must be daily, weekly or monthly")
	}
	if x.Hour < 0 || x.Hour > 23 {
		return apierr.Invalid("hour", "hour must be 0 to 23, in the account's time zone")
	}
	if len(x.Recipients) == 0 || len(x.Recipients) > maxRecipients {
		return apierr.Invalid("recipients", "recipients must list 1 to %d members of the account", maxRecipients)
	}
	var out []string
	for _, r := range x.Recipients {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	x.Recipients = out
	if !recipients {
		return nil
	}
	members, err := s.members(ctx, x.sc, x.Recipients, x.Kind)
	if err != nil {
		return err
	}
	for _, r := range x.Recipients {
		if !slices.ContainsFunc(members, func(m member) bool { return m.ID == r }) {
			return apierr.Invalid("recipients", "%s is not a member of this account who may see this report (%s)", r, scopeOf(x.Kind))
		}
	}
	return nil
}

// member is a recipient who may receive a report.
type member struct{ ID, Email string }

// members returns those of ids who are active members of the account and may see a kind of report
// in its environment.
func (s *Service) members(ctx context.Context, sc db.Scope, ids []string, kind string) ([]member, error) {
	var out []member
	err := s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT u.id, u.email::text, m.role FROM memberships m JOIN users u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND u.id = ANY($2) AND u.status = 'active' ORDER BY u.id`, sc.TenantID, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m member
			var role string
			if err := rows.Scan(&m.ID, &m.Email, &role); err != nil {
				return err
			}
			p := auth.Principal{Kind: auth.KindUser, Role: role, TenantID: sc.TenantID, Environment: sc.Environment}
			if p.Can(scopeOf(kind)) {
				out = append(out, m)
			}
		}
		return rows.Err()
	})
	return out, err
}

var errNotFound = errors.New("reports: not found")

func missing(err error, id string) error {
	if errors.Is(err, db.ErrNotFound) || errors.Is(err, errNotFound) {
		return apierr.Missing("report_schedule", id)
	}
	return err
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
