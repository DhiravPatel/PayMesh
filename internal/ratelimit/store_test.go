package ratelimit

import (
	"context"
	"crypto/sha256"
	"io"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/metrics"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Integration tests against PostgreSQL (skipped without PAYMESH_TEST_DATABASE_URL). Each
// "replica" is a Store on its own connection pool to the same database, as two API processes
// would be.

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// replica returns a store on a new pool to d's database. Its timeout is generous: these tests
// check the shared maths, and on a host running many test packages against one server a
// statement (or dialling a connection) can exceed the production Timeout, which would make the
// store fall back. Tests of the timeout set it back.
func replica(t *testing.T, d *db.DB) (*Store, *metrics.Registry) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), d.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	reg := metrics.NewRegistry()
	s := newStore(pool, quiet(), reg)
	s.timeout = 10 * time.Second
	return s, reg
}

// fixedClock makes the statement use t instead of the database clock; *t can be moved.
func fixedClock(s *Store, at *time.Time) { s.dbNow = func() time.Time { return *at } }

func take(t *testing.T, s *Store, key string, rate float64, burst int) Result {
	t.Helper()
	r, ok := s.Take(context.Background(), key, rate, burst)
	if !ok {
		t.Fatalf("take %s: the shared store did not decide", key)
	}
	return r
}

