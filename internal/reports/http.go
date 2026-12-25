package reports

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Routes registers the report schedule API. Reading needs analytics:read; creating, changing,
// deleting and sending exports:write.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/admin/report_schedules", s.handleCreate)
	httpx.Route(m, "GET /v1/admin/report_schedules", s.handleList)
	httpx.Route(m, "GET /v1/admin/report_schedules/{id}", s.handleGet)
	httpx.Route(m, "PATCH /v1/admin/report_schedules/{id}", s.handleUpdate)
	httpx.Route(m, "DELETE /v1/admin/report_schedules/{id}", s.handleDelete)
	httpx.Route(m, "POST /v1/admin/report_schedules/{id}/send", s.handleSend)
	httpx.Route(m, "GET /v1/admin/report_schedules/{id}/runs", s.handleRuns)
	httpx.Route(m, "GET /v1/admin/report_recipients", s.handleRecipients)
}

// Recipient is a member of the account who may receive a kind of report.
type Recipient struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	Name   string `json:"name,omitempty"`
	Email  string `json:"email"`
	Role   string `json:"role"`
}

// handleRecipients lists the members who may receive a kind of report, for whoever may schedule
// one: finance users and auditors cannot list the account's users otherwise.
func (s *Service) handleRecipients(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	kind := r.URL.Query().Get("kind")
	if kind != KindSummary && kind != KindExport {
		return apierr.Invalid("kind", "kind must be summary or export")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	// Members belong to both environments: a test-mode API key (handed to developers and CI)
	// sees their ids and roles, which a schedule needs, but not their e-mail addresses.
	mask := httpx.Principal(r).Kind == auth.KindAPIKey && sc.Environment != "live"
	out := []Recipient{}
	err := s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT u.id, coalesce(u.name,''), u.email::text, m.role FROM memberships m JOIN users u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND u.status = 'active' ORDER BY lower(u.email::text)`, sc.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x := Recipient{Object: "report_recipient"}
			if err := rows.Scan(&x.ID, &x.Name, &x.Email, &x.Role); err != nil {
				return err
			}
			p := auth.Principal{Kind: auth.KindUser, Role: x.Role, TenantID: sc.TenantID, Environment: sc.Environment}
			if mask {
				x.Email, x.Name = customers.MaskEmail(x.Email), ""
			}
			if p.Can(scopeOf(kind)) {
				out = append(out, x)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	httpx.List(w, out, false, "")
	return nil
}

// CreateParams is POST /v1/admin/report_schedules.
type CreateParams struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Frequency  string   `json:"frequency"`
	Weekday    *int     `json:"weekday,omitempty"`
	MonthDay   *int     `json:"month_day,omitempty"`
	Hour       *int     `json:"hour,omitempty"` // default 9
	Currency   string   `json:"currency,omitempty"`
	Objects    []string `json:"objects,omitempty"`
	Format     string   `json:"format,omitempty"`
	Recipients []string `json:"recipients"`
}

// UpdateParams is PATCH /v1/admin/report_schedules/{id}: absent fields are kept. The kind never
// changes.
type UpdateParams struct {
	Name       *string   `json:"name,omitempty"`
	Frequency  *string   `json:"frequency,omitempty"`
	Weekday    *int      `json:"weekday,omitempty"`
	MonthDay   *int      `json:"month_day,omitempty"`
	Hour       *int      `json:"hour,omitempty"`
	Currency   *string   `json:"currency,omitempty"`
	Objects    *[]string `json:"objects,omitempty"`
	Format     *string   `json:"format,omitempty"`
	Recipients *[]string `json:"recipients,omitempty"`
	Status     *string   `json:"status,omitempty"` // active or paused
}

func actorOf(r *http.Request) audit.Event {
	p, sc := httpx.Principal(r), httpx.Scope(r)
	e := audit.Event{TenantID: sc.TenantID, Environment: sc.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		RequestID: httpx.RequestID(r.Context())}
	if a := httpx.ClientIP(r); a.IsValid() {
		e.IP = a.String()
	}
	return e
}

// lockAccount serialises, until the end of tx, the transactions of an account and mode that count
// something before adding to it.
func lockAccount(ctx context.Context, tx db.Tx, sc db.Scope, what string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || ':' || $2 || ':' || $3, 0))`, what, sc.TenantID, sc.Environment)
	return err
}

