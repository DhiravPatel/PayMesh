// Package jobs is the PostgreSQL-backed job queue (spec 02 §2.3, 16 jobs table): rows are
// claimed with FOR UPDATE SKIP LOCKED under a lease; a crashed worker's rows become claimable
// again when the lease expires. Recurring work is scheduled with unique keys per time bucket so
// that any number of replicas run each tick once.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/tracing"
)

// Job is a unit of work.
type Job struct {
	ID          int64
	Kind        string
	TenantID    string
	Environment string
	Payload     json.RawMessage
	RunAt       time.Time
	Attempts    int
	MaxAttempts int
	UniqueKey   string
}

// Decode unmarshals the payload.
func (j *Job) Decode(v any) error { return json.Unmarshal(j.Payload, v) }

// Scope returns the tenant scope of the job (ok=false for system jobs).
func (j *Job) Scope() (db.Scope, bool) {
	if j.TenantID == "" {
		return db.Scope{}, false
	}
	return db.Scope{TenantID: j.TenantID, Environment: j.Environment}, true
}

// Spec describes a job to enqueue.
type Spec struct {
	Kind        string
	TenantID    string
	Environment string
	Payload     any
	RunAt       time.Time // zero = now
	MaxAttempts int       // zero = 20
	// UniqueKey prevents duplicate scheduling. When a pending job with the key exists, its run_at
	// moves earlier if this one is earlier (never later). One that failed for good starts over. One
	// that is running runs again at RunAt if that is later than now.
	UniqueKey string
}

// Enqueue inserts a job inside the caller's transaction (commits atomically with the change
// that requires it) and wakes workers on commit.
func Enqueue(ctx context.Context, tx db.Tx, s Spec) error {
	if s.Kind == "" {
		return errors.New("jobs: kind required")
	}
	payload, err := json.Marshal(s.Payload)
	if err != nil {
		return err
	}
	if s.Payload == nil {
		payload = []byte("{}")
	}
	runAt := s.RunAt
	if runAt.IsZero() {
		runAt = time.Now()
	}
	maxA := s.MaxAttempts
	if maxA <= 0 {
		maxA = 20
	}
	var uk *string
	if s.UniqueKey != "" {
		uk = &s.UniqueKey
	}
	_, err = tx.Exec(ctx, `INSERT INTO jobs (kind, tenant_id, environment, payload, run_at, max_attempts, unique_key)
		VALUES ($1, NULLIF($2,''), NULLIF($3,''), $4, $5, $6, $7)
		ON CONFLICT (unique_key) DO UPDATE SET
			run_at = CASE WHEN jobs.failed_at IS NULL THEN LEAST(jobs.run_at, EXCLUDED.run_at) ELSE EXCLUDED.run_at END,
			payload = CASE WHEN jobs.claimed_until IS NULL OR jobs.claimed_until < now() THEN EXCLUDED.payload ELSE jobs.payload END,
			attempts = CASE WHEN jobs.failed_at IS NULL THEN jobs.attempts ELSE 0 END, failed_at = NULL,
			rerun_at = CASE WHEN jobs.claimed_until > now() AND EXCLUDED.run_at > now() + interval '1 second' THEN LEAST(jobs.rerun_at, EXCLUDED.run_at) ELSE jobs.rerun_at END`,
		s.Kind, s.TenantID, s.Environment, payload, runAt, maxA, uk)
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", s.Kind, err)
	}
	if runAt.Before(time.Now().Add(time.Second)) {
		err = db.Wake(ctx, tx, "paymesh_jobs", s.Kind)
	}
	return err
}

// RetryAfter asks the runner to run the job again after d without counting a failure (polling).
type RetryAfter struct {
	After  time.Duration
	Reason string
}

func (r *RetryAfter) Error() string { return fmt.Sprintf("retry after %s: %s", r.After, r.Reason) }

