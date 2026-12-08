package db

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Wake notifies the listeners of a channel (LISTEN) once tx has committed. It is a hint that
// shortens a poll interval, never the only trigger: it is lost when the process dies right after
// the commit.
//
// It is not sent inside tx, because PostgreSQL lets only one notifying transaction commit at a
// time, server-wide, and holds that lock until the commit is on disk. A payment commits several
// times, so the disk's flush time would cap the payments of the whole installation. One sender
// per process passes the wake-ups on instead, and merges the equal ones that arrive meanwhile.
func Wake(ctx context.Context, tx Tx, channel, payload string) error {
	if h, ok := tx.(*hookTx); ok && h.wakeups != nil {
		AfterCommit(tx, func() { h.wakeups.add(wakeup{channel, payload}) })
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, channel, payload)
	return err
}

type wakeup struct{ channel, payload string }

// wakeups collects wake-ups and sends them from one goroutine, which runs while there are any.
type wakeups struct {
	send func(ctx context.Context, channels, payloads []string) error

	mu      sync.Mutex
	pending map[wakeup]struct{}
	running bool
}

func (w *wakeups) add(n wakeup) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending == nil {
		w.pending = map[wakeup]struct{}{}
	}
	w.pending[n] = struct{}{}
	if !w.running {
		w.running = true
		go w.run()
	}
}

func (w *wakeups) run() {
	for {
		w.mu.Lock()
		if len(w.pending) == 0 {
			w.running = false
			w.mu.Unlock()
			return
		}
		var channels, payloads []string
		for n := range w.pending {
			channels, payloads = append(channels, n.channel), append(payloads, n.payload)
		}
		w.pending = nil
		w.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := w.send(ctx, channels, payloads); err != nil {
			slog.Debug("wake-up not sent: listeners find the work at their next poll", "component", "db", "error", err)
		}
		cancel()
	}
}

// notify sends wake-ups in one transaction of its own. Nothing needs its commit on disk.
func (d *DB) notify(ctx context.Context, channels, payloads []string) error {
	_, err := d.Pool.Exec(ctx, `SELECT set_config('synchronous_commit', 'off', true), pg_notify(c, p)
		FROM unnest($1::text[], $2::text[]) AS u(c, p)`, channels, payloads)
	return err
}
