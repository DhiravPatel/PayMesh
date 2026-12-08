package recon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// settlement.reported tells a merchant about each provider payout once, and again when its
// status changes (07 §7.2.4).
func TestSettlementReported(t *testing.T) {
	e := newEnv(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	run, err := e.s.CreateRun(e.ctx, e.sc, CreateParams{ConnectionID: e.conn, Source: "provider_api", PeriodStart: day, PeriodEnd: day})
	if err != nil {
		t.Fatal(err)
	}
	fee := int64(30)
	payout := func(id, source, status string) *Record {
		return &Record{Source: source, SourceKey: "payout:" + id, Kind: "payout", SettlementID: id, Amount: 770, Currency: "INR", StatusRaw: status,
			BankReference: "UTR1", SettledAt: &day}
	}
	item := func(id, kind string, amount int64) *Record {
		return &Record{Source: "provider_settlement", SourceKey: kind + id, Kind: kind, SettlementID: id, Amount: amount, Currency: "INR", Fee: &fee}
	}
	save := func(want int, recs ...*Record) {
		t.Helper()
		if err := e.s.saveRecords(e.ctx, run, recs, run.Checkpoint, true); err != nil {
			t.Fatal(err)
		}
		if n := e.count(`SELECT count(*) FROM outbox_events WHERE type = 'settlement.reported'`); n != want {
			t.Errorf("%d settlement.reported events, want %d", n, want)
		}
	}
	save(1, payout("s1", "provider_settlement", "processing"), item("s1", "payment", 1000), item("s1", "refund", 170), item("s2", "payment", 5))
	save(1, payout("s1", "provider_settlement", "processing"))
	save(2, payout("s1", "provider_settlement", "processed"))
	save(2, payout("s1", "settlement_file", "PAID OUT")) // the same payout in a file
	save(3, payout("s2", "settlement_file", "PAID OUT"))

	var ids []string
	var first SettlementObject
	if err := e.d.System(e.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(e.ctx, `SELECT object_id, payload FROM outbox_events WHERE type = 'settlement.reported' ORDER BY sequence`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			if ids = append(ids, id); len(ids) == 1 {
				if err := json.Unmarshal(raw, &first); err != nil {
					return err
				}
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if ids[0] != ids[1] || ids[0] == ids[2] {
		t.Errorf("settlement ids %v: one payout keeps its id", ids)
	}
	if first.Net != 770 || first.ItemCount != 2 || first.Gross == nil || *first.Gross != 1000 || *first.Refunds != 170 || *first.Fees != 60 ||
		first.Provider != "sandbox" || first.ProviderSettlementID != "s1" || first.UTR != "UTR1" {
		t.Errorf("settlement %+v", first)
	}
}
