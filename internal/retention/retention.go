package retention

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/internal/files"
	"github.com/paymesh/paymesh/internal/idempotency"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/risk"
)

// JobPurge is the hourly retention sweep; JobPartitions keeps monthly partitions of payments
// ready ahead of time (16 §16.1).
const (
	JobPurge      = "retention.purge"
	JobPartitions = "maintenance.partitions"
)

// partitionMonths is how many months ahead partitions exist: a worker may be down or failing for
// that long before payments land in the default partition.
const partitionMonths = 3

// Config holds the retention periods (15 §15.8 defaults). They are operator settings that
// apply to every tenant. A zero duration disables the corresponding purge.
type Config struct {
	// RequestLogs: API request logs (15 §15.8: 7 days).
	RequestLogs time.Duration
	// Reconciliation: normalised provider records and closed reconciliation items and runs
	// (15 §15.8 "reconciliation files": 2 years). Uploaded reconciliation files carry their
	// own expires_at set at upload (files.Service.ReconciliationRetention).
	Reconciliation time.Duration
	// Rollups: hour and day analytics rollups (15 §15.8: 25 months).
	Rollups time.Duration
	// MinuteRollups: minute rollups, which only serve short-range charts (minute series are
	// limited to 48 h windows).
	MinuteRollups time.Duration
	// RoutingCounters: daily per-connection counters, which only serve the current day's caps.
	RoutingCounters time.Duration
	// VelocityEvents: the counters behind velocity risk rules, keyed by hashes of a customer's
	// phone, e-mail, IP address and the like. It must not be shorter than
	// risk.MaxVelocityWindow.
	VelocityEvents time.Duration
	// SandboxWebhooks: simulated provider webhooks of the test environment.
	SandboxWebhooks time.Duration
	// SandboxObjects: simulated provider-side objects of the test environment that have no
	// pending transition or webhook.
	SandboxObjects time.Duration
	// CheckoutSessions: checkout sessions that expired (or were cancelled) without any payment, and
	// customer portal sessions whose link stopped working.
	// Payment links open one per visit and nothing else references them; sessions with a
	// payment are kept with the payment.
	CheckoutSessions time.Duration
	// FailedMailJobs: e-mail and password reset jobs that failed for good. Their sealed payload
	// holds a person's address and message (ASVS V8.3.8); until then an operator can retry them.
	FailedMailJobs time.Duration
	// CustomerMessages: the records of SMS and WhatsApp messages (internal/messages), and the content
	// of any that never left (a worker stopped for good).
	CustomerMessages time.Duration
	// OrphanChunks: grace period before chunks of an abandoned streamed file write are removed.
	// It must exceed the longest file write (the export build timeout is 30 min).
	OrphanChunks time.Duration
	// BatchSize is the number of rows deleted per statement (default 5000).
	BatchSize int
	// Budget bounds one sweep (default 90 s, below the job lease); remaining rows are picked up
	// by the next sweep.
	Budget time.Duration
}

// Defaults returns the 15 §15.8 defaults.
func Defaults() Config {
	return Config{
		RequestLogs:      7 * 24 * time.Hour,
		Reconciliation:   730 * 24 * time.Hour,
		Rollups:          762 * 24 * time.Hour, // 25 months of 30.5 days
		MinuteRollups:    7 * 24 * time.Hour,
		RoutingCounters:  7 * 24 * time.Hour,
		VelocityEvents:   48 * time.Hour,
		SandboxWebhooks:  30 * 24 * time.Hour,
		SandboxObjects:   90 * 24 * time.Hour,
		CheckoutSessions: 30 * 24 * time.Hour,
		FailedMailJobs:   30 * 24 * time.Hour,
		CustomerMessages: 90 * 24 * time.Hour,
		OrphanChunks:     24 * time.Hour,
		BatchSize:        5000,
		Budget:           90 * time.Second,
	}
}

// Service runs the retention sweep.
type Service struct {
	DB     *db.DB
	Log    *slog.Logger
	Now    func() time.Time
	Config Config
}

// New returns a retention service with the default configuration.
func New(d *db.DB, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: d, Log: log, Config: Defaults()}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Register installs the hourly sweep and the partition job.
func (s *Service) Register(r *jobs.Runner) {
	r.Handle(JobPurge, 2*time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		_, err := s.Purge(ctx)
		return err
	})
	r.Every(jobs.Cron{Kind: JobPurge, Interval: time.Hour})
	r.Handle(JobPartitions, time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		n, err := s.DB.EnsurePartitions(ctx, partitionMonths)
		if err == nil && n > 0 {
			s.Log.Info("payment partitions created", "count", n)
		}
		return err
	})
	r.Every(jobs.Cron{Kind: JobPartitions, Interval: 12 * time.Hour})
}

// Report counts the rows removed per task.
type Report map[string]int64

