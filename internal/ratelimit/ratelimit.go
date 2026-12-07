// Package ratelimit keeps API rate-limit token buckets in PostgreSQL, so that every API replica
// draws from one budget (04 §4.1.5, PAYMESH_RATE_LIMIT_STORE=postgres). The in-memory limiter of
// internal/api stays the only store in memory mode and the fallback in postgres mode.
//
// One statement decides a request: an upsert on rate_limit_buckets (migration 0009) that refills
// the bucket for the time elapsed since its previous request, takes a token when one is
// available and returns what is left. Time is the database clock (clock_timestamp(), read after
// the row lock is taken), so clock skew between replicas cannot create or withhold tokens, and
// the row lock serialises concurrent requests for one key across replicas. A row filled under
// another limit (rate or burst) starts again from a full bucket, as the in-memory limiter does.
// Keys are stored as SHA-256 hashes: sign-in e-mail and IP addresses are not kept in clear.
//
// The store never fails or delays a request for long. When the statement errors or takes longer
// than [Timeout], Take reports ok=false and the caller decides with its process-local buckets
// (fail open to per-process limiting). The store is then skipped for [Backoff], because a
// timed-out statement costs pgx its connection and retrying on every request would churn the
// pool of a database that is already slow. Fallbacks are counted in
// paymesh_rate_limit_fallback_total{reason} and logged at most once per [LogEvery].
//
// Rows of idle keys are deleted by the worker's [JobPurge] job once their bucket has been full
// for [IdleMargin]: a full bucket and a missing row are the same thing.
package ratelimit

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
)

// Timeout bounds one shared-store round trip (pool acquire plus statement). The statement is a
// single-row upsert that takes well under a millisecond on a healthy database next to the API;
// 50 ms leaves room for network latency and a busy pool while keeping a sick database from adding
// visible latency to every API request.
const Timeout = 50 * time.Millisecond

// Backoff is how long the store is skipped after a failure. Every request of that window is
// decided by the process-local buckets without a database call; the first request after it
// probes the database again.
const Backoff = time.Second

// LogEvery bounds the fallback warning to one log line per interval (with the number of
// failures since the previous line), however many requests fall back.
const LogEvery = time.Minute

// IdleMargin is how long a bucket must have been full before the purge job deletes its row.
// Deleting a full bucket changes no decision (a missing row starts full); the margin only avoids
// deleting and re-inserting the rows of keys that are used every few seconds.
const IdleMargin = time.Minute

// MaxIdle deletes rows untouched for this long whatever their limit, so a bucket that would
// take longer to refill (or never refills: rate 0) cannot stay forever. Deleting it early only
// errs on the permissive side.
const MaxIdle = 24 * time.Hour

// JobPurge is the worker job that deletes idle rows (every PurgeInterval, one worker).
const JobPurge = "ratelimit.purge"

// PurgeInterval is the schedule of JobPurge. A row therefore lives at most its refill time plus
// IdleMargin plus PurgeInterval after its key's last request.
const PurgeInterval = time.Minute

// purgeBatch bounds the rows deleted per statement: each batch is its own short transaction, so
// a request for a key in the batch never waits on a long DELETE (it would exceed Timeout).
const purgeBatch = 5000

// Fallback reasons (label values of paymesh_rate_limit_fallback_total).
const (
	ReasonTimeout = "timeout" // the statement or the pool acquire exceeded Timeout
	ReasonError   = "error"   // the statement failed (connection refused, missing table, ...)
	ReasonBackoff = "backoff" // skipped without a database call during Backoff
)

// takeSQL decides one request. $1 key hash, $2 rate (tokens/s), $3 burst, $4 the time to use
// instead of the database clock (tests only; NULL in production).
//
// A new key inserts a full bucket minus the token it takes. An existing key is refilled for the
// elapsed time (never negative: a database clock stepped back refills nothing), capped at the
// burst, or reset to a full bucket when its limit differs; then one token is taken when at least
// one is available. The SET expressions are evaluated after the row lock is taken, so the clock
// read there orders concurrent requests for one key correctly.
const takeSQL = `INSERT INTO rate_limit_buckets AS b (key, rate, burst, tokens, allowed, updated_at)
VALUES ($1, $2, $3, greatest($3 - 1, 0), $3 >= 1, coalesce($4, clock_timestamp()))
ON CONFLICT (key) DO UPDATE SET (tokens, allowed, rate, burst, updated_at) = (
	SELECT CASE WHEN f.tokens >= 1 THEN f.tokens - 1 ELSE f.tokens END, f.tokens >= 1,
		excluded.rate, excluded.burst, f.at
	FROM (
		SELECT n.at, CASE WHEN b.rate = excluded.rate AND b.burst = excluded.burst
			THEN least(excluded.burst, b.tokens + greatest(0, extract(epoch FROM n.at - b.updated_at)::float8) * excluded.rate)
			ELSE excluded.burst END::float8 AS tokens
		FROM (SELECT coalesce($4, clock_timestamp()) AS at) n
	) f)
RETURNING tokens, allowed`

