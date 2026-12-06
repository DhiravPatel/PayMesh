package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestRunner(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ok, flaky, polled atomic.Int32
	r := NewRunner(d, 4, nil)
	r.PollEvery = 50 * time.Millisecond
	r.Handle("ok", time.Second, func(ctx context.Context, j *Job) error {
		var p struct{ N int }
		_ = j.Decode(&p)
		ok.Add(int32(p.N))
		return nil
	})
	r.Handle("flaky", time.Second, func(ctx context.Context, j *Job) error {
		flaky.Add(1)
		return &Permanent{Err: errors.New("boom")}
	})
	r.Handle("poll", time.Second, func(ctx context.Context, j *Job) error {
		if polled.Add(1) < 3 {
			return &RetryAfter{After: 10 * time.Millisecond, Reason: "not yet"}
		}
		return nil
	})
	err := d.System(ctx, func(tx db.Tx) error {
		for i := 0; i < 10; i++ {
			if err := Enqueue(ctx, tx, Spec{Kind: "ok", Payload: map[string]int{"N": 1}}); err != nil {
				return err
			}
		}
		// Unique key: second enqueue is merged.
		if err := Enqueue(ctx, tx, Spec{Kind: "ok", Payload: map[string]int{"N": 100}, UniqueKey: "u1"}); err != nil {
			return err
		}
		if err := Enqueue(ctx, tx, Spec{Kind: "ok", Payload: map[string]int{"N": 100}, UniqueKey: "u1"}); err != nil {
			return err
		}
		if err := Enqueue(ctx, tx, Spec{Kind: "flaky"}); err != nil {
			return err
		}
		return Enqueue(ctx, tx, Spec{Kind: "poll"})
	})
	if err != nil {
		t.Fatal(err)
	}
	go r.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (ok.Load() < 110 || polled.Load() < 3 || flaky.Load() < 1) {
		time.Sleep(20 * time.Millisecond)
	}
	if ok.Load() != 110 || polled.Load() != 3 || flaky.Load() != 1 {
		t.Fatalf("ok=%d polled=%d flaky=%d", ok.Load(), polled.Load(), flaky.Load())
	}
	time.Sleep(100 * time.Millisecond)
	st, _ := Stats(ctx, d)
	if st["flaky"][1] != 1 || st["ok"][0] != 0 {
		t.Fatalf("stats %+v", st)
	}
}
