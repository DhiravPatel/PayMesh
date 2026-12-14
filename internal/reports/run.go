package reports

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/analytics"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/tenant"
)

// Jobs.
const (
	JobDue  = "reports.due"  // cron: start the reports that are due
	JobSend = "reports.send" // one report
)

const (
	dueBatch    = 500
	dueBudget   = 40 * time.Second // of the cron's minute
	maxSendTry  = 12               // about a day with the queue's backoff
	exportCheck = 30 * time.Second // how often a report waits for its export
	exportWait  = 6 * time.Hour    // then it gives up
)

// Register installs the cron that finds due schedules and the job that sends a report.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobDue, time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Due(ctx) })
	r.Every(jobs.Cron{Kind: JobDue, Interval: time.Minute})
	r.Handle(JobSend, 2*time.Minute, func(ctx context.Context, j *jobs.Job) error {
		sc, ok := j.Scope()
		var p struct {
			RunID string `json:"report_run_id"`
		}
		if err := j.Decode(&p); err != nil || !ok || p.RunID == "" {
			return &jobs.Permanent{Err: errors.New("reports.send job without a report")}
		}
		err := s.Send(ctx, sc, p.RunID)
		var again *jobs.RetryAfter
		if err != nil && !errors.As(err, &again) && j.Attempts >= j.MaxAttempts {
			s.fail(ctx, sc, p.RunID, "PayMesh could not make the report")
			return &jobs.Permanent{Err: err}
		}
		return err
	})
}

// Due starts the reports of the schedules whose time has come and moves each schedule on to its next
// time. After an outage a schedule sends the report of its latest period only.
func (s *Service) Due(ctx context.Context) error {
	// Many accounts send at the same hour: keep going while whole batches come back.
	for start := time.Now(); time.Since(start) < dueBudget; {
		n, err := s.due(ctx)
		if err != nil || n < dueBatch {
			return err
		}
	}
	return nil
}

