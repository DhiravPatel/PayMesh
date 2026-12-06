package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// A job running longer than the lease keeps its claim (renewed), so a second runner never
// executes it concurrently; a claim left by a dead worker expires after one lease
// (TST-OPS-004 worker recovery, REQ-WHO-002).
func TestLeaseRenewalAndExpiry(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Generous lease: the renewal must win against a loaded CI database, not a stopwatch.
	const lease = 3 * time.Second
	var running, runs, overlap atomic.Int32
	long := func(ctx context.Context, j *Job) error {
		if running.Add(1) > 1 {
			overlap.Add(1)
		}
		defer running.Add(-1)
		runs.Add(1)
		time.Sleep(3 * lease)
		return nil
	}
	var dead atomic.Int32
	newRunner := func() *Runner {
		r := NewRunner(d, 2, nil)
		r.Lease, r.PollEvery = lease, 50*time.Millisecond
		r.Handle("long", 20*time.Second, long)
		r.Handle("orphan", time.Second, func(context.Context, *Job) error { dead.Add(1); return nil })
		return r
	}
	r1, r2 := newRunner(), newRunner()
	err := d.System(ctx, func(tx db.Tx) error {
		if err := Enqueue(ctx, tx, Spec{Kind: "long"}); err != nil {
			return err
		}
		// Claimed by a worker that died: invisible until its lease ends.
		_, err := tx.Exec(ctx, `INSERT INTO jobs (kind, payload, run_at, max_attempts, claimed_by, claimed_until, attempts)
			VALUES ('orphan', '{}', now(), 5, 'dead-worker', now() + $1::interval, 1)`, (2 * lease).String())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	go r1.Run(ctx)
	go r2.Run(ctx)
	time.Sleep(lease / 3)
	if dead.Load() != 0 {
		t.Fatal("a job still under another worker's lease was executed")
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && (runs.Load() < 1 || running.Load() > 0 || dead.Load() < 1) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(2 * lease) // a lost claim would be re-run now
	if runs.Load() != 1 || overlap.Load() != 0 {
		t.Fatalf("long job ran %d times (%d overlapping); want exactly once", runs.Load(), overlap.Load())
	}
	if dead.Load() != 1 {
		t.Fatalf("orphaned job ran %d times after its lease expired", dead.Load())
	}
	if el := time.Since(start); el > 60*time.Second {
		t.Fatalf("took %s", el)
	}
	var left int
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind IN ('long','orphan')`).Scan(&left)
	}); err != nil || left != 0 {
		t.Fatalf("jobs left: %d %v", left, err)
	}
}
