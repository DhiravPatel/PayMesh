package db_test

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// A migration may run longer than the statement timeout, and waits its turn for a busy table.
func TestMigrateLongStatementsAndBusyTables(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{URL: testdb.New(t).Pool.Config().ConnString(), MaxConns: 3, StatementTimeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Pool.Exec(ctx, `CREATE TABLE busy ()`); err != nil {
		t.Fatal(err)
	}
	defer db.SetMigrationLockTimeout(db.SetMigrationLockTimeout(100 * time.Millisecond))
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE busy`); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() { _ = tx.Rollback(ctx) })
	tries := 0
	applied, err := d.Migrate(ctx, fstest.MapFS{"9999_x.sql": {Data: []byte(`ALTER TABLE busy ADD COLUMN x int; SELECT pg_sleep(0.8);`)}},
		func(string, ...any) { tries++ })
	if err != nil || len(applied) != 1 || tries < 2 {
		t.Fatalf("applied %v after %d messages: %v", applied, tries, err)
	}
	var timeout string
	if err := d.Pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&timeout); err != nil || timeout != "500ms" {
		t.Fatalf("statement_timeout %q afterwards, %v", timeout, err)
	}
}