// due starts one batch of due schedules and reports how many it found.
func (s *Service) due(ctx context.Context) (n int, err error) {
	return n, s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+scheduleCols+` FROM report_schedules WHERE status = 'active' AND next_run_at <= $1
			ORDER BY next_run_at LIMIT $2 FOR UPDATE SKIP LOCKED`, s.now(), dueBatch)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*schedule, error) { return scanSchedule(row) })
		if err != nil {
			return err
		}
		n = len(list)
		for _, x := range list {
			t, err := s.Tenants.Get(ctx, x.sc.TenantID)
			if err != nil {
				return err
			}
			loc, now := location(t), s.now()
			from, to := x.period(x.latest(now, loc), loc)
			if t.Status == "active" {
				if _, err := s.newRun(ctx, tx, x, from, to, false); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE report_schedules SET next_run_at = $2 WHERE id = $1`, x.ID, x.next(now, loc)); err != nil {
				return err
			}
		}
		return nil
	})
}

// newRun records a report of x for [from, to) and queues its sending. A scheduled report of a period
// that was already made is not made again.
func (s *Service) newRun(ctx context.Context, tx db.Tx, x *schedule, from, to time.Time, manual bool) (*Run, error) {
	run, err := scanRun(tx.QueryRow(ctx, `INSERT INTO report_runs (id, tenant_id, environment, schedule_id, period_from, period_to, manual)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (schedule_id, period_from) WHERE NOT manual DO NOTHING RETURNING `+runCols,
		ids.New(ids.ReportRun), x.sc.TenantID, x.sc.Environment, x.ID, from, to, manual))
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return run, jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobSend, TenantID: x.sc.TenantID, Environment: x.sc.Environment, MaxAttempts: maxSendTry,
		Payload: map[string]string{"report_run_id": run.ID}, UniqueKey: JobSend + ":" + run.ID})
}

// Send makes and e-mails one report.
func (s *Service) Send(ctx context.Context, sc db.Scope, runID string) error {
	var run *Run
	var x *schedule
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		if run, err = scanRun(tx.QueryRow(ctx, `SELECT `+runCols+` FROM report_runs WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			runID, sc.TenantID, sc.Environment)); err != nil {
			return err
		}
		x, err = scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM report_schedules WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			run.ScheduleID, sc.TenantID, sc.Environment))
		return err
	})
	if errors.Is(err, db.ErrNotFound) || err == nil && run.Status != "pending" {
		return nil // deleted, or done
	}
	if err != nil {
		return err
	}
	t, err := s.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	if t.Status != "active" {
		s.fail(ctx, sc, runID, "the account is not active")
		return nil
	}
	if !s.Mail.Enabled() {
		s.fail(ctx, sc, runID, "this server does not send e-mail (PAYMESH_EMAIL_TRANSPORT)")
		return nil
	}
	to, err := s.members(ctx, sc, x.Recipients, x.Kind)
	if err != nil {
		return err
	}
	if len(to) == 0 {
		s.fail(ctx, sc, runID, "none of its recipients is a member who may see it any more")
		return nil
	}
	var subject, text string
	loc := location(t)
	from, until := run.PeriodFrom.In(loc), run.PeriodTo.In(loc)
	// The schedule may have changed since the period of this report was chosen (an export can wait
	// hours): the e-mail names and compares the period the report covers.
	y := *x
	y.Frequency = frequencyOf(from, until, x.Frequency)
	x = &y
	if x.Kind == KindExport {
		e, err := s.export(ctx, sc, x, run)
		if err != nil || e == nil {
			return err
		}
		subject, text = s.exportMail(t, x, e, from, until)
	} else {
		if subject, text, err = s.summary(ctx, t, x, from, until); err != nil {
			return err
		}
	}
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM report_runs WHERE id = $1 AND tenant_id = $2 AND environment = $3 FOR UPDATE`,
			runID, sc.TenantID, sc.Environment).Scan(&status); err != nil || status != "pending" {
			return db.NotFound(err)
		}
		// A member whose stored address cannot be used is left out, not everyone's report.
		var ids []string
		for _, m := range to {
			err := s.Mail.Enqueue(ctx, tx, notify.Message{To: m.Email, Kind: "report", Subject: subject, Text: text})
			if errors.Is(err, notify.ErrRecipient) {
				s.Log.Warn("report recipient's e-mail address cannot be used", "report_run_id", runID, "user_id", m.ID)
				continue
			}
			if err != nil {
				return err
			}
			ids = append(ids, m.ID)
		}
		if len(ids) == 0 {
			return errNoAddress
		}
		if _, err := tx.Exec(ctx, `UPDATE report_runs SET status = 'sent', recipients = $4, sent_at = $5 WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			runID, sc.TenantID, sc.Environment, len(ids), s.now()); err != nil {
			return err
		}
		_, err := audit.Write(ctx, tx, audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: audit.ActorSystem, ActorID: JobSend,
			Action: "report.sent", ObjectType: "report_schedule", ObjectID: x.ID, Details: map[string]any{"run_id": runID, "recipients": ids}})
		return err
	})
	if errors.Is(err, errNoAddress) {
		s.fail(ctx, sc, runID, "none of its recipients has an e-mail address that can be used")
		return nil
	}
	return err
}

// errNoAddress: no recipient of a report has a usable e-mail address.
var errNoAddress = errors.New("reports: no usable e-mail address")

