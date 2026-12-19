package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/exports"
	"github.com/paymesh/paymesh/migrations"
)

func (b *batchTest) entries(query string) []map[string]any {
	b.t.Helper()
	var out []map[string]any
	for _, x := range b.call(200, "GET", "/v1/transfer_entries?"+query, "")["data"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return out
}

// totals returns the period's totals, by recipient:currency (or currency).
func (b *batchTest) totals(from, to time.Time, query string) map[string]map[string]any {
	b.t.Helper()
	out := map[string]map[string]any{}
	q := url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}}.Encode()
	for _, x := range b.call(200, "GET", "/v1/transfer_totals?"+q+query, "")["data"].([]any) {
		m := x.(map[string]any)
		out[m["id"].(string)] = m
	}
	return out
}

// ledgerAgrees checks the rule every statement rests on: entries add up to the transfers.
func (b *batchTest) ledgerAgrees() {
	b.t.Helper()
	if n := b.count(`SELECT count(*) FROM transfers t WHERE
		(CASE WHEN status IN ('processed','partially_reversed','reversed') THEN amount - amount_reversed ELSE 0 END)
		<> (SELECT coalesce(sum(e.amount), 0) FROM transfer_entries e WHERE e.transfer_id = t.id)`); n != 0 {
		b.t.Fatalf("%d transfers differ from their entries", n)
	}
}

// Each seller's statement: what reached them, what was taken back by a reversal, a refund or at the
// provider, in the period it happened, and never counted twice.
func TestTransferStatements(t *testing.T) {
	b := newBatchTest(t)
	start := time.Now().Add(-time.Minute)
	a, s := b.recipient("acc_sellerA"), b.recipient("acc_sellerB")
	fail, slow := b.recipient("acc_fail1"), b.recipient("acc_slow1")
	pay, order := b.pay(100000)
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":50000,"description":"Lamp"},{"recipient_id":%q,"amount":20000}]}`, a, s), 201)
	other, _ := b.pay(5000)
	b.transfers(other, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":1000},{"recipient_id":%q,"amount":2000}]}`, fail, slow), 201)
	ta, ts := got[0]["id"].(string), got[1]["id"].(string)
	b.inbound() // events about the same transfers add nothing

	l := b.entries("recipient_id=" + a)
	if len(l) != 1 || l[0]["type"] != "transfer" || l[0]["amount"] != float64(50000) || l[0]["order_id"] != order || l[0]["description"] != "Lamp" ||
		l[0]["transfer_id"] != ta || l[0]["payment_id"] != pay {
		t.Fatalf("entries %v", l)
	}
	if n := len(b.entries("")); n != 2 {
		t.Fatalf("%d entries: failed and pending transfers have none", n)
	}

	rv := b.call(201, "POST", "/v1/transfers/"+ta+"/reversals", `{"amount":10000}`)["id"]
	if l := b.entries("transfer_id=" + ta); len(l) != 2 || l[0]["type"] != "reversal" || l[0]["amount"] != float64(-10000) || l[0]["reversal_id"] != rv {
		t.Fatalf("after the reversal %v", l)
	}
	rf := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":50000,"speed":"instant","reverse_transfers":true}`)["id"]
	b.refundReversalNow(rf.(string))
	if l := b.entries("recipient_id=" + s); len(l) != 2 || l[0]["amount"] != float64(-10000) || l[0]["refund_id"] != rf {
		t.Fatalf("after the refund %v", l)
	}
	// Taken back in the provider's dashboard: PayMesh only reads a higher amount.
	tr, err := b.s.xfr.Registry.Get(b.ctx, b.sc, b.str(`SELECT connection_id FROM transfers WHERE id = $1`, ts))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := b.s.xfr.Apply(b.ctx, tr, sdk.Observation{Transfer: &sdk.TransferObservation{TransferID: ts, State: sdk.TransferPartiallyReversed,
			AmountReversed: 13000}}); err != nil {
			t.Fatal(err)
		}
	}
	if l := b.entries("recipient_id=" + s); len(l) != 3 || l[0]["amount"] != float64(-3000) || l[0]["reversal_id"] != nil {
		t.Fatalf("after a reversal at the provider %v", l)
	}
	b.ledgerAgrees()

	end := time.Now().Add(time.Minute)
	tot := b.totals(start, end, "")
	if x := tot[s+":INR"]; len(tot) != 2 || x["transferred"] != float64(20000) || x["reversed"] != float64(13000) || x["reversal_count"] != float64(2) ||
		x["net"] != float64(7000) || x["recipient_name"] != "Seller acc_sellerB" {
		t.Fatalf("totals %v", tot)
	}
	if x := b.totals(start, end, "&group_by=currency"); len(x) != 1 || x["INR"]["transferred"] != float64(70000) || x["INR"]["recipient_id"] != nil {
		t.Fatalf("totals by currency %v", x)
	}
	if x := b.totals(start, end, "&recipient_id="+a); len(x) != 1 {
		t.Fatalf("one recipient %v", x)
	}
	// Periods that follow each other count each entry once: from is included, to is not.
	at, err := time.Parse(time.RFC3339Nano, b.str(`SELECT to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM transfer_entries
		WHERE transfer_id = $1 AND type = 'transfer'`, ta))
	if err != nil {
		t.Fatal(err)
	}
	if x := b.totals(start, at, "&recipient_id="+a); len(x) != 0 {
		t.Fatalf("before the entry %v", x)
	}
	if x := b.totals(at, end, "&recipient_id="+a)[a+":INR"]; x["transferred"] != float64(50000) {
		t.Fatalf("from the entry %v", x)
	}

	// Pages.
	q := "from=" + url.QueryEscape(start.UTC().Format(time.RFC3339)) + "&to=" + url.QueryEscape(end.UTC().Format(time.RFC3339))
	for path, want := range map[string]int{"/v1/transfer_totals?" + q: 2, "/v1/transfer_entries?" + q: 6} {
		seen, cursor := map[any]bool{}, ""
		for {
			page := b.call(200, "GET", path+"&limit=1"+cursor, "")
			for _, x := range page["data"].([]any) {
				seen[x.(map[string]any)["id"]] = true
			}
			if page["has_more"] != true {
				break
			}
			cursor = "&starting_after=" + url.QueryEscape(page["next_cursor"].(string))
		}
		if len(seen) != want {
			t.Fatalf("%s: %d in pages, want %d", path, len(seen), want)
		}
	}
	for _, bad := range []string{"", "from=2026-01-01T00:00:00Z", "from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z", "from=2024-01-01T00:00:00Z&to=2026-01-01T00:00:00Z",
		q + "&group_by=day", q + "&currency=inr", q + "&recipient_id=xfr_1", q + "&starting_after=trcp_1"} {
		b.call(400, "GET", "/v1/transfer_totals?"+bad, "")
	}
	b.call(400, "GET", "/v1/transfer_entries?from=yesterday", "")
	b.call(400, "GET", "/v1/transfer_entries?starting_after=xfe_1", "")
	key := b.newKey("restricted", nil, auth.ScopeRefundsWrite)
	rc := &contractClient{t: t, h: b.h, key: key.Secret}
	rc.call(403, "GET", "/v1/transfer_entries", "")
	rc.call(403, "GET", "/v1/transfer_totals?"+q, "")

	// The same as files, for one recipient; scheduled reports take the same objects.
	for obj, want := range map[string]int64{"transfer_entries": 3, "transfers": 1} {
		e, err := b.s.exports.Create(b.ctx, b.sc, exports.CreateParams{Objects: []string{obj}, Format: "csv", From: start, To: end,
			Filters: exports.Filters{RecipientID: s}})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.s.exports.Build(b.ctx, b.sc, e.ID); err != nil {
			t.Fatal(err)
		}
		if e, err = b.s.exports.Get(b.ctx, b.sc, e.ID); err != nil || e.RowCount == nil || *e.RowCount != want {
			t.Fatalf("export of %s: %v %+v", obj, err, e)
		}
	}
}

