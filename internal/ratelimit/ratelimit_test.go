package ratelimit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/metrics"
)

// fakeQuerier answers QueryRow with a scripted row and records the arguments.
type fakeQuerier struct {
	mu    sync.Mutex
	calls int
	args  [][]any
	row   func(ctx context.Context) pgx.Row
}

func (f *fakeQuerier) QueryRow(ctx context.Context, _ string, args ...any) pgx.Row {
	f.mu.Lock()
	f.calls++
	f.args = append(f.args, args)
	f.mu.Unlock()
	return f.row(ctx)
}

func (f *fakeQuerier) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type rowFunc func(dest ...any) error

func (r rowFunc) Scan(dest ...any) error { return r(dest...) }

// okRow returns a decided bucket.
func okRow(tokens float64, allowed bool) func(context.Context) pgx.Row {
	return func(context.Context) pgx.Row {
		return rowFunc(func(dest ...any) error {
			*dest[0].(*float64) = tokens
			*dest[1].(*bool) = allowed
			return nil
		})
	}
}

// errRow fails like a refused connection or a missing table.
func errRow(err error) func(context.Context) pgx.Row {
	return func(context.Context) pgx.Row { return rowFunc(func(...any) error { return err }) }
}

// hangRow blocks until the statement's context ends, like a database that does not answer.
func hangRow(ctx context.Context) pgx.Row {
	return rowFunc(func(...any) error {
		<-ctx.Done()
		return ctx.Err()
	})
}

// logCounter is a slog handler that keeps every record.
type logCounter struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *logCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *logCounter) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r)
	return nil
}
func (h *logCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *logCounter) WithGroup(string) slog.Handler      { return h }

func (h *logCounter) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.recs)
}

func (h *logCounter) attr(i int, key string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var v string
	h.recs[i].Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			v = a.Value.String()
			return false
		}
		return true
	})
	return v
}

// testStore returns a store on q with a controllable process clock.
func testStore(q querier) (*Store, *time.Time, *logCounter, *metrics.Registry) {
	lc := &logCounter{}
	reg := metrics.NewRegistry()
	s := newStore(q, slog.New(lc), reg)
	now := time.Unix(1_700_000_000, 0)
	s.now = func() time.Time { return now }
	return s, &now, lc, reg
}

func counter(t *testing.T, reg *metrics.Registry, reason string) float64 {
	t.Helper()
	return reg.NewCounterVec(metrics.RateLimitFallbackTotal, "", "reason").With(reason).Value()
}

func TestTakeReturnsTheStatementResult(t *testing.T) {
	q := &fakeQuerier{row: okRow(1.5, true)}
	s, _, _, reg := testStore(q)
	r, ok := s.Take(context.Background(), "api|ten_1|test|write", 100, 200)
	if !ok || !r.Allowed || r.Tokens != 1.5 {
		t.Fatalf("take: %+v ok=%v", r, ok)
	}
	// The key is stored as its SHA-256 (no e-mail or IP address in clear); limit and burst are
	// passed as parameters, and the database clock is used (no time parameter).
	want := sha256.Sum256([]byte("api|ten_1|test|write"))
	args := q.args[0]
	if !bytes.Equal(args[0].([]byte), want[:]) || args[1] != 100.0 || args[2] != 200 || args[3].(*time.Time) != nil {
		t.Fatalf("args %v", args)
	}
	for _, reason := range []string{ReasonError, ReasonTimeout, ReasonBackoff} {
		if v := counter(t, reg, reason); v != 0 {
			t.Fatalf("fallback %s counted on success: %v", reason, v)
		}
	}
}

func TestTakeFallsBackAndBacksOff(t *testing.T) {
	q := &fakeQuerier{row: errRow(errors.New(`relation "rate_limit_buckets" does not exist`))}
	s, now, lc, reg := testStore(q)
	if _, ok := s.Take(context.Background(), "k", 1, 1); ok {
		t.Fatal("a failed statement must not decide")
	}
	if counter(t, reg, ReasonError) != 1 || lc.count() != 1 {
		t.Fatalf("error not counted/logged: %v, %d logs", counter(t, reg, ReasonError), lc.count())
	}
	// Within the back-off window the database is not called at all.
	*now = now.Add(Backoff / 2)
	for i := 0; i < 50; i++ {
		if _, ok := s.Take(context.Background(), "k", 1, 1); ok {
			t.Fatal("decided during back-off")
		}
	}
	if q.n() != 1 || counter(t, reg, ReasonBackoff) != 50 {
		t.Fatalf("back-off: %d calls, %v backoff fallbacks", q.n(), counter(t, reg, ReasonBackoff))
	}
	// After it, the next request probes the database again, and a healthy answer is used.
	*now = now.Add(Backoff)
	q.row = okRow(0, true)
	if r, ok := s.Take(context.Background(), "k", 1, 1); !ok || !r.Allowed || q.n() != 2 {
		t.Fatalf("no recovery after back-off: %+v ok=%v calls=%d", r, ok, q.n())
	}
}