// fail marks a report that cannot be sent.
func (s *Service) fail(ctx context.Context, sc db.Scope, runID, why string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE report_runs SET status = 'failed', error = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND status = 'pending'`,
			runID, sc.TenantID, sc.Environment, why)
		return err
	}); err != nil {
		s.Log.Error("report not marked failed", "report_run_id", runID, "error", err)
	}
	s.Log.Warn("report not sent", "report_run_id", runID, "reason", why)
}

// export creates the export of a report, or returns it once it is ready (nil while it is built).
func (s *Service) export(ctx context.Context, sc db.Scope, x *schedule, run *Run) (*exports.Export, error) {
	if run.ExportID == "" {
		_, err := s.Exports.Create(ctx, sc, exports.CreateParams{Objects: x.Objects, Format: x.Format, From: run.PeriodFrom.Time, To: run.PeriodTo.Time,
			CreatedBy: "system:report",
			Within: func(ctx context.Context, tx db.Tx, exportID string) error {
				tag, err := tx.Exec(ctx, `UPDATE report_runs SET export_id = $4 WHERE id = $1 AND tenant_id = $2 AND environment = $3 AND export_id IS NULL`,
					run.ID, sc.TenantID, sc.Environment, exportID)
				if err == nil && tag.RowsAffected() == 0 {
					err = errors.New("reports: the export of this report exists already")
				}
				return err
			}})
		if err != nil {
			return nil, err
		}
		return nil, &jobs.RetryAfter{After: exportCheck, Reason: "the export is being made"}
	}
	e, err := s.Exports.Get(ctx, sc, run.ExportID)
	if err != nil {
		return nil, err
	}
	switch exports.APIStatus(e.Status) {
	case "completed":
		return e, nil
	case "queued", "running":
		if s.now().Sub(run.CreatedAt.Time) > exportWait {
			s.fail(ctx, sc, run.ID, "the export took too long")
			return nil, nil
		}
		return nil, &jobs.RetryAfter{After: exportCheck, Reason: "the export is being made"}
	}
	s.fail(ctx, sc, run.ID, "the export could not be made")
	return nil, nil
}

// link is a dashboard link in the right account and mode.
func (s *Service) link(path string, sc db.Scope) string {
	return s.Mail.Link(path + "?" + url.Values{"mode": {sc.Environment}, "account": {sc.TenantID}}.Encode())
}

func periodText(x *schedule, from, until time.Time) string {
	last := until.AddDate(0, 0, -1)
	switch x.Frequency {
	case Monthly:
		return from.Format("January 2006")
	case Weekly:
		return from.Format("2 Jan") + " – " + last.Format("2 Jan 2006")
	}
	return from.Format("Monday 2 January 2006")
}

func (s *Service) exportMail(t *tenant.Tenant, x *schedule, e *exports.Export, from, until time.Time) (string, string) {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nThe export \"%s\" of %s for %s is ready", oneLine(x.Name), oneLine(t.Name), periodText(x, from, until))
	if e.RowCount != nil {
		fmt.Fprintf(&b, ", with %s", plural(*e.RowCount, "row", "rows"))
	}
	b.WriteString(".\n\nDownload it after signing in to PayMesh:\n" + s.link("/dashboard/reports/"+x.ID, x.sc) + "\n")
	if e.ExpiresAt != nil {
		fmt.Fprintf(&b, "\nIt can be downloaded until %s.\n", e.ExpiresAt.Format("2 January 2006"))
	}
	b.WriteString(footer(x))
	return fmt.Sprintf("%s: %s for %s", oneLine(x.Name), oneLine(t.Name), periodText(x, from, until)), b.String()
}

func footer(x *schedule) string {
	f := "\nYou receive this report as a member of the account. Who receives it is set under Reports in the dashboard.\n"
	if x.sc.Environment == "test" {
		f = "\nThis report is of test mode: no real money moved.\n" + f
	}
	return f
}

// summary writes the summary of a period.
func (s *Service) summary(ctx context.Context, t *tenant.Tenant, x *schedule, from, until time.Time) (string, string, error) {
	// Compared with the calendar period before: a month with the month before, not with as many days.
	p := analytics.BusinessParams{From: from, To: until, Currency: x.Currency, Interval: "day", Before: previous(x.Frequency, from)}
	rev, err := s.Analytics.Revenue(ctx, x.sc, p)
	if err != nil {
		return "", "", err
	}
	p.Limit = 5
	methods, err := s.Analytics.Breakdown(ctx, x.sc, "method", p)
	if err != nil {
		return "", "", err
	}
	p.Limit = 3
	failures, err := s.Analytics.Breakdown(ctx, x.sc, "failure_code", p)
	if err != nil {
		return "", "", err
	}
	p.Limit = 0
	cust, err := s.Analytics.Customers(ctx, x.sc, p)
	if err != nil {
		return "", "", err
	}
	return summaryText(t, x, from, until, rev, methods, failures, cust, s.link("/dashboard/analytics", x.sc))
}

func money(amount int64, cur string) string {
	if v := checkout.FormatAmount(amount, cur); v != "" {
		return v
	}
	return fmt.Sprintf("%d %s", amount, cur)
}

func pct(f float64) string { return fmt.Sprintf("%.1f%%", f*100) }

// changeText is "+12% on the period before", "" without one.
func changeText(f *float64, before string) string {
	if f == nil {
		return ""
	}
	sign := "+"
	if *f < 0 {
		sign = "−"
	}
	v := *f * 100
	if v < 0 {
		v = -v
	}
	return fmt.Sprintf(" (%s%.0f%% on %s)", sign, v, before)
}

func summaryText(t *tenant.Tenant, x *schedule, from, until time.Time, rev *analytics.Revenue, methods, failures *analytics.Breakdown,
	cust *analytics.CustomerAnalytics, link string) (string, string, error) {
	cur, c := rev.Currency, rev.Current
	before := map[string]string{Daily: "the day before", Weekly: "the week before", Monthly: "the month before"}[x.Frequency]
	var b strings.Builder
	period := periodText(x, from, until)
	fmt.Fprintf(&b, "Hello,\n\nThis is the %s summary of %s for %s, in %s.\n\n", x.Frequency, oneLine(t.Name), period, cur)
	line := func(label, value string) { fmt.Fprintf(&b, "%-22s %s\n", label, value) }
	line("Gross volume", money(c.GrossVolume, cur)+changeText(rev.Change.GrossVolume, before))
	line("Net volume", money(c.NetVolume, cur)+changeText(rev.Change.NetVolume, before))
	line("Successful payments", fmt.Sprintf("%d of %d", c.Succeeded, c.Payments)+changeText(rev.Change.Succeeded, before))
	if c.Payments > 0 {
		line("Success rate", pct(c.SuccessRate))
	}
	if c.Succeeded > 0 {
		line("Average payment", money(c.AverageOrderValue, cur))
	}
	line("Refunds", fmt.Sprintf("%d, %s", c.Refunds, money(c.RefundedAmount, cur)))
	line("Disputes opened", fmt.Sprintf("%d, %s", c.Disputes, money(c.DisputedAmount, cur)))
	if fees := c.FeesReported; fees > 0 {
		line("Fees reported", money(fees, cur))
	}
	paying := fmt.Sprintf("%d (%d new, %d returning)", cust.PayingCustomers, cust.NewCustomers, cust.ReturningCustomers)
	if cust.GuestPayments > 0 { // buyers without a customer record, such as on payment pages
		paying += fmt.Sprintf(", and %s without a customer", plural(cust.GuestPayments, "payment", "payments"))
	}
	line("Paying customers", paying)
	if len(methods.Rows) > 0 {
		b.WriteString("\nPayment methods\n")
		for _, r := range methods.Rows {
			if r.Payments == 0 {
				continue
			}
			label := r.Label
			if label == "" {
				label = methodNames[r.Key]
			}
			if label == "" {
				label = r.Key
			}
			fmt.Fprintf(&b, "  %-20s %s, %d payments, %s succeeded\n", oneLine(label), money(r.GrossVolume, cur), r.Payments, pct(r.SuccessRate))
		}
	}
	if len(failures.Rows) > 0 {
		b.WriteString("\nMost common failures\n")
		for _, r := range failures.Rows {
			fmt.Fprintf(&b, "  %-20s %d\n", oneLine(r.Key), r.Failed)
		}
	}
	fmt.Fprintf(&b, "\nSee more in PayMesh:\n%s\n", link)
	b.WriteString(footer(x))
	return fmt.Sprintf("%s: %s for %s", oneLine(x.Name), oneLine(t.Name), period), b.String(), nil
}

var methodNames = map[string]string{"upi": "UPI", "card": "Card", "netbanking": "Net banking", "wallet": "Wallet", "emi": "EMI",
	"bnpl": "Pay later (BNPL)", "paylater": "Pay later", "bank_transfer": "Bank transfer", "international_apm": "International methods"}

// oneLine keeps text of the account on one line.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