type task struct {
	name string
	// step deletes at most limit rows and returns how many it deleted; a task repeats while a
	// step removes a full batch.
	step func(ctx context.Context, now time.Time, limit int) (int64, error)
	// batch overrides Config.BatchSize (rows with large payloads).
	batch int
	// once marks tasks that delete everything in one statement (no batching available).
	once bool
}

func (s *Service) tasks() []task {
	c := s.Config
	var ts []task
	add := func(d time.Duration, t task) {
		if d > 0 {
			ts = append(ts, t)
		}
	}
	add(c.RequestLogs, task{name: "request_logs", step: s.deleteOlder(
		`DELETE FROM request_logs WHERE id IN (SELECT id FROM request_logs WHERE created_at < $1 ORDER BY created_at LIMIT $2)`, c.RequestLogs)})
	// idempotency_records and user_sessions carry their own expiry and are purged by their
	// owning packages, the sessions in one statement.
	ts = append(ts, task{name: "idempotency_records", step: func(ctx context.Context, _ time.Time, limit int) (int64, error) {
		return idempotency.PurgeBatch(ctx, s.DB, limit)
	}})
	ts = append(ts, task{name: "user_sessions", once: true, step: func(ctx context.Context, _ time.Time, _ int) (int64, error) {
		return 0, auth.PurgeSessions(ctx, s.DB)
	}})
	// Exports are marked expired before their files are purged (both expire at the same time).
	ts = append(ts, task{name: "exports_expired", step: func(ctx context.Context, now time.Time, limit int) (int64, error) {
		return exports.Expire(ctx, s.DB, now, limit)
	}})
	ts = append(ts, task{name: "files", batch: 100, step: func(ctx context.Context, now time.Time, limit int) (int64, error) {
		return files.PurgeExpired(ctx, s.DB, now, limit)
	}})
	add(c.OrphanChunks, task{name: "file_chunks_orphaned", batch: 200, step: func(ctx context.Context, now time.Time, limit int) (int64, error) {
		return files.PurgeOrphanChunks(ctx, s.DB, now.Add(-c.OrphanChunks), limit)
	}})
	add(c.Reconciliation, task{name: "recon_records", step: s.deleteOlder(
		`DELETE FROM recon_records WHERE id IN (SELECT id FROM recon_records WHERE created_at < $1 ORDER BY created_at LIMIT $2)`, c.Reconciliation)})
	add(c.Reconciliation, task{name: "settlements", step: s.deleteOlder(
		`DELETE FROM settlements WHERE id IN (SELECT id FROM settlements WHERE created_at < $1 ORDER BY created_at LIMIT $2)`, c.Reconciliation)})
	// Open items are kept whatever their age: they are unresolved discrepancies.
	add(c.Reconciliation, task{name: "reconciliation_items", step: s.deleteOlder(
		`DELETE FROM reconciliation_items WHERE id IN (SELECT id FROM reconciliation_items WHERE created_at < $1 AND status <> 'open'
			ORDER BY created_at LIMIT $2)`, c.Reconciliation)})
	add(c.Reconciliation, task{name: "reconciliation_runs", step: s.deleteOlder(
		`DELETE FROM reconciliation_runs WHERE id IN (SELECT r.id FROM reconciliation_runs r WHERE r.created_at < $1
			AND r.status IN ('completed','failed') AND NOT EXISTS (SELECT 1 FROM reconciliation_items i WHERE i.run_id = r.id)
			ORDER BY r.created_at LIMIT $2)`, c.Reconciliation)})
	// analytics_rollups has a composite key; batches are addressed by ctid.
	add(c.MinuteRollups, task{name: "analytics_rollups_minute", step: s.deleteOlder(
		`DELETE FROM analytics_rollups WHERE ctid = ANY(ARRAY(SELECT ctid FROM analytics_rollups
			WHERE granularity = 'minute' AND bucket < $1 LIMIT $2))`, c.MinuteRollups)})
	add(c.Rollups, task{name: "analytics_rollups", step: s.deleteOlder(
		`DELETE FROM analytics_rollups WHERE ctid = ANY(ARRAY(SELECT ctid FROM analytics_rollups
			WHERE granularity IN ('hour','day','local_day') AND bucket < $1 LIMIT $2))`, c.Rollups)})
	for _, t := range []string{"routing_currency_counters", "routing_counter_shards", "routing_counters"} {
		add(c.RoutingCounters, task{name: t, step: s.deleteOlder(
			`DELETE FROM `+t+` WHERE ctid = ANY(ARRAY(SELECT ctid FROM `+t+` WHERE day < $1::timestamptz::date LIMIT $2))`, c.RoutingCounters)})
	}
	add(c.VelocityEvents, task{name: "velocity_events", step: s.deleteOlder(
		`DELETE FROM velocity_events WHERE ctid = ANY(ARRAY(SELECT ctid FROM velocity_events WHERE at < $1 ORDER BY at LIMIT $2))`,
		max(c.VelocityEvents, risk.MaxVelocityWindow()))})
	// Sessions an unpaid payment-link visit or abandoned checkout left behind (C-5): only ones
	// that never had a payment (none linked, none referencing them).
	add(c.CheckoutSessions, task{name: "checkout_sessions", step: s.deleteOlder(
		`DELETE FROM checkout_sessions WHERE id IN (SELECT cs.id FROM checkout_sessions cs
			WHERE cs.status IN ('expired','cancelled') AND cs.payment_id IS NULL AND cs.expires_at < $1
			AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.tenant_id = cs.tenant_id AND p.environment = cs.environment
				AND p.checkout_session_id = cs.id)
			ORDER BY cs.expires_at LIMIT $2)`, c.CheckoutSessions)})
	// Customer portal sessions, a while after their link stopped working (the audit log keeps their ids).
	add(c.CheckoutSessions, task{name: "customer_portal_sessions", step: s.deleteOlder(
		`DELETE FROM customer_portal_sessions WHERE id IN (SELECT id FROM customer_portal_sessions
			WHERE least(expires_at, coalesce(revoked_at, expires_at)) < $1 ORDER BY expires_at LIMIT $2)`, c.CheckoutSessions)})
	add(c.CustomerMessages, task{name: "customer_messages", step: s.deleteOlder(
		`DELETE FROM customer_messages WHERE id IN (SELECT id FROM customer_messages WHERE created_at < $1 ORDER BY created_at LIMIT $2)`,
		c.CustomerMessages)})
	// "auth.password_reset" is the job kind of auth.Users.RequestPasswordReset.
	add(c.FailedMailJobs, task{name: "failed_mail_jobs", step: s.deleteOlder(
		`DELETE FROM jobs WHERE id IN (SELECT id FROM jobs WHERE kind IN ('`+notify.JobKind+`','auth.password_reset') AND failed_at < $1
			ORDER BY failed_at LIMIT $2)`, c.FailedMailJobs)})
	add(c.SandboxWebhooks, task{name: "sandbox_webhooks", step: s.deleteOlder(
		`DELETE FROM sandbox_webhooks WHERE id IN (SELECT id FROM sandbox_webhooks WHERE environment = 'test' AND created_at < $1
			AND (delivered_at IS NOT NULL OR deliver_at < $1) ORDER BY created_at LIMIT $2)`, c.SandboxWebhooks)})
	add(c.SandboxObjects, task{name: "sandbox_objects", step: s.deleteOlder(
		`DELETE FROM sandbox_objects WHERE id IN (SELECT id FROM sandbox_objects WHERE environment = 'test' AND updated_at < $1
			AND resolve_at IS NULL AND NOT webhook_pending ORDER BY updated_at LIMIT $2)`, c.SandboxObjects)})
	return ts
}

