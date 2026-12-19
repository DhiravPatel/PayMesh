package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/migrations"
)

// review50Transfer sends amount of a new payment to a seller.
func (b *batchTest) review50Transfer(amount int64) string {
	b.t.Helper()
	pay, _ := b.pay(100000)
	var r string
	if b.count(`SELECT count(*) FROM transfer_recipients`) == 0 {
		r = b.recipient("acc_seller")
	} else {
		r = b.str(`SELECT id FROM transfer_recipients LIMIT 1`)
	}
	return b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":%d}]}`, r, amount), 201)[0]["id"].(string)
}

// review50Seen is an event in which the provider says how much of a transfer was taken back in all.
func (b *batchTest) review50Seen(id string, reversed int64) {
	b.t.Helper()
	conn, err := b.s.xfr.Registry.Get(b.ctx, b.sc, b.str(`SELECT connection_id FROM transfers WHERE id = $1`, id))
	if err != nil {
		b.t.Fatal(err)
	}
	if err := b.s.xfr.Apply(b.ctx, conn, sdk.Observation{Transfer: &sdk.TransferObservation{TransferID: id, State: sdk.TransferPartiallyReversed,
		AmountReversed: reversed}}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *batchTest) review50Reverse(id string, amount int64) string {
	b.t.Helper()
	return b.call(201, "POST", "/v1/transfers/"+id+"/reversals", fmt.Sprintf(`{"amount":%d}`, amount))["id"].(string)
}

// review50TakenBack is what the ledger says one reversal took back ("" for the provider's dashboard).
func (b *batchTest) review50TakenBack(id, reversal string) int {
	b.t.Helper()
	b.ledgerAgrees()
	return b.count(`SELECT coalesce(-sum(amount), 0) FROM transfer_entries WHERE transfer_id = $1 AND type = 'reversal'
		AND coalesce(reversal_id, '') = $2`, id, reversal)
}

func (b *batchTest) review50Want(id string, want map[string]int) {
	b.t.Helper()
	for rv, n := range want {
		if got := b.review50TakenBack(id, rv); got != n {
			b.t.Fatalf("reversal %q took back %d in the ledger, want %d: %v", rv, got, n, b.entries("transfer_id="+id))
		}
	}
}

// After 3000 taken back in the provider's dashboard, a PayMesh reversal of 10000 only raised
// amount_reversed by 7000 until the provider's total was read. Its entries had other amounts than the
// reversal, so none was ever named after it: the statement showed it (and its refund) as made in the dashboard.
func TestReview50ReversalAfterOneAtTheProvider(t *testing.T) {
	b := newBatchTest(t)
	id := b.review50Transfer(30000)
	b.review50Seen(id, 3000)
	rv := b.review50Reverse(id, 10000)
	b.review50Want(id, map[string]int{"": 3000, rv: 7000})
	b.review50Seen(id, 13000)
	b.review50Want(id, map[string]int{"": 3000, rv: 10000})
	// Three entries, two reversals.
	for _, x := range b.totals(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "") {
		if x["reversed"] != float64(13000) || x["reversal_count"] != float64(2) {
			b.t.Fatalf("totals %v", x)
		}
	}
	b.review50Seen(id, 15000) // another one in the dashboard
	b.review50Want(id, map[string]int{"": 5000, rv: 10000})
}

// An entry of last month's reversal in the dashboard was named after a PayMesh reversal of the same amount
// made today, and today's entry after none.
func TestReview50OldEntryIsNotNamedAfterANewReversal(t *testing.T) {
	b := newBatchTest(t)
	id := b.review50Transfer(30000)
	b.review50Seen(id, 10000)
	b.exec(`UPDATE transfer_entries SET created_at = created_at - interval '30 days' WHERE transfer_id = $1`, id)
	rv := b.review50Reverse(id, 10000)
	b.review50Want(id, map[string]int{"": 10000, rv: 0}) // amount_reversed does not show it yet
	b.review50Seen(id, 20000)
	b.review50Want(id, map[string]int{"": 10000, rv: 10000})
	if n := b.count(`SELECT count(*) FROM transfer_entries WHERE reversal_id = $1 AND created_at > now() - interval '1 day'`, rv); n != 1 {
		t.Fatalf("the reversal's entry is not today's")
	}
}

// Two reversals whose answers were lost, both counted by one read of the transfer (with 2000 of the
// dashboard): one entry of 17000 that no reversal could be matched to.
func TestReview50LostReversalsReadTogether(t *testing.T) {
	b := newBatchTest(t)
	id := b.review50Transfer(30000)
	r1, r2 := b.review50Reverse(id, 10000), b.review50Reverse(id, 5000)
	b.exec(`DELETE FROM transfer_entries WHERE transfer_id = $1 AND type = 'reversal'`, id)
	b.exec(`UPDATE transfer_reversals SET status = 'creating', provider_reversal_id = NULL, check_at = now() WHERE transfer_id = $1`, id)
	b.exec(`UPDATE transfers SET status = 'processed', amount_reversed = 0 WHERE id = $1`, id)
	b.review50Seen(id, 17000)
	b.review50Want(id, map[string]int{"": 17000})
	b.xfrCheckNow()
	b.review50Want(id, map[string]int{"": 2000, r1: 10000, r2: 5000})
}

// During a rolling upgrade the previous version records reversals too, and knows nothing of entries.
func TestReview50ReversalByThePreviousVersionIsNamed(t *testing.T) {
	b := newBatchTest(t)
	id := b.review50Transfer(30000)
	rv := "xfrv_01KCV0000000000000000000AB"
	b.exec(`INSERT INTO transfer_reversals (id, tenant_id, environment, transfer_id, amount) SELECT $2, tenant_id, environment, id, 10000
		FROM transfers WHERE id = $1`, id, rv)
	if err := b.d.Tenant(b.ctx, b.sc, func(tx db.Tx) error {
		if _, err := tx.Exec(b.ctx, `UPDATE transfer_reversals SET status = 'succeeded' WHERE id = $1 AND tenant_id = $2`, rv, b.sc.TenantID); err != nil {
			return err
		}
		_, err := tx.Exec(b.ctx, `UPDATE transfers SET status = 'partially_reversed', amount_reversed = 10000 WHERE id = $1 AND tenant_id = $2`,
			id, b.sc.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.review50Want(id, map[string]int{"": 0, rv: 10000})
}

// A reversal being recorded (its row, then its transfer) while the migration runs: the migration locked
// transfers and then, for a foreign key, transfer_reversals. That is a deadlock, which Migrate does not try
// again: the upgrade failed.
func TestReview50MigrationDuringAReversal(t *testing.T) {
	b := newBatchTest(t)
	id := b.review50Transfer(30000)
	rv := b.review50Reverse(id, 10000)
	b.exec(`DROP TRIGGER trg_transfers_entries ON transfers; DROP FUNCTION pm_transfer_entries(); DROP FUNCTION pm_transfer_entry_id(timestamptz);
		DROP TABLE transfer_entries; DELETE FROM schema_migrations WHERE version LIKE '0054%'`)
	b.exec(`UPDATE transfer_reversals SET status = 'creating' WHERE id = $1`, rv)
	b.exec(`UPDATE transfers SET status = 'processed', amount_reversed = 0 WHERE id = $1`, id)

	tx, err := b.d.Pool.BeginTx(b.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(b.ctx) }()
	if _, err := tx.Exec(b.ctx, `SELECT set_config('app.bypass_rls', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(b.ctx, `UPDATE transfer_reversals SET status = 'succeeded' WHERE id = $1`, rv); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	go func() {
		_, err := b.d.Migrate(b.ctx, migrations.FS, nil)
		migrated <- err
	}()
	var merr error
	select { // done, or waiting for the reversal
	case merr = <-migrated:
		migrated <- merr
	case <-time.After(500 * time.Millisecond):
	}
	_, uerr := tx.Exec(b.ctx, `UPDATE transfers SET status = 'partially_reversed', amount_reversed = 10000 WHERE id = $1`, id)
	if uerr == nil {
		uerr = tx.Commit(b.ctx)
	}
	if merr = <-migrated; merr != nil || uerr != nil {
		t.Fatalf("migration: %v; reversal: %v", merr, uerr)
	}
	b.review50Want(id, map[string]int{"": 0, rv: 10000})
}

// Not a defect: entries of the same millisecond (and the same created_at) are each exported and listed once.
func TestReview50PagesOfEntriesOfOneMoment(t *testing.T) {
	b := newBatchTest(t)
	id := b.review50Transfer(30000)
	b.exec(`INSERT INTO transfers (id, tenant_id, environment, payment_id, recipient_id, connection_id, amount, currency, status, processed_at)
		SELECT 'xfr_01KCV00000' || lpad(i::text, 16, '0'), tenant_id, environment, payment_id, recipient_id, connection_id, 1, currency, 'processed', now()
		FROM transfers, generate_series(1, 50) i WHERE id = $1`, id)
	b.exec(`UPDATE transfer_entries SET created_at = date_trunc('milliseconds', created_at)`)
	seen, cursor := map[any]bool{}, ""
	for range 60 {
		page := b.call(200, "GET", "/v1/transfer_entries?limit=3"+cursor, "")
		for _, x := range page["data"].([]any) {
			if k := x.(map[string]any)["id"]; seen[k] {
				t.Fatalf("%v twice", k)
			} else {
				seen[k] = true
			}
		}
		if page["has_more"] != true {
			break
		}
		cursor = "&starting_after=" + url.QueryEscape(page["next_cursor"].(string))
	}
	if len(seen) != 51 {
		t.Fatalf("%d entries listed", len(seen))
	}
	b.s.exports.PageSize = 3
	from := time.Now().Add(-time.Hour)
	e, err := b.s.exports.Create(b.ctx, b.sc, exports.CreateParams{Objects: []string{"transfer_entries"}, Format: "csv", From: from, To: time.Now().Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.s.exports.Build(b.ctx, b.sc, e.ID); err != nil {
		t.Fatal(err)
	}
	if e, err = b.s.exports.Get(b.ctx, b.sc, e.ID); err != nil || e.RowCount == nil || *e.RowCount != 51 {
		t.Fatalf("exported %+v, %v", e, err)
	}
	// The other environment sees none of it.
	if err := b.d.Tenant(b.ctx, db.Scope{TenantID: b.sc.TenantID, Environment: "live"}, func(tx db.Tx) error {
		var n int
		if err := tx.QueryRow(b.ctx, `SELECT count(*) FROM transfer_entries WHERE tenant_id = $1`, b.sc.TenantID).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("%d entries of the test environment read in live", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(b.str(`SELECT string_agg(DISTINCT environment, ',') FROM transfer_entries`)) != "test" {
		t.Fatal("environment of the entries")
	}
}