// Permanent marks an error that must not be retried (job moves to dead letter immediately).
type Permanent struct{ Err error }

func (p *Permanent) Error() string { return "permanent: " + p.Err.Error() }
func (p *Permanent) Unwrap() error { return p.Err }

// EnqueueIfAbsent inserts a job unless one with the same unique key exists (then it is left
// untouched: its run_at and backoff are kept; one that failed for good starts over after 10
// minutes). Used by sweepers that may rediscover work that
// is already scheduled. UniqueKey is required.
func EnqueueIfAbsent(ctx context.Context, tx db.Tx, s Spec) error {
	if s.Kind == "" || s.UniqueKey == "" {
		return errors.New("jobs: kind and unique key required")
	}
	payload := []byte("{}")
	if s.Payload != nil {
		b, err := json.Marshal(s.Payload)
		if err != nil {
			return err
		}
		payload = b
	}
	runAt := s.RunAt
	if runAt.IsZero() {
		runAt = time.Now()
	}
	maxA := s.MaxAttempts
	if maxA <= 0 {
		maxA = 20
	}
	tag, err := tx.Exec(ctx, `INSERT INTO jobs (kind, tenant_id, environment, payload, run_at, max_attempts, unique_key)
		VALUES ($1, NULLIF($2,''), NULLIF($3,''), $4, $5, $6, $7)
		ON CONFLICT (unique_key) DO UPDATE SET run_at = EXCLUDED.run_at, payload = EXCLUDED.payload, attempts = 0, failed_at = NULL
		WHERE jobs.failed_at < now() - interval '10 minutes'`,
		s.Kind, s.TenantID, s.Environment, payload, runAt, maxA, s.UniqueKey)
	if err != nil {
		return fmt.Errorf("enqueue %s: %w", s.Kind, err)
	}
	if tag.RowsAffected() == 1 && runAt.Before(time.Now().Add(time.Second)) {
		err = db.Wake(ctx, tx, "paymesh_jobs", s.Kind)
	}
	return err
}

// Handler processes one job. Returning nil deletes the job.
type Handler func(ctx context.Context, j *Job) error

// Cron is a recurring job.
type Cron struct {
	Kind     string
	Interval time.Duration
	Payload  any
}

// DefaultLease is how long a claim hides a job from other workers. The runner renews the
// lease of every job it is still executing (every Lease/3), so a job may run longer than the
// lease, while the jobs of a worker that died (kill -9, node loss) become claimable again
// within one lease. Before renewal existed the lease was 2 minutes, which stalled the
// single-row recurring pumps (outbox dispatch, webhook delivery) for that long after a crash,
// beyond REQ-WHO-002's 60 s, and let jobs with longer timeouts run twice concurrently.
const DefaultLease = 30 * time.Second

// Runner claims and executes jobs.
type Runner struct {
	DB          *db.DB
	Concurrency int
	Lease       time.Duration
	PollEvery   time.Duration
	Log         *slog.Logger
	WorkerID    string

	mu       sync.RWMutex
	handlers map[string]Handler
	timeouts map[string]time.Duration
	crons    []Cron
	wake     chan struct{}

	inflightMu sync.Mutex
	inflight   map[int64]struct{} // jobs this runner is executing (lease renewal)
}

// NewRunner creates a runner.
func NewRunner(d *db.DB, concurrency int, log *slog.Logger) *Runner {
	host, _ := os.Hostname()
	if concurrency <= 0 {
		concurrency = 32
	}
	if log == nil {
		log = slog.Default()
	}
	return &Runner{DB: d, Concurrency: concurrency, Lease: DefaultLease, PollEvery: time.Second, Log: log,
		WorkerID: host + "/" + ids.Random(6), handlers: map[string]Handler{}, timeouts: map[string]time.Duration{},
		wake: make(chan struct{}, 1), inflight: map[int64]struct{}{}}
}

