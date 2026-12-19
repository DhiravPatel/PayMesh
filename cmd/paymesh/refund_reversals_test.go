package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/ids"
)

// refundReversalNow runs the transfers job for a refund's reversal and returns it.
func (b *batchTest) refundReversalNow(refund string) map[string]any {
	b.t.Helper()
	b.exec(`UPDATE refund_transfer_reversals SET check_at = now() - interval '1 second' WHERE refund_id = $1 AND check_at IS NOT NULL`, refund)
	b.xfrCheckNow()
	return b.call(200, "GET", "/v1/refunds/"+refund+"/transfer_reversal", "")
}

func (b *batchTest) reversed(transfer string) (float64, string) {
	b.t.Helper()
	o := b.call(200, "GET", "/v1/transfers/"+transfer, "")
	return o["amount_reversed"].(float64), o["status"].(string)
}

// A marketplace refunds a split payment: each seller gives back their share of the refund once it has
// succeeded, all that is left when the payment is refunded in full; a refund that fails takes nothing.
func TestRefundTakesTransfersBack(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	a, s := b.recipient("acc_sellerA"), b.recipient("acc_sellerB")
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":60000},{"recipient_id":%q,"amount":30000}]}`, a, s), 201)
	ta, tb := got[0]["id"].(string), got[1]["id"].(string)

	// Half the payment, at once: each seller gives back half of their transfer.
	r1 := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":50000,"speed":"instant","reverse_transfers":true}`)
	if r1["status"] != "succeeded" {
		t.Fatalf("refund %v", r1)
	}
	rr := b.call(200, "GET", "/v1/refunds/"+r1["id"].(string)+"/transfer_reversal", "")
	if rr["status"] != "done" || len(rr["reversal_ids"].([]any)) != 2 || rr["payment_id"] != pay {
		t.Fatalf("reversal %v", rr)
	}
	if n, st := b.reversed(ta); n != 30000 || st != "partially_reversed" {
		t.Fatalf("seller A %v %s", n, st)
	}
	if n, _ := b.reversed(tb); n != 15000 {
		t.Fatalf("seller B %v", n)
	}
	rv := b.call(200, "GET", "/v1/transfers/"+ta+"/reversals", "")["data"].([]any)[0].(map[string]any)
	if rv["refund_id"] != r1["id"] {
		t.Fatalf("reversal does not name its refund %v", rv)
	}

	// A refund still in progress: nothing is taken back until it succeeds.
	r2 := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":20000,"reverse_transfers":true}`)["id"].(string)
	if rr := b.refundReversalNow(r2); rr["status"] != "pending" {
		t.Fatalf("before the refund succeeded %v", rr)
	}
	if n, _ := b.reversed(ta); n != 30000 {
		t.Fatalf("taken back before the refund succeeded: %v", n)
	}
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, time.Minute); err != nil {
		t.Fatal(err)
	}
	if o := b.call(200, "POST", "/v1/refunds/"+r2+"/sync", ""); o["status"] != "succeeded" {
		t.Fatalf("refund %v", o)
	}
	if rr := b.refundReversalNow(r2); rr["status"] != "done" {
		t.Fatalf("after the refund succeeded %v", rr)
	}
	if n, _ := b.reversed(ta); n != 42000 {
		t.Fatalf("seller A %v", n)
	}
	if n, _ := b.reversed(tb); n != 21000 {
		t.Fatalf("seller B %v", n)
	}

	// A refund that fails takes nothing back (sandbox: an amount ending in 01 fails).
	r3 := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":10001,"speed":"instant","reverse_transfers":true}`)["id"].(string)
	if rr := b.refundReversalNow(r3); rr["status"] != "skipped" || len(rr["reversal_ids"].([]any)) != 0 {
		t.Fatalf("failed refund %v", rr)
	}

	// The rest of the payment: everything left of the transfers comes back.
	r4 := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":30000,"speed":"instant","reverse_transfers":true}`)["id"].(string)
	if rr := b.refundReversalNow(r4); rr["status"] != "done" {
		t.Fatalf("full refund %v", rr)
	}
	for _, id := range []string{ta, tb} {
		if _, st := b.reversed(id); st != "reversed" {
			t.Fatalf("transfer %s %s after the full refund", id, st)
		}
	}
	// Counted once each, whatever the job does next.
	if n := b.count(`SELECT count(*) FROM transfer_reversals WHERE transfer_id IN ($1, $2)`, ta, tb); n != 6 {
		t.Fatalf("%d reversals", n)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'reversal' AND reference IN (SELECT id FROM transfer_reversals WHERE transfer_id IN ($1, $2))`, ta, tb); n != 6 {
		t.Fatalf("%d reversals at the provider", n)
	}

	// Without transfers to take back the refund is refused, and nothing is refunded.
	plain, _ := b.pay(5000)
	e := b.call(400, "POST", "/v1/payments/"+plain+"/refunds", `{"amount":1000,"reverse_transfers":true}`)
	if e["error"].(map[string]any)["param"] != "reverse_transfers" {
		t.Fatalf("answer %v", e)
	}
	if n := b.count(`SELECT count(*) FROM refunds WHERE payment_id = $1`, plain); n != 0 {
		t.Fatalf("%d refunds stored", n)
	}
	b.call(404, "GET", "/v1/refunds/"+ids.New(ids.Refund)+"/transfer_reversal", "")
}

// A seller whose balance cannot cover their share: the refund stands, the reversal fails and says so.
func TestRefundReversalFailureIsReported(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	poor := b.recipient("acc_poor1")
	tid := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":40000}]}`, poor), 201)[0]["id"].(string)
	r := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":100000,"speed":"instant","reverse_transfers":true}`)
	if r["status"] != "succeeded" {
		t.Fatalf("refund %v", r)
	}
	rr := b.call(200, "GET", "/v1/refunds/"+r["id"].(string)+"/transfer_reversal", "")
	if rr["status"] != "failed" || rr["failure_message"] == nil {
		t.Fatalf("reversal %v", rr)
	}
	if n, _ := b.reversed(tid); n != 0 {
		t.Fatalf("reversed %v", n)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'refund_transfer_reversal.failed' AND object_id = $1`, r["id"]); n != 1 {
		t.Fatalf("%d failure events", n)
	}
}
