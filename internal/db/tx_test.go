package db_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestLater(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `CREATE TABLE later_test (n int PRIMARY KEY)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO later_test VALUES ($1)`
	stored := func() []int32 {
		t.Helper()
		rows, err := d.Pool.Query(ctx, `SELECT n FROM later_test ORDER BY n`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	later := func(tx db.Tx, n any) {
		t.Helper()
		if err := db.Later(ctx, tx, insert, n); err != nil {
			t.Error(err)
		}
	}
	count := func(tx db.Tx) (n int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM later_test`).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}

	// Every kind of statement sees the writes queued before it, and the commit includes the last.
	if err := d.System(ctx, func(tx db.Tx) error {
		later(tx, 1)
		later(tx, 2)
		if n := count(tx); n != 2 {
			t.Errorf("a query saw %d of 2 queued writes", n)
		}
		later(tx, 3)
		tag, err := tx.Exec(ctx, `UPDATE later_test SET n = n + 10`)
		if err != nil || tag.RowsAffected() != 3 {
			t.Errorf("%d rows updated (%v), want 3", tag.RowsAffected(), err)
		}
		later(tx, 4)
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		later(sp, 5)
		if err := sp.Rollback(ctx); err != nil {
			return err
		}
		later(tx, 6)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []int32{4, 6, 11, 12, 13}
	if got := stored(); !slices.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}

	// A rollback drops them.
	stop := errors.New("stop")
	if err := d.System(ctx, func(tx db.Tx) error { later(tx, 20); return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	// A failed write fails the commit, also when a statement in between hid the error: with a
	// conflict, which aborts the transaction, and with a value that never reaches the server.
	for _, bad := range []any{4, "not a number"} {
		if err := d.System(ctx, func(tx db.Tx) error { later(tx, 21); later(tx, bad); return nil }); err == nil {
			t.Errorf("%v: committed without the queued write", bad)
		}
		for name, statement := range map[string]func(tx db.Tx) error{
			"exec":  func(tx db.Tx) error { _, err := tx.Exec(ctx, insert, 22); return err },
			"query": func(tx db.Tx) error { var n int; return tx.QueryRow(ctx, `SELECT 1`).Scan(&n) },
			"batch": func(tx db.Tx) error { b := &pgx.Batch{}; b.Queue(insert, 23); return tx.SendBatch(ctx, b).Close() },
		} {
			if err := d.System(ctx, func(tx db.Tx) error {
				later(tx, bad)
				if statement(tx) == nil {
					t.Errorf("%s with %v: no error", name, bad)
				}
				return nil
			}); err == nil {
				t.Errorf("%s with %v: committed without the queued write", name, bad)
			}
		}
	}
	if got := stored(); !slices.Equal(got, want) {
		t.Fatalf("stored %v after failed transactions, want %v", got, want)
	}
}

// The first statement carries BEGIN and the scope; its results and errors are those of a
// statement sent by itself, and the connection goes back to the pool ready for use.
func TestFirstStatement(t *testing.T) {
	base, ctx := testdb.New(t), context.Background()
	d, err := db.Open(ctx, db.Options{URL: base.Pool.Config().ConnString(), MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const numbers = `SELECT n, current_setting('app.tenant_id') FROM generate_series(1, $1::int) n`
	sc := db.Scope{TenantID: "ten_o'brien", Environment: "test"}
	collect := func(rows pgx.Rows, err error) (int, error) {
		if err != nil {
			return 0, err
		}
		n, tenant, count := 0, "", 0
		_, err = pgx.ForEachRow(rows, []any{&n, &tenant}, func() error {
			if tenant != sc.TenantID {
				t.Errorf("scope %q", tenant)
			}
			count++
			return nil
		})
		return count, err
	}
	stop := errors.New("stop")
	for name, c := range map[string]struct {
		fn   func(tx db.Tx) error
		want error
	}{
		"nothing": {fn: func(db.Tx) error { return nil }},
		"rows": {fn: func(tx db.Tx) error {
			n, err := collect(tx.Query(ctx, numbers, 3))
			if n != 3 {
				t.Errorf("%d rows, want 3", n)
			}
			return err
		}},
		"rows read to the end, then another statement": {fn: func(tx db.Tx) error {
			rows, err := tx.Query(ctx, numbers, 2)
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			_, err = tx.Exec(ctx, `SELECT $1::int`, 1)
			return err
		}},
		"rows left open by an error": {fn: func(tx db.Tx) error {
			rows, err := tx.Query(ctx, numbers, 1000)
			if err != nil {
				return err
			}
			rows.Next()
			return stop
		}, want: stop},
		"rows that do not scan": {fn: func(tx db.Tx) error {
			rows, err := tx.Query(ctx, numbers, 3)
			if err != nil {
				return err
			}
			rows.Next()
			var n, tenant int
			if rows.Scan(&n, &tenant) == nil {
				t.Error("text scanned into a number")
			}
			return collect1(tx.Query(ctx, `SELECT 1 WHERE $1`, true))
		}},
		"no row": {fn: func(tx db.Tx) error {
			var n int
			return tx.QueryRow(ctx, `SELECT 1 WHERE $1`, false).Scan(&n)
		}, want: pgx.ErrNoRows},
		"query mode": {fn: func(tx db.Tx) error {
			n, err := collect(tx.Query(ctx, numbers, pgx.QueryExecModeCacheDescribe, 4))
			if n != 4 {
				t.Errorf("%d rows, want 4", n)
			}
			return err
		}},
		"several statements": {fn: func(tx db.Tx) error { _, err := tx.Exec(ctx, `SELECT 1; SELECT 2`); return err }},
	} {
		if err := d.Tenant(ctx, sc, c.fn); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		var scope string
		if err := d.Pool.QueryRow(ctx, `SELECT coalesce(current_setting('app.tenant_id', true), '')`).Scan(&scope); err != nil || scope != "" {
			t.Errorf("%s: the connection came back with scope %q, %v", name, scope, err)
		}
	}

	// The server's error is reported, not the one of the batch around it.
	err = d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, `SELECT 1 / $1::int`, 0); return err })
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "22012" {
		t.Errorf("division by zero: %v", err)
	}
	err = d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, `SELECT missing + $1::int`, 0); return err })
	if !errors.As(err, &pg) || pg.Code != "42703" {
		t.Errorf("missing column: %v", err)
	}
	if err := d.TenantRead(ctx, sc, func(tx db.Tx) error {
		return db.Later(ctx, tx, `CREATE TABLE read_only_test (n int)`)
	}); !errors.As(err, &pg) || pg.Code != "25006" {
		t.Errorf("write in a read-only transaction: %v", err)
	}
	// An aborted transaction does not commit silently.
	if err := d.System(ctx, func(tx db.Tx) error { _, _ = tx.Exec(ctx, `SELECT 1 / $1::int`, 0); return nil }); !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Errorf("aborted transaction: %v", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = d.System(ctx, func(tx db.Tx) error {
			_, _ = tx.Query(ctx, numbers, 5) //nolint:sqlclosecheck // left open on purpose
			panic("callback")
		})
	}()
	if err := d.Ping(ctx); err != nil {
		t.Errorf("after a panic: %v", err)
	}
}

func collect1(rows pgx.Rows, err error) error {
	if err != nil {
		return err
	}
	_, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
	return err
}