// A reversal whose answer was lost and which a read of the transfer counted first: one entry, named after
// the reversal once it is found.
func TestTransferEntryOfALostReversal(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":30000}]}`, b.recipient("acc_seller")), 201)[0]["id"].(string)
	rv := b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":10000}`)["id"].(string)
	b.exec(`UPDATE transfer_entries SET reversal_id = NULL WHERE transfer_id = $1`, id)
	b.exec(`UPDATE transfer_reversals SET status = 'creating', provider_reversal_id = NULL, check_at = now() WHERE id = $1`, rv)
	b.xfrCheckNow()
	if l := b.entries("transfer_id=" + id); len(l) != 2 || l[0]["amount"] != float64(-10000) || l[0]["reversal_id"] != rv {
		t.Fatalf("entries %v", l)
	}
	b.ledgerAgrees()
}

// Upgrading: the transfers made before the ledger existed are entered at the time they happened.
func TestTransferEntriesBackfill(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	a := b.recipient("acc_seller")
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":30000},{"recipient_id":%q,"amount":20000},{"recipient_id":%q,"amount":500}]}`,
		a, a, b.recipient("acc_fail1")), 201)
	id, id2 := got[0]["id"].(string), got[1]["id"].(string)
	rv := b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":10000}`)["id"].(string)
	b.exec(`UPDATE transfers SET amount_reversed = 12000 WHERE id = $1`, id) // 2000 of it at the provider
	b.exec(`UPDATE transfers SET processed_at = '2026-03-05T10:00:00Z' WHERE id = $1`, id2)
	raw, err := migrations.FS.ReadFile("0054_transfer_entries.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `DROP TRIGGER trg_transfers_entries ON transfers; DROP FUNCTION pm_transfer_entries();
			DROP FUNCTION pm_transfer_entry_id(timestamptz); DROP TABLE transfer_entries;`+string(raw))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.ledgerAgrees()
	l := b.entries("transfer_id=" + id)
	if len(l) != 3 {
		t.Fatalf("entries %v", l)
	}
	if n := b.count(`SELECT count(*) FROM transfer_entries WHERE transfer_id = $1 AND (reversal_id = $2 AND amount = -10000 OR reversal_id IS NULL AND amount IN (30000, -2000))`, id, rv); n != 3 {
		t.Fatalf("%d of the entries expected: %v", n, l)
	}
	l = b.entries("transfer_id=" + id2)
	if len(l) != 1 || !strings.HasPrefix(l[0]["created_at"].(string), "2026-03-05T10:00:00") {
		t.Fatalf("entry of a past transfer %v", l)
	}
}