// deleteOlder returns a step running query with $1 = now - age and $2 = limit, across all
// tenants (RLS bypassed).
func (s *Service) deleteOlder(query string, age time.Duration) func(ctx context.Context, now time.Time, limit int) (int64, error) {
	return func(ctx context.Context, now time.Time, limit int) (int64, error) {
		var n int64
		err := s.DB.System(ctx, func(tx db.Tx) error {
			tag, err := tx.Exec(ctx, query, now.Add(-age), limit)
			n = tag.RowsAffected()
			return err
		})
		return n, err
	}
}

// Purge runs one retention sweep. Each task deletes in batches until a batch comes back
// short or the budget is spent; a failing task is logged and the others still run. The
// first error is returned so that the job is retried.
func (s *Service) Purge(ctx context.Context) (Report, error) {
	batch := s.Config.BatchSize
	if batch <= 0 {
		batch = 5000
	}
	budget := s.Config.Budget
	if budget <= 0 {
		budget = 90 * time.Second
	}
	start := time.Now()
	now := s.now()
	rep := Report{}
	var errs []error
	for _, t := range s.tasks() {
		limit := batch
		if t.batch > 0 {
			limit = min(t.batch, batch)
		}
		for {
			if ctx.Err() != nil {
				return rep, errors.Join(append(errs, ctx.Err())...)
			}
			n, err := t.step(ctx, now, limit)
			rep[t.name] += n
			if err != nil {
				s.Log.Error("retention: purge failed", "task", t.name, "error", err)
				errs = append(errs, err)
				break
			}
			if t.once || n < int64(limit) {
				break
			}
			if time.Since(start) > budget {
				s.Log.Info("retention: budget spent; continuing next sweep", "task", t.name)
				return rep, errors.Join(errs...)
			}
		}
	}
	for name, n := range rep {
		if n > 0 {
			s.Log.Info("retention: purged", "task", name, "rows", n)
		}
	}
	return rep, errors.Join(errs...)
}