// Handle registers a handler with a per-job timeout. The lease of a running job is renewed, so
// the timeout may exceed the lease.
func (r *Runner) Handle(kind string, timeout time.Duration, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[kind] = h
	tenantMismatchTotal.With(kind) // at 0: Prometheus sees no increase in a series that starts at 1
	if timeout <= 0 {
		timeout = time.Minute
	}
	r.timeouts[kind] = timeout
}

// Every registers a recurring job.
func (r *Runner) Every(c Cron) { r.crons = append(r.crons, c) }

// Kinds lists registered kinds.
func (r *Runner) Kinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.handlers))
	for k := range r.handlers {
		out = append(out, k)
	}
	return out
}

// Wake prompts an immediate poll (LISTEN notification).
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run blocks until ctx is cancelled, then waits for in-flight jobs (bounded by their timeouts).
func (r *Runner) Run(ctx context.Context) error {
	ctx = db.Background(ctx)
	sem := make(chan struct{}, r.Concurrency)
	// full: the last claim took every free slot, so more work is probably due and each job that
	// ends makes room for it.
	var full atomic.Bool
	var wg sync.WaitGroup
	// Leases are renewed until the last in-flight job has finished, also during shutdown.
	renewCtx, stopRenew := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRenew()
	go r.renewLeases(renewCtx)
	go r.listen(ctx)
	go r.cronLoop(ctx)
	ticker := time.NewTicker(r.PollEvery)
	defer ticker.Stop()
	for {
		free := cap(sem) - len(sem)
		if free > 0 {
			jobs, err := r.claim(ctx, free)
			if err != nil && ctx.Err() == nil {
				r.Log.Error("jobs: claim failed", "error", err)
			}
			for _, j := range jobs {
				sem <- struct{}{}
				wg.Add(1)
				r.track(j.ID, true)
				go func(j *Job) {
					defer wg.Done()
					defer func() {
						if <-sem; full.Load() {
							r.Wake()
						}
					}()
					defer r.track(j.ID, false)
					r.execute(ctx, j)
				}(j)
			}
			full.Store(len(jobs) == free)
			if len(jobs) == free {
				continue // likely more work
			}
		}
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-ticker.C:
		case <-r.wake:
		}
	}
}

func (r *Runner) track(id int64, running bool) {
	r.inflightMu.Lock()
	defer r.inflightMu.Unlock()
	if r.inflight == nil {
		r.inflight = map[int64]struct{}{}
	}
	if running {
		r.inflight[id] = struct{}{}
	} else {
		delete(r.inflight, id)
	}
}

// renewLeases extends the claims of the jobs this runner is executing every Lease/3. A job
// that finished or was taken over meanwhile is not touched (claimed_by no longer matches).
func (r *Runner) renewLeases(ctx context.Context) {
	every := max(r.Lease/3, 100*time.Millisecond)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		r.inflightMu.Lock()
		running := make([]int64, 0, len(r.inflight))
		for id := range r.inflight {
			running = append(running, id)
		}
		r.inflightMu.Unlock()
		if len(running) == 0 {
			continue
		}
		err := r.DB.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE jobs SET claimed_until = now() + $3::interval WHERE claimed_by = $1 AND id = ANY($2)`,
				r.WorkerID, running, fmt.Sprintf("%d milliseconds", r.Lease.Milliseconds()))
			return err
		})
		if err != nil && ctx.Err() == nil {
			r.Log.Warn("jobs: lease renewal failed", "jobs", len(running), "error", err)
		}
	}
}

func (r *Runner) claim(ctx context.Context, n int) ([]*Job, error) {
	r.mu.RLock()
	kinds := make([]string, 0, len(r.handlers))
	for k := range r.handlers {
		kinds = append(kinds, k)
	}
	r.mu.RUnlock()
	if len(kinds) == 0 {
		return nil, nil
	}
	var out []*Job
	err := r.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE jobs SET claimed_by = $1, claimed_until = now() + $2::interval, attempts = attempts + 1
			WHERE id IN (
				SELECT id FROM jobs
				WHERE run_at <= now() AND failed_at IS NULL AND kind = ANY($4)
				  AND (claimed_until IS NULL OR claimed_until < now())
				ORDER BY run_at LIMIT $3 FOR UPDATE SKIP LOCKED)
			RETURNING id, kind, coalesce(tenant_id,''), coalesce(environment,''), payload, run_at, attempts, max_attempts, coalesce(unique_key,'')`,
			r.WorkerID, fmt.Sprintf("%d milliseconds", r.Lease.Milliseconds()), n, kinds)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j := &Job{}
			if err := rows.Scan(&j.ID, &j.Kind, &j.TenantID, &j.Environment, &j.Payload, &j.RunAt, &j.Attempts, &j.MaxAttempts, &j.UniqueKey); err != nil {
				return err
			}
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
}