func rows(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM rate_limit_buckets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The bucket maths of the statement, on the scenario of the in-memory limiter's test
// (internal/api TestRateLimiter): burst 3 at 2 tokens/s.
func TestSharedBucketMaths(t *testing.T) {
	d := testdb.New(t)
	s, _ := replica(t, d)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fixedClock(s, &at)
	for i := 0; i < 3; i++ {
		if r := take(t, s, "k", 2, 3); !r.Allowed || r.Tokens != float64(2-i) {
			t.Fatalf("take %d: %+v", i, r)
		}
	}
	if r := take(t, s, "k", 2, 3); r.Allowed || r.Tokens != 0 {
		t.Fatalf("over burst: %+v", r)
	}
	if !take(t, s, "other", 2, 3).Allowed {
		t.Fatal("buckets are not per key")
	}
	at = at.Add(500 * time.Millisecond) // one token at 2/s
	if r := take(t, s, "k", 2, 3); !r.Allowed || r.Tokens != 0 {
		t.Fatalf("no refill: %+v", r)
	}
	if take(t, s, "k", 2, 3).Allowed {
		t.Fatal("refilled too much")
	}
	// Partial refill is kept as a fraction; refill is capped at the burst.
	at = at.Add(250 * time.Millisecond)
	if r := take(t, s, "k", 2, 3); r.Allowed || math.Abs(r.Tokens-0.5) > 1e-9 {
		t.Fatalf("half a token: %+v", r)
	}
	at = at.Add(time.Hour)
	if r := take(t, s, "k", 2, 3); !r.Allowed || r.Tokens != 2 {
		t.Fatalf("refill not capped at the burst: %+v", r)
	}
	// A database clock that steps back refills nothing (and takes nothing extra).
	at = at.Add(-time.Minute)
	if r := take(t, s, "k", 2, 3); !r.Allowed || r.Tokens != 1 {
		t.Fatalf("clock step back: %+v", r)
	}
	// Burst 0 never allows, as in memory.
	if r := take(t, s, "zero", 2, 0); r.Allowed || r.Tokens != 0 {
		t.Fatalf("burst 0: %+v", r)
	}
	// Keys are stored hashed.
	h := sha256.Sum256([]byte("k"))
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM rate_limit_buckets WHERE key = $1`, h[:]).Scan(&n); err != nil || n != 1 {
		t.Fatalf("hashed key row: %d %v", n, err)
	}
}

func TestSharedBucketLimitChangeResets(t *testing.T) {
	d := testdb.New(t)
	s, _ := replica(t, d)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fixedClock(s, &at)
	take(t, s, "k", 1, 2)
	take(t, s, "k", 1, 2)
	if take(t, s, "k", 1, 2).Allowed {
		t.Fatal("burst 2 allowed a third request")
	}
	// A new burst starts a full bucket under the new limit.
	if r := take(t, s, "k", 1, 5); !r.Allowed || r.Tokens != 4 {
		t.Fatalf("burst change: %+v", r)
	}
	for i := 0; i < 4; i++ {
		take(t, s, "k", 1, 5)
	}
	if take(t, s, "k", 1, 5).Allowed {
		t.Fatal("burst 5 allowed a sixth request")
	}
	// So does a new rate.
	if r := take(t, s, "k", 2, 5); !r.Allowed || r.Tokens != 4 {
		t.Fatalf("rate change: %+v", r)
	}
}

// Two replicas see one bucket: what one takes, the other cannot.
func TestTwoReplicasShareOneBucket(t *testing.T) {
	d := testdb.New(t)
	a, _ := replica(t, d)
	b, _ := replica(t, d)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fixedClock(a, &at)
	fixedClock(b, &at)
	for i := 0; i < 4; i++ {
		s := a
		if i%2 == 1 {
			s = b
		}
		if r := take(t, s, "login|ip|192.0.2.1", 10.0/60, 4); !r.Allowed {
			t.Fatalf("attempt %d refused: %+v", i, r)
		}
	}
	if take(t, a, "login|ip|192.0.2.1", 10.0/60, 4).Allowed || take(t, b, "login|ip|192.0.2.1", 10.0/60, 4).Allowed {
		t.Fatal("a replica allowed beyond the shared burst")
	}
	at = at.Add(6 * time.Second) // one token at 10/min
	if !take(t, b, "login|ip|192.0.2.1", 10.0/60, 4).Allowed || take(t, a, "login|ip|192.0.2.1", 10.0/60, 4).Allowed {
		t.Fatal("the refilled token was not shared exactly once")
	}
}

// Two replicas hammering one key concurrently on the database clock grant at most
// burst + rate x elapsed requests together.
func TestTwoReplicasConcurrentBudget(t *testing.T) {
	d := testdb.New(t)
	a, ra := replica(t, d)
	b, rb := replica(t, d)
	// Fallbacks (none expected with the generous test timeout) would measure the wrong store;
	// they are asserted to be zero below.
	const rate, burst = 40.0, 30
	const run = time.Second
	var allowed, decided atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for _, s := range []*Store{a, b} {
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Since(start) < run {
					r, ok := s.Take(context.Background(), "api|ten_x|live|write", rate, burst)
					if !ok {
						return
					}
					decided.Add(1)
					if r.Allowed {
						allowed.Add(1)
					}
				}
			}()
		}
	}
	wg.Wait()
	elapsed := time.Since(start)
	for _, reg := range []*metrics.Registry{ra, rb} {
		for _, reason := range []string{ReasonError, ReasonTimeout, ReasonBackoff} {
			if v := reg.NewCounterVec(metrics.RateLimitFallbackTotal, "", "reason").With(reason).Value(); v != 0 {
				t.Fatalf("%v fallbacks (%s) during the run", v, reason)
			}
		}
	}
	limit := float64(burst) + rate*elapsed.Seconds()
	got := allowed.Load()
	t.Logf("%d requests decided in %s, %d allowed (bound %.2f)", decided.Load(), elapsed.Round(time.Millisecond), got, limit)
	if float64(got) > limit {
		t.Fatalf("two replicas allowed %d requests, more than burst + rate x elapsed = %.2f", got, limit)
	}
	if got < burst {
		t.Fatalf("only %d allowed, less than the burst %d", got, burst)
	}
	if decided.Load() <= got {
		t.Fatalf("no request was refused (%d decided): the run did not exceed the limit", decided.Load())
	}
}

// A statement that cannot get its row (here: locked by another transaction, as a stuck
// database would leave it) times out, and the caller falls back.
func TestTakeTimesOutOnLockedRow(t *testing.T) {
	d := testdb.New(t)
	s, reg := replica(t, d)
	take(t, s, "k", 1, 5)
	ctx := context.Background()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte("k"))
	if _, err := tx.Exec(ctx, `SELECT 1 FROM rate_limit_buckets WHERE key = $1 FOR UPDATE`, h[:]); err != nil {
		t.Fatal(err)
	}
	s.timeout = Timeout
	start := time.Now()
	_, ok := s.Take(ctx, "k", 1, 5)
	el := time.Since(start)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if ok || el > Timeout+time.Second {
		t.Fatalf("locked row: ok=%v after %s", ok, el)
	}
	if v := reg.NewCounterVec(metrics.RateLimitFallbackTotal, "", "reason").With(ReasonTimeout).Value(); v != 1 {
		t.Fatalf("timeout fallbacks %v", v)
	}
	// After the back-off the store decides again (the timed-out connection was replaced).
	time.Sleep(Backoff + 50*time.Millisecond)
	s.timeout = 10 * time.Second
	if r := take(t, s, "k", 1, 5); !r.Allowed {
		t.Fatalf("after recovery: %+v", r)
	}
}

func TestPurgeRemovesIdleRows(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	s, _ := replica(t, d)
	var dbNow time.Time
	if err := d.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	at := dbNow.Add(-10 * time.Minute)
	fixedClock(s, &at)
	// Full again 1.5 s after its last request, ten minutes ago: idle.
	take(t, s, "idle", 2, 3)
	// Refills in 10 000 s: not full yet.
	take(t, s, "slow", 0.001, 10)
	// Rate 0 never refills, but was untouched for longer than MaxIdle.
	at = dbNow.Add(-MaxIdle - time.Minute)
	take(t, s, "stale", 0, 1)
	// Used now (database clock): active.
	s.dbNow = nil
	take(t, s, "active", 2, 3)
	// Full by now but within IdleMargin: kept until the margin has passed.
	at = dbNow.Add(-IdleMargin / 2)
	fixedClock(s, &at)
	take(t, s, "recent", 100, 2)
	if n := rows(t, d); n != 5 {
		t.Fatalf("%d rows before the purge", n)
	}
	n, err := Purge(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("purged %d rows, want 2 (idle, stale)", n)
	}
	left := map[[32]byte]bool{}
	r, err := d.Pool.Query(ctx, `SELECT key FROM rate_limit_buckets`)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var k []byte
		if err := r.Scan(&k); err != nil {
			t.Fatal(err)
		}
		left[[32]byte(k)] = true
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"slow", "active", "recent"} {
		if !left[sha256.Sum256([]byte(k))] {
			t.Errorf("row %q purged", k)
		}
	}
	// A purged key starts a full bucket, exactly as if it had been kept.
	s.dbNow = nil
	if r := take(t, s, "idle", 2, 3); !r.Allowed || r.Tokens != 2 {
		t.Fatalf("purged key: %+v", r)
	}
	if n, err := Purge(ctx, d); err != nil || n != 0 {
		t.Fatalf("second purge: %d %v", n, err)
	}
}

// The purge deletes in batches until a batch comes back short.
func TestPurgeBatches(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	if _, err := d.Pool.Exec(ctx, `INSERT INTO rate_limit_buckets (key, rate, burst, tokens, allowed, updated_at)
		SELECT sha256(int4send(i)), 1, 1, 1, true, clock_timestamp() - interval '1 hour' FROM generate_series(1, $1) i`, purgeBatch+7); err != nil {
		t.Fatal(err)
	}
	n, err := Purge(ctx, d)
	if err != nil || n != purgeBatch+7 || rows(t, d) != 0 {
		t.Fatalf("purged %d (%v), %d left", n, err, rows(t, d))
	}
}

// The migration creates the table unlogged, so its writes produce no WAL.
func TestBucketsTableIsUnlogged(t *testing.T) {
	d := testdb.New(t)
	var persistence string
	if err := d.Pool.QueryRow(context.Background(), `SELECT relpersistence::text FROM pg_class WHERE oid = 'rate_limit_buckets'::regclass`).Scan(&persistence); err != nil {
		t.Fatal(err)
	}
	if persistence != "u" {
		t.Fatalf("relpersistence %q, want u (unlogged)", persistence)
	}
}
