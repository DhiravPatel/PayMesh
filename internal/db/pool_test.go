package db_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestWakeAfterCommit(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	conn, err := d.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `LISTEN wake_test`); err != nil {
		t.Fatal(err)
	}
	wake := func(payload string, result error) {
		_ = d.System(ctx, func(tx db.Tx) error {
			if err := db.Wake(ctx, tx, "wake_test", payload); err != nil {
				t.Error(err)
			}
			return result
		})
	}
	wake("rolled back", context.Canceled)
	wake("committed", nil)
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, err := conn.Conn().WaitForNotification(wctx)
	if err != nil || n.Payload != "committed" {
		t.Fatalf("%+v %v, want the wake-up of the committed transaction only", n, err)
	}
	if _, err := conn.Exec(ctx, `UNLISTEN wake_test`); err != nil {
		t.Fatal(err)
	}
}

// Background work leaves connections for requests, and Overloaded reports a pool that has had
// nothing to give for seconds.
func TestBackgroundShareAndOverload(t *testing.T) {
	base, ctx := testdb.New(t), context.Background()
	d, err := db.Open(ctx, db.Options{URL: base.Pool.Config().ConnString(), MaxConns: 4, BackgroundConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var open, most atomic.Int64
	hold := make(chan struct{})
	var wg sync.WaitGroup
	run := func(ctx context.Context) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.System(ctx, func(db.Tx) error {
				most.Store(max(most.Load(), open.Add(1)))
				<-hold
				open.Add(-1)
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	for range 8 {
		run(db.Background(ctx))
	}
	// A request still gets a connection at once.
	if err := d.System(ctx, func(tx db.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := open.Load(); n != 2 {
		t.Errorf("%d background transactions at once, want 2", n)
	}
	if d.Overloaded() {
		t.Error("overloaded while connections are free")
	}
	for range 3 { // requests: two get the remaining connections, one waits
		run(ctx)
	}
	time.Sleep(2500 * time.Millisecond)
	if !d.Overloaded() {
		t.Error("not overloaded although a request has waited for 2.5 s")
	}
	close(hold)
	wg.Wait()
	if d.Overloaded() {
		t.Error("still overloaded with an idle pool")
	}
}