// Backoff returns the retry delay after n failures: exponential from 5 s, capped at 1 h,
// with ±20% jitter.
func Backoff(n int) time.Duration {
	d := 5 * time.Second << min(n, 10)
	if d > time.Hour || d <= 0 {
		d = time.Hour
	}
	j := 0.8 + rand.Float64()*0.4 //nolint:gosec // G404: retry jitter needs no cryptographic randomness
	return time.Duration(float64(d) * j)
}

func (r *Runner) execute(parent context.Context, j *Job) {
	r.mu.RLock()
	h, ok := r.handlers[j.Kind]
	timeout := r.timeouts[j.Kind]
	r.mu.RUnlock()
	if !ok {
		return
	}
	// Jobs finish even during shutdown, bounded by their timeout.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	defer cancel()
	var span *tracing.Span
	if tracing.Enabled() {
		ctx, span = tracing.Start(ctx, "job."+j.Kind, tracing.String(tracing.AttrJobKind, j.Kind),
			tracing.Int64(tracing.AttrJobID, j.ID), tracing.Int(tracing.AttrJobAttempt, j.Attempts),
			tracing.String(tracing.AttrTenantID, j.TenantID), tracing.String(tracing.AttrEnvironment, j.Environment))
		defer span.End()
	}
	start := time.Now()
	err := r.checkTenant(ctx, j)
	if err == nil {
		func() {
			defer func() {
				if p := recover(); p != nil {
					err = fmt.Errorf("panic: %v", p)
				}
			}()
			err = h(ctx, j)
		}()
	}
	done := context.WithoutCancel(parent)
	var ra *RetryAfter
	var perm *Permanent
	traceJob(span, err)
	switch {
	case err == nil:
		r.finish(done, `WITH again AS (UPDATE jobs SET run_at = rerun_at, rerun_at = NULL, attempts = 0, claimed_until = NULL, claimed_by = NULL, last_error = NULL
				WHERE id = $1 AND claimed_by = $2 AND rerun_at IS NOT NULL RETURNING id)
			DELETE FROM jobs WHERE id = $1 AND claimed_by = $2 AND rerun_at IS NULL AND NOT EXISTS (SELECT 1 FROM again)`, j.ID, r.WorkerID)
	case errors.As(err, &ra):
		r.finish(done, `UPDATE jobs SET run_at = now() + $3::interval, claimed_until = NULL, claimed_by = NULL, last_error = $4,
				attempts = CASE WHEN unique_key LIKE 'cron:%' THEN 0 ELSE attempts - 1 END
			WHERE id = $1 AND claimed_by = $2`, j.ID, r.WorkerID, fmt.Sprintf("%d milliseconds", ra.After.Milliseconds()), truncate(ra.Reason, 500))
	case errors.As(err, &perm) || j.Attempts >= j.MaxAttempts:
		r.Log.Error("job failed permanently", "kind", j.Kind, "job_id", j.ID, "attempts", j.Attempts, "error", err)
		r.finish(done, `UPDATE jobs SET failed_at = now(), claimed_until = NULL, last_error = $3 WHERE id = $1 AND claimed_by = $2`,
			j.ID, r.WorkerID, truncate(err.Error(), 2000))
	default:
		r.Log.Warn("job failed, will retry", "kind", j.Kind, "job_id", j.ID, "attempts", j.Attempts, "error", err,
			"duration_ms", time.Since(start).Milliseconds())
		r.finish(done, `UPDATE jobs SET run_at = now() + $3::interval, claimed_until = NULL, claimed_by = NULL, last_error = $4
			WHERE id = $1 AND claimed_by = $2`, j.ID, r.WorkerID, fmt.Sprintf("%d milliseconds", Backoff(j.Attempts-1).Milliseconds()), truncate(err.Error(), 2000))
	}
}

