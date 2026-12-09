package recon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
)

// DefaultLocalTime is when scheduled runs start in the tenant's time zone (08 §8.8).
const DefaultLocalTime = "06:00"

// scheduledBy is created_by of scheduled runs.
const scheduledBy = "system:scheduler"

// Register installs the reconciliation job handlers and the scheduling cron.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobRun, 15*time.Minute, s.handleRun)
	r.Handle(JobReport, 5*time.Minute, s.handleReport)
	r.Handle(JobSchedule, 5*time.Minute, func(ctx context.Context, _ *jobs.Job) error { return s.Schedule(ctx) })
	r.Every(jobs.Cron{Kind: JobSchedule, Interval: 10 * time.Minute})
}

func (s *Service) handleRun(ctx context.Context, j *jobs.Job) error {
	sc, ok := j.Scope()
	if !ok {
		return &jobs.Permanent{Err: errors.New("reconciliation.run job without tenant scope")}
	}
	var p struct {
		RunID string `json:"run_id"`
	}
	if err := j.Decode(&p); err != nil || p.RunID == "" {
		return &jobs.Permanent{Err: errors.New("reconciliation.run job without run_id")}
	}
	err := s.Execute(ctx, sc, p.RunID)
	if err == nil {
		return nil
	}
	var ra *jobs.RetryAfter
	if errors.As(err, &ra) {
		return err
	}
	var perm *jobs.Permanent
	if errors.As(err, &perm) || j.Attempts >= j.MaxAttempts {
		s.fail(ctx, sc, p.RunID, err)
		if perm == nil {
			return &jobs.Permanent{Err: err}
		}
	}
	return err
}

// parseLocalTime parses "HH:MM" into minutes after midnight.
func parseLocalTime(v string) (int, bool) {
	h, m, ok := strings.Cut(strings.TrimSpace(v), ":")
	if !ok {
		return 0, false
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

// localTimeSetting reads the tenant's reconciliation time from tenants.settings
// ("reconciliation_local_time": "HH:MM"), defaulting to 06:00.
func localTimeSetting(settings []byte) int {
	var raw map[string]any
	if json.Unmarshal(settings, &raw) == nil {
		if v, ok := raw["reconciliation_local_time"].(string); ok {
			if m, ok := parseLocalTime(v); ok {
				return m
			}
		}
	}
	m, _ := parseLocalTime(DefaultLocalTime)
	return m
}

// Due reports which scheduled periods are due for a tenant at now: the daily run for the
// previous UTC day once the tenant's local reconciliation time has passed, and on Sundays
// (local) the weekly re-run of the past 14 days.
func Due(now time.Time, loc *time.Location, localMinutes int) (daily, weekly bool, day time.Time) {
	local := now.In(loc)
	if local.Hour()*60+local.Minute() < localMinutes {
		return false, false, time.Time{}
	}
	return true, local.Weekday() == time.Sunday, utcDate(now).AddDate(0, 0, -1)
}

// Schedule creates the due scheduled runs of every connection (cron JobSchedule). Creation is
// idempotent per connection and period (unique index), so the cron can fire repeatedly.
func (s *Service) Schedule(ctx context.Context) error {
	now := s.now()
	yday := utcDate(now).AddDate(0, 0, -1)
	type target struct {
		connID, tenant, env, tz string
		settings                []byte
	}
	var targets []target
	err := s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.id, c.tenant_id, c.environment, t.timezone, t.settings
			FROM provider_connections c JOIN tenants t ON t.id = c.tenant_id
			WHERE t.status = 'active' AND (c.status <> 'disabled' OR c.disabled_at > now() - interval '15 days')
			  AND NOT EXISTS (SELECT 1 FROM reconciliation_runs r WHERE r.connection_id = c.id AND r.origin = 'scheduled'
			    AND r.period_start = $1 AND r.period_end = $1)
			ORDER BY c.id`, yday)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t target
			if err := rows.Scan(&t.connID, &t.tenant, &t.env, &t.tz, &t.settings); err != nil {
				return err
			}
			targets = append(targets, t)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	locs := map[string]*time.Location{}
	var firstErr error
	for _, t := range targets {
		loc, ok := locs[t.tz]
		if !ok {
			if loc, err = time.LoadLocation(t.tz); err != nil {
				loc = time.UTC
			}
			locs[t.tz] = loc
		}
		daily, weekly, day := Due(now, loc, localTimeSetting(t.settings))
		if !daily {
			continue
		}
		sc := db.Scope{TenantID: t.tenant, Environment: t.env}
		conn, err := s.Registry.Get(ctx, sc, t.connID)
		if err != nil {
			continue
		}
		if ok, err := s.reports(ctx, conn); err != nil || !ok {
			continue // file-only providers are reconciled from uploads
		}
		periods := [][2]time.Time{{day, day}}
		if weekly {
			periods = append(periods, [2]time.Time{day.AddDate(0, 0, -13), day})
		}
		for _, p := range periods {
			if _, err := s.CreateRun(ctx, sc, CreateParams{ConnectionID: t.connID, Source: "provider_api", PeriodStart: p[0],
				PeriodEnd: p[1], CreatedBy: scheduledBy, Origin: "scheduled"}); err != nil {
				s.Log.Error("reconciliation: scheduling failed", "connection_id", t.connID, "error", err)
				if firstErr == nil {
					firstErr = fmt.Errorf("schedule %s: %w", t.connID, err)
				}
			}
		}
	}
	return firstErr
}
