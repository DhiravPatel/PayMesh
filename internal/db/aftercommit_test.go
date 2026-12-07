package db_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestAfterCommit(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	var got []string
	note := func(tx db.Tx, s string) { db.AfterCommit(tx, func() { got = append(got, s) }) }
	check := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: ran %v, want %v", what, got, want)
		}
		got = nil
	}

	// A serialization failure runs the callback again: only the attempt that committed counts.
	attempts := 0
	if err := d.System(ctx, func(tx db.Tx) error {
		note(tx, "a")
		db.AfterCommit(tx, func() { panic("a broken hook must not fail the operation") })
		note(tx, "b")
		if attempts++; attempts == 1 {
			return &pgconn.PgError{Code: "40001"}
		}
		if len(got) != 0 {
			t.Error("ran before the commit")
		}
		return nil
	}); err != nil || attempts != 2 {
		t.Fatal(attempts, err)
	}
	check("retried transaction", "a", "b")

	boom := errors.New("boom")
	if err := d.System(ctx, func(tx db.Tx) error { note(tx, "a"); return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	check("failed callback")

	// COMMIT itself fails: a deferred constraint is checked there.
	if err := d.System(ctx, func(tx db.Tx) error {
		note(tx, "a")
		_, err := tx.Exec(ctx, `CREATE TEMP TABLE once (n int UNIQUE DEFERRABLE INITIALLY DEFERRED) ON COMMIT DROP; INSERT INTO once VALUES (1), (1)`)
		return err
	}); !db.IsUniqueViolation(err) {
		t.Fatalf("commit: %v", err)
	}
	check("failed commit")
}