// ErrTenantMismatch rejects a tenant-scoped job whose payload names an object of another tenant
// or environment (12 TST-TEN-005). Such a job is never run: it is dead-lettered and alerted.
var ErrTenantMismatch = errors.New("job payload references an object of another tenant or environment")

// OwnerTables maps payload fields that name a tenant-owned object to the table holding it.
// Before a tenant-scoped job runs, every such field present in its payload must resolve to a
// row of the job's tenant and environment (or to no row: the handler decides what a missing
// object means).
var OwnerTables = map[string]string{
	"connection_id": "provider_connections", "payment_id": "payments", "attempt_id": "payment_attempts",
	"refund_id": "refunds", "operation_id": "operations", "mandate_id": "mandates", "dispute_id": "disputes",
	"subscription_id": "subscriptions", "export_id": "exports", "run_id": "reconciliation_runs", "alert_channel_id": "alert_channels",
	"batch_id": "batches", "report_run_id": "report_runs", "qr_code_id": "qr_codes", "virtual_account_id": "virtual_accounts",
	"transfer_id": "transfers",
}

var tenantMismatchTotal = metrics.Default.NewCounterVec(metrics.JobsTenantMismatchTotal,
	"Tenant-scoped jobs rejected because their payload names another tenant's (or environment's) object.", "kind")

// checkTenant enforces that a tenant-scoped job only names objects of its own scope. A
// mismatch is a Permanent error, logged at error level with alert=true and counted in
// paymesh_jobs_tenant_mismatch_total.
func (r *Runner) checkTenant(ctx context.Context, j *Job) error {
	if j.TenantID == "" || r.DB == nil || len(j.Payload) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(j.Payload, &m) != nil {
		return nil // not an object: nothing to check
	}
	// One query for all fields: every job pays for this check.
	var q strings.Builder
	var args []any
	for field, table := range OwnerTables {
		if id, _ := m[field].(string); id != "" {
			if len(args) > 0 {
				q.WriteString(" UNION ALL ")
			}
			args = append(args, id)
			fmt.Fprintf(&q, "SELECT '%s', id, tenant_id, environment FROM %s WHERE id = $%d", field, table, len(args))
			if table == "payments" {
				from, to := ids.CreatedAround(id)
				args = append(args, from, to)
				fmt.Fprintf(&q, " AND created_at BETWEEN $%d AND $%d", len(args)-1, len(args))
			}
		}
	}
	if len(args) == 0 {
		return nil
	}
	type owner struct{ Field, ID, Tenant, Env string }
	var owners []owner
	err := r.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, q.String(), args...)
		if err != nil {
			return err
		}
		owners, err = pgx.CollectRows(rows, pgx.RowToStructByPos[owner])
		return err
	})
	if err != nil {
		return fmt.Errorf("jobs: tenant check: %w", err)
	}
	for _, o := range owners {
		if o.Tenant != j.TenantID || o.Env != j.Environment {
			tenantMismatchTotal.With(j.Kind).Inc()
			r.Log.Error("job rejected: payload names an object of another tenant", "alert", true, "kind", j.Kind, "job_id", j.ID,
				"tenant_id", j.TenantID, "environment", j.Environment, "field", o.Field, "object_id", o.ID,
				"object_tenant_id", o.Tenant, "object_environment", o.Env)
			return &Permanent{Err: fmt.Errorf("%w: %s %s", ErrTenantMismatch, o.Field, o.ID)}
		}
	}
	return nil
}