func writeAudit(ctx context.Context, tx db.Tx, e audit.Event, action, id string, details map[string]any) error {
	e.Action, e.ObjectType, e.ObjectID, e.Details = action, "report_schedule", id, details
	_, err := audit.Write(ctx, tx, e)
	return err
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	var in CreateParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	if err := exports.RequireRead(r, in.Objects); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	x := &schedule{ID: ids.New(ids.ReportSchedule), sc: sc, Name: in.Name, Kind: in.Kind, Frequency: in.Frequency, Weekday: in.Weekday,
		MonthDay: in.MonthDay, Hour: 9, Currency: in.Currency, Objects: in.Objects, Format: in.Format, Recipients: in.Recipients, Status: "active"}
	if in.Hour != nil {
		x.Hour = *in.Hour
	}
	if err := s.check(ctx, x, true); err != nil {
		return err
	}
	t, err := s.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	at := x.next(s.now(), location(t))
	x.NextRunAt = &at
	actor := actorOf(r)
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lockAccount(ctx, tx, sc, "report_schedules"); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM report_schedules WHERE tenant_id = $1 AND environment = $2`, sc.TenantID, sc.Environment).Scan(&n); err != nil {
			return err
		}
		if n >= maxSchedules {
			return apierr.New("invalid_request", "an account can have at most %d report schedules in each mode", maxSchedules)
		}
		var err error
		x, err = scanSchedule(tx.QueryRow(ctx, `INSERT INTO report_schedules (id, tenant_id, environment, name, kind, frequency, weekday, month_day, hour,
			currency, objects, format, recipients, next_run_at, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),$11,NULLIF($12,''),$13,$14,$15)
			RETURNING `+scheduleCols, x.ID, sc.TenantID, sc.Environment, x.Name, x.Kind, x.Frequency, x.Weekday, x.MonthDay, x.Hour, x.Currency,
			nilIfEmpty(x.Objects), x.Format, x.Recipients, x.NextRunAt, actor.ActorID))
		if err != nil {
			return err
		}
		if err := idempotency.AttachResource(ctx, tx, sc, idempotency.Key(ctx), x.ID); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actor, "report_schedule.create", x.ID, map[string]any{"kind": x.Kind, "frequency": x.Frequency,
			"recipients": x.Recipients})
	})
	if err != nil {
		return err
	}
	httpx.Created(w, x.render())
	return nil
}

func nilIfEmpty(list []string) any {
	if len(list) == 0 {
		return nil
	}
	return list
}

// Get returns a schedule.
func (s *Service) Get(ctx context.Context, sc db.Scope, id string) (*ScheduleObject, error) {
	var x *schedule
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) (err error) {
		x, err = scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM report_schedules WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			id, sc.TenantID, sc.Environment))
		return err
	})
	if err != nil {
		return nil, missing(err, id)
	}
	return x.render(), nil
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReportSchedule)
	if err != nil {
		return err
	}
	o, err := s.Get(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var all []*ScheduleObject
	err := s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+scheduleCols+` FROM report_schedules WHERE tenant_id = $1 AND environment = $2
			ORDER BY created_at DESC, id DESC`, sc.TenantID, sc.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x, err := scanSchedule(rows)
			if err != nil {
				return err
			}
			all = append(all, x.render())
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if all == nil {
		all = []*ScheduleObject{}
	}
	return httpx.ListShort(w, r, all, func(o *ScheduleObject) string { return o.ID })
}

func (s *Service) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReportSchedule)
	if err != nil {
		return err
	}
	var in UpdateParams
	if err := httpx.Decode(w, r, &in); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	t, err := s.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	var x *schedule
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		if x, err = scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM report_schedules WHERE id = $1 AND tenant_id = $2 AND environment = $3
			FOR NO KEY UPDATE`, id, sc.TenantID, sc.Environment)); err != nil {
			return err
		}
		was := x.Status
		if in.Name != nil {
			x.Name = *in.Name
		}
		if in.Frequency != nil {
			// The day of the old frequency does not carry over to the new one.
			x.Frequency, x.Weekday, x.MonthDay = *in.Frequency, nil, nil
		}
		if in.Weekday != nil {
			x.Weekday = in.Weekday
		}
		if in.MonthDay != nil {
			x.MonthDay = in.MonthDay
		}
		if in.Hour != nil {
			x.Hour = *in.Hour
		}
		if in.Currency != nil {
			x.Currency = *in.Currency
		}
		if in.Objects != nil {
			x.Objects = *in.Objects
		}
		if in.Format != nil {
			x.Format = *in.Format
		}
		if in.Recipients != nil {
			x.Recipients = *in.Recipients
		}
		if in.Status != nil {
			if *in.Status != "active" && *in.Status != "paused" {
				return apierr.Invalid("status", "status must be active or paused")
			}
			x.Status = *in.Status
		}
		if err := exports.RequireRead(r, x.Objects); err != nil {
			return err
		}
		if err := s.check(ctx, x, in.Recipients != nil); err != nil {
			return err
		}
		// Only a change of when it runs moves the schedule on: a report that is due but not started
		// yet is not skipped because the name or the recipients changed.
		if in.Frequency != nil || in.Weekday != nil || in.MonthDay != nil || in.Hour != nil || x.Status != was || x.NextRunAt == nil {
			at := x.next(s.now(), location(t))
			x.NextRunAt = &at
		}
		if x, err = scanSchedule(tx.QueryRow(ctx, `UPDATE report_schedules SET name=$4, frequency=$5, weekday=$6, month_day=$7, hour=$8,
			currency=NULLIF($9,''), objects=$10, format=NULLIF($11,''), recipients=$12, status=$13, next_run_at=$14
			WHERE id=$1 AND tenant_id=$2 AND environment=$3 RETURNING `+scheduleCols, id, sc.TenantID, sc.Environment, x.Name, x.Frequency,
			x.Weekday, x.MonthDay, x.Hour, x.Currency, nilIfEmpty(x.Objects), x.Format, x.Recipients, x.Status, x.NextRunAt)); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actorOf(r), "report_schedule.update", id, map[string]any{"status": x.Status, "recipients": x.Recipients})
	})
	if err != nil {
		return missing(err, id)
	}
	httpx.OK(w, x.render())
	return nil
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReportSchedule)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM report_schedules WHERE id = $1 AND tenant_id = $2 AND environment = $3`, id, sc.TenantID, sc.Environment)
		if err == nil && tag.RowsAffected() == 0 {
			return errNotFound
		}
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, actorOf(r), "report_schedule.delete", id, nil)
	})
	if err != nil {
		return missing(err, id)
	}
	httpx.OK(w, map[string]any{"id": id, "object": "report_schedule", "deleted": true})
	return nil
}

// handleSend sends the report of the last complete period now, besides the schedule.
func (s *Service) handleSend(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeExports); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReportSchedule)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	t, err := s.Tenants.Get(ctx, sc.TenantID)
	if err != nil {
		return err
	}
	var run *Run
	err = s.DB.Tenant(ctx, sc, func(tx db.Tx) error {
		x, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM report_schedules WHERE id = $1 AND tenant_id = $2 AND environment = $3
			FOR NO KEY UPDATE`, id, sc.TenantID, sc.Environment))
		if err != nil {
			return err
		}
		// The limit is the account's, over all its schedules: the lock of one schedule does not keep
		// two sends of different schedules from both counting nine.
		if err := lockAccount(ctx, tx, sc, "report_send"); err != nil {
			return err
		}
		var recent int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM report_runs WHERE tenant_id = $1 AND environment = $2 AND manual AND created_at > now() - interval '1 hour'`,
			sc.TenantID, sc.Environment).Scan(&recent); err != nil {
			return err
		}
		if recent >= maxManualHour {
			return apierr.New("rate_limited", "at most %d reports an hour can be sent besides their schedules; try later", maxManualHour)
		}
		from, to := x.period(s.now(), location(t))
		if run, err = s.newRun(ctx, tx, x, from, to, true); err != nil {
			return err
		}
		return writeAudit(ctx, tx, actorOf(r), "report_schedule.send", id, map[string]any{"run_id": run.ID})
	})
	if err != nil {
		return missing(err, id)
	}
	httpx.Created(w, run)
	return nil
}

// Run is the report_run representation.
type Run struct {
	ID         string      `json:"id"`
	Object     string      `json:"object"`
	ScheduleID string      `json:"schedule_id"`
	PeriodFrom stamp.Time  `json:"period_from"`
	PeriodTo   stamp.Time  `json:"period_to"`
	Manual     bool        `json:"manual"`
	Status     string      `json:"status"`
	ExportID   string      `json:"export_id,omitempty"`
	Recipients int         `json:"recipients"`
	Error      string      `json:"error,omitempty"`
	CreatedAt  stamp.Time  `json:"created_at"`
	SentAt     *stamp.Time `json:"sent_at"`
}

const runCols = `id, schedule_id, period_from, period_to, manual, status, coalesce(export_id,''), recipients, coalesce(error,''), created_at, sent_at`

func scanRun(row interface{ Scan(...any) error }) (*Run, error) {
	r := Run{Object: "report_run"}
	var from, to, created time.Time
	var sent *time.Time
	err := row.Scan(&r.ID, &r.ScheduleID, &from, &to, &r.Manual, &r.Status, &r.ExportID, &r.Recipients, &r.Error, &created, &sent)
	r.PeriodFrom, r.PeriodTo, r.CreatedAt, r.SentAt = stamp.At(from), stamp.At(to), stamp.At(created), stamp.Ptr(sent)
	return &r, db.NotFound(err)
}

func (s *Service) handleRuns(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeAnalyticsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.ReportSchedule)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	if _, err := s.Get(ctx, sc, id); err != nil {
		return err
	}
	out := []*Run{}
	err = s.DB.TenantRead(ctx, sc, func(tx db.Tx) error {
		q, args := `SELECT `+runCols+` FROM report_runs WHERE tenant_id = $1 AND environment = $2 AND schedule_id = $3`, []any{sc.TenantID, sc.Environment, id}
		if pg.StartingAfter != "" {
			var at time.Time
			if err := tx.QueryRow(ctx, `SELECT created_at FROM report_runs WHERE id = $1 AND tenant_id = $2 AND schedule_id = $3`,
				pg.StartingAfter, sc.TenantID, id).Scan(&at); err != nil {
				return apierr.Invalid("starting_after", "unknown cursor")
			}
			args = append(args, at, pg.StartingAfter)
			q += ` AND (created_at, id) < ($4, $5)`
		}
		rows, err := tx.Query(ctx, q+fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d`, pg.Limit+1), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x, err := scanRun(rows)
			if err != nil {
				return err
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	more := len(out) > pg.Limit
	if more {
		out = out[:pg.Limit]
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}