func TestTakeTimesOut(t *testing.T) {
	q := &fakeQuerier{row: hangRow}
	s, _, _, reg := testStore(q)
	start := time.Now()
	if _, ok := s.Take(context.Background(), "k", 1, 1); ok {
		t.Fatal("a hanging statement must not decide")
	}
	if el := time.Since(start); el < Timeout || el > Timeout+time.Second {
		t.Fatalf("take returned after %s, want about %s", el, Timeout)
	}
	if counter(t, reg, ReasonTimeout) != 1 || counter(t, reg, ReasonError) != 0 {
		t.Fatalf("timeout counted as %v timeout / %v error", counter(t, reg, ReasonTimeout), counter(t, reg, ReasonError))
	}
}

func TestTakeIgnoresRequestCancellation(t *testing.T) {
	// A client that disconnected cancels the request context; that is not a store failure.
	q := &fakeQuerier{row: func(ctx context.Context) pgx.Row {
		if ctx.Err() != nil {
			return errRow(ctx.Err())(ctx)
		}
		return okRow(3, true)(ctx)
	}}
	s, _, _, _ := testStore(q)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r, ok := s.Take(ctx, "k", 1, 5); !ok || !r.Allowed {
		t.Fatalf("cancelled request context made the store fail: %+v ok=%v", r, ok)
	}
}

func TestFallbackLogIsThrottled(t *testing.T) {
	q := &fakeQuerier{row: errRow(errors.New("connection refused"))}
	s, now, lc, reg := testStore(q)
	// A failure every back-off period for just under a minute: one log line.
	for el := time.Duration(0); el < LogEvery; el += Backoff {
		*now = time.Unix(1_700_000_000, 0).Add(el)
		s.Take(context.Background(), "k", 1, 1)
	}
	failures := counter(t, reg, ReasonError)
	if lc.count() != 1 || failures != float64(LogEvery/Backoff) {
		t.Fatalf("%d log lines for %v failures, want 1", lc.count(), failures)
	}
	// The next failure after the interval logs again, with the failures since the last line.
	*now = time.Unix(1_700_000_000, 0).Add(LogEvery)
	s.Take(context.Background(), "k", 1, 1)
	if lc.count() != 2 || lc.attr(1, "failures") != "60" || lc.attr(1, "reason") != ReasonError {
		t.Fatalf("second line: %d lines, failures=%s reason=%s", lc.count(), lc.attr(1, "failures"), lc.attr(1, "reason"))
	}
	if !strings.Contains(lc.attr(1, "error"), "connection refused") {
		t.Fatalf("error not logged: %q", lc.attr(1, "error"))
	}
}

func TestTakeAgainstUnreachableDatabase(t *testing.T) {
	// Nothing listens on port 1: the pool's dial is refused at once.
	pool, err := pgxpool.New(context.Background(), "postgres://paymesh@127.0.0.1:1/paymesh?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s, _, _, reg := testStore(pool)
	start := time.Now()
	if _, ok := s.Take(context.Background(), "k", 1, 1); ok {
		t.Fatal("unreachable database decided a request")
	}
	if el := time.Since(start); el > Timeout+time.Second {
		t.Fatalf("take blocked for %s", el)
	}
	if counter(t, reg, ReasonError)+counter(t, reg, ReasonTimeout) != 1 {
		t.Fatal("fallback not counted")
	}
}

func TestRegisterSchedulesPurge(t *testing.T) {
	r := jobs.NewRunner(nil, 1, slog.New(&logCounter{}))
	Register(r, nil, nil)
	found := false
	for _, k := range r.Kinds() {
		found = found || k == JobPurge
	}
	if !found {
		t.Fatalf("kinds %v without %s", r.Kinds(), JobPurge)
	}
}