// purgeSQL deletes up to $2 rows whose bucket has been full for at least $1 seconds, or that
// were untouched for MaxIdle ($3 seconds). The condition is repeated outside the sub-select so a
// row that a request updated meanwhile is re-checked under its row lock, and kept.
const purgeSQL = `DELETE FROM rate_limit_buckets WHERE key IN (
	SELECT key FROM rate_limit_buckets
	WHERE tokens + (extract(epoch FROM clock_timestamp() - updated_at)::float8 - $1) * rate >= burst
	   OR updated_at < clock_timestamp() - make_interval(secs => $3)
	LIMIT $2)
AND (tokens + (extract(epoch FROM clock_timestamp() - updated_at)::float8 - $1) * rate >= burst
	OR updated_at < clock_timestamp() - make_interval(secs => $3))`

// Result is the state of a bucket after one request.
type Result struct {
	// Allowed reports that the request took a token.
	Allowed bool
	// Tokens is what the bucket holds after the request (fractional; below 1 when refused).
	Tokens float64
}

// querier is the subset of *pgxpool.Pool the store uses (tests substitute failures).
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Config configures a Store.
type Config struct {
	DB      *db.DB
	Logger  *slog.Logger
	Metrics *metrics.Registry
	// Timeout overrides the package Timeout (tests on a loaded host); zero keeps it.
	Timeout time.Duration
}

// Store is the shared bucket store. It is safe for concurrent use.
type Store struct {
	q        querier
	log      *slog.Logger
	fallback *metrics.CounterVec
	timeout  time.Duration
	backoff  time.Duration
	logEvery time.Duration
	// now is the process clock, used only for the back-off window and log throttling.
	now func() time.Time
	// dbNow replaces the database clock in the statement (tests); nil in production.
	dbNow func() time.Time

	skipUntil atomic.Int64 // unix nanoseconds; the store is skipped before this instant

	mu       sync.Mutex
	loggedAt time.Time
	failures int64 // since the last log line
}

// New returns a store on c.DB's pool.
func New(c Config) *Store {
	s := newStore(c.DB.Pool, c.Logger, c.Metrics)
	if c.Timeout > 0 {
		s.timeout = c.Timeout
	}
	return s
}

func newStore(q querier, log *slog.Logger, reg *metrics.Registry) *Store {
	if log == nil {
		log = slog.Default()
	}
	if reg == nil {
		reg = metrics.Default
	}
	return &Store{
		q:   q,
		log: log.With("component", "ratelimit"),
		fallback: reg.NewCounterVec(metrics.RateLimitFallbackTotal,
			"API rate-limit decisions taken with process-local buckets because the shared PostgreSQL store failed, timed out or was backing off.",
			"reason"),
		timeout: Timeout, backoff: Backoff, logEvery: LogEvery, now: time.Now,
	}
}

// Take decides one request for key under the limit (rate tokens per second, burst capacity).
// ok=false means the shared store could not decide (failure, timeout or back-off): the caller
// decides with its own buckets. Take returns within about Timeout whatever the database does,
// and does not depend on ctx being cancelled (a client that goes away is not a store failure).
func (s *Store) Take(ctx context.Context, key string, rate float64, burst int) (Result, bool) {
	if s.now().UnixNano() < s.skipUntil.Load() {
		s.fallback.With(ReasonBackoff).Inc()
		return Result{}, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
	defer cancel()
	h := sha256.Sum256([]byte(key))
	var at *time.Time
	if s.dbNow != nil {
		t := s.dbNow()
		at = &t
	}
	var r Result
	if err := s.q.QueryRow(ctx, takeSQL, h[:], rate, burst, at).Scan(&r.Tokens, &r.Allowed); err != nil {
		reason := ReasonError
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = ReasonTimeout
		}
		s.failed(reason, err)
		return Result{}, false
	}
	return r, true
}

// failed starts the back-off window, counts the fallback and logs it at most once per logEvery.
func (s *Store) failed(reason string, err error) {
	s.fallback.With(reason).Inc()
	now := s.now()
	s.skipUntil.Store(now.Add(s.backoff).UnixNano())
	s.mu.Lock()
	s.failures++
	if !s.loggedAt.IsZero() && now.Sub(s.loggedAt) < s.logEvery {
		s.mu.Unlock()
		return
	}
	n := s.failures
	s.failures, s.loggedAt = 0, now
	s.mu.Unlock()
	s.log.Warn("shared rate-limit store unavailable: deciding with per-process limits",
		"reason", reason, "error", err, "failures", n, "backoff", s.backoff.String())
}

// Purge deletes the rows of idle buckets (full for IdleMargin, or untouched for MaxIdle) in
// batches and returns how many it deleted.
func Purge(ctx context.Context, d *db.DB) (int64, error) {
	var total int64
	for {
		tag, err := d.Pool.Exec(ctx, purgeSQL, IdleMargin.Seconds(), int64(purgeBatch), MaxIdle.Seconds())
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < purgeBatch {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// Register installs the purge job. It is registered whatever PAYMESH_RATE_LIMIT_STORE says: the
// worker may be configured differently from the API, and on an empty table it is one cheap
// statement a minute.
func Register(r *jobs.Runner, d *db.DB, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	r.Handle(JobPurge, time.Minute, func(ctx context.Context, _ *jobs.Job) error {
		n, err := Purge(ctx, d)
		if n > 0 {
			log.Debug("idle rate-limit buckets deleted", "component", "ratelimit", "count", n)
		}
		return err
	})
	r.Every(jobs.Cron{Kind: JobPurge, Interval: PurgeInterval})
}
