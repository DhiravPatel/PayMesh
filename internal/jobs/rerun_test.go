package jobs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

// A job that failed for good does not block its key, and one scheduled again while it runs runs again.
func TestUniqueKeyStartsOver(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	enqueue := func(s Spec) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { return Enqueue(ctx, tx, s) }); err != nil {
			t.Fatal(err)
		}
	}
	var dead, again atomic.Int32
	r := NewRunner(d, 4, nil)
	r.PollEvery = 50 * time.Millisecond
	r.Handle("dead", time.Second, func(context.Context, *Job) error {
		dead.Add(1)
		return &Permanent{Err: errors.New(strings.Repeat("₹", 2000) + "\x00")} // cut inside a character
	})
	r.Handle("again", time.Second, func(context.Context, *Job) error {
		if again.Add(1) == 1 {
			enqueue(Spec{Kind: "again", UniqueKey: "a", RunAt: time.Now().Add(1500 * time.Millisecond)})
		}
		return nil
	})
	enqueue(Spec{Kind: "dead", UniqueKey: "d"})
	enqueue(Spec{Kind: "again", UniqueKey: "a"})
	go r.Run(ctx)
	failed := func() bool {
		st, _ := Stats(ctx, d)
		return st["dead"][1] == 1
	}
	until(t, "the job fails", failed)
	enqueue(Spec{Kind: "dead", UniqueKey: "d"})
	until(t, "it starts over", func() bool { return dead.Load() == 2 })
	until(t, "the job scheduled itself again", func() bool { return again.Load() == 2 })
	until(t, "it is gone", func() bool { st, _ := Stats(ctx, d); return st["again"][0] == 0 })

	// A sweeper leaves a job alone that has just failed, and revives an old one.
	until(t, "the job fails again", failed)
	sweep := func() {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { return EnqueueIfAbsent(ctx, tx, Spec{Kind: "dead", UniqueKey: "d"}) }); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	if !failed() {
		t.Fatal("revived at once")
	}
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE jobs SET failed_at = now() - interval '1 hour' WHERE unique_key='d'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sweep()
	until(t, "the sweeper revives it", func() bool { return dead.Load() == 3 })
}

func TestTryLock(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	unlock, ok, err := d.TryLock(ctx, "k")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, err := d.TryLock(ctx, "k"); err != nil || ok {
		t.Fatal("locked twice", err)
	}
	if u, ok, err := d.TryLock(ctx, "other"); err != nil || !ok {
		t.Fatal(ok, err)
	} else {
		u()
	}
	unlock()
	unlock, ok, err = d.TryLock(ctx, "k")
	if err != nil || !ok {
		t.Fatal("not unlocked", err)
	}
	// Its holder died: the lock runs out.
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE locks SET until = now() - interval '1 second'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	u, ok, err := d.TryLock(ctx, "k")
	if err != nil || !ok {
		t.Fatal("a dead holder keeps the lock", err)
	}
	unlock() // the old holder does not open the new one's lock
	if _, ok, _ := d.TryLock(ctx, "k"); ok {
		t.Fatal("unlocked by somebody else")
	}
	u()
}
