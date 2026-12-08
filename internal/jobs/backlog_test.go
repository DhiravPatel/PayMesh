package jobs

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// A full runner used to look for more work only once per poll interval: a backlog drained at
// Concurrency jobs a second, however short the jobs.
func TestBacklogDrainsWithoutWaitingForThePoll(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	const n = 60
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO jobs (kind, payload, run_at) SELECT 'short', '{}', now() FROM generate_series(1, $1)`, n)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(d, 4, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.PollEvery = time.Minute
	var ran atomic.Int64
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	r.Handle("short", time.Minute, func(context.Context, *Job) error {
		if ran.Add(1) == n {
			stop()
		}
		return nil
	})
	timeout := time.AfterFunc(30*time.Second, stop)
	defer timeout.Stop()
	if err := r.Run(rctx); err != nil {
		t.Fatal(err)
	}
	if ran.Load() != n {
		t.Fatalf("%d of %d jobs ran before the next poll", ran.Load(), n)
	}
}