// traceJob records the job outcome on its span (error type only, never the message).
func traceJob(span *tracing.Span, err error) {
	if span == nil {
		return
	}
	var ra *RetryAfter
	outcome := "succeeded"
	switch {
	case err == nil:
	case errors.As(err, &ra):
		outcome = "retry_after"
	default:
		outcome = "failed"
		span.RecordError(err)
	}
	span.SetAttr(tracing.String(tracing.AttrJobOutcome, outcome))
}

func (r *Runner) finish(ctx context.Context, q string, args ...any) {
	if err := r.DB.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, q, args...); return err }); err != nil {
		r.Log.Error("jobs: update failed", "error", err)
	}
}

// truncate also drops what PostgreSQL refuses in a text.
func truncate(s string, n int) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s[:min(len(s), n)], "\x00", ""), "")
}

func (r *Runner) listen(ctx context.Context) {
	for ctx.Err() == nil {
		conn, err := r.DB.Pool.Acquire(ctx)
		if err != nil {
			sleep(ctx, 5*time.Second)
			continue
		}
		if _, err := conn.Exec(ctx, `LISTEN paymesh_jobs`); err != nil {
			conn.Release()
			sleep(ctx, 5*time.Second)
			continue
		}
		for ctx.Err() == nil {
			if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
				break
			}
			r.Wake()
		}
		conn.Release()
	}
}

func (r *Runner) cronLoop(ctx context.Context) {
	if len(r.crons) == 0 {
		return
	}
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		r.scheduleCrons(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (r *Runner) scheduleCrons(ctx context.Context) {
	now := time.Now()
	err := r.DB.System(ctx, func(tx db.Tx) error {
		for _, c := range r.crons {
			next := now.Truncate(c.Interval).Add(c.Interval)
			// One pending row per cron kind; its run_at is the next bucket boundary.
			if _, err := tx.Exec(ctx, `INSERT INTO jobs (kind, payload, run_at, max_attempts, unique_key)
				VALUES ($1, $2, $3, 3, $4) ON CONFLICT (unique_key) DO NOTHING`,
				c.Kind, mustJSON(c.Payload), next, "cron:"+c.Kind); err != nil {
				return err
			}
		}
		// Cron rows that died are revived for the next bucket (a failing cron must not stop forever).
		_, err := tx.Exec(ctx, `UPDATE jobs SET failed_at = NULL, attempts = 0, run_at = now() + interval '1 minute'
			WHERE unique_key LIKE 'cron:%' AND failed_at IS NOT NULL AND failed_at < now() - interval '1 minute'`)
		return err
	})
	if err != nil && ctx.Err() == nil {
		r.Log.Error("jobs: cron scheduling failed", "error", err)
	}
}

func mustJSON(v any) []byte {
	if v == nil {
		return []byte("{}")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Stats returns pending/failed counts per kind (metrics, /health/details).
func Stats(ctx context.Context, d *db.DB) (map[string][2]int64, error) {
	out := map[string][2]int64{}
	err := d.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind, count(*) FILTER (WHERE failed_at IS NULL), count(*) FILTER (WHERE failed_at IS NOT NULL) FROM jobs GROUP BY kind`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var p, f int64
			if err := rows.Scan(&k, &p, &f); err != nil {
				return err
			}
			out[k] = [2]int64{p, f}
		}
		return rows.Err()
	})
	return out, err
}

// ErrNoRows re-exported for handlers.
var ErrNoRows = pgx.ErrNoRows
