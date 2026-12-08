package db

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type backgroundKey struct{}

// Background marks work nobody waits for, such as jobs. Its transactions together use at most
// Options.BackgroundConns connections, so a backlog cannot take the pool away from requests.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// overloadedAfter is the wait for a connection from which Overloaded reports true. A payment
// opens about ten transactions, each of which waits that long.
const overloadedAfter = 2 * time.Second

// gauge follows how long transactions wait for a connection.
type gauge struct {
	waiting  atomic.Int64
	lastWait atomic.Int64 // of the latest transaction that stopped waiting
	lastGot  atomic.Int64 // when that was, in Unix nanoseconds
}

func (g *gauge) overloaded(now time.Time) bool {
	return g.waiting.Load() > 0 &&
		(time.Duration(g.lastWait.Load()) >= overloadedAfter || now.UnixNano()-g.lastGot.Load() >= int64(overloadedAfter))
}

// start counts one waiting transaction; call the result when it stops waiting.
func (g *gauge) start(now time.Time) func(now time.Time) {
	if g.waiting.Add(1) == 1 {
		g.lastGot.Store(now.UnixNano()) // nobody waited until now
	}
	return func(end time.Time) {
		g.lastWait.Store(int64(end.Sub(now)))
		g.lastGot.Store(end.UnixNano())
		g.waiting.Add(-1)
	}
}

// Overloaded reports that transactions wait seconds for a connection. New requests should then be
// turned away at once, so that the ones already running can finish.
func (d *DB) Overloaded() bool { return d.wait.overloaded(time.Now()) }

// acquire takes a connection from the pool; release gives it back.
func (d *DB) acquire(ctx context.Context) (conn *pgxpool.Conn, release func(), err error) {
	free := func() {}
	if d.background != nil && ctx.Value(backgroundKey{}) != nil {
		select {
		case d.background <- struct{}{}:
			free = func() { <-d.background }
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	got := d.wait.start(time.Now())
	conn, err = d.Pool.Acquire(ctx)
	got(time.Now())
	if err != nil {
		free()
		return nil, nil, err
	}
	return conn, func() { conn.Release(); free() }, nil
}
