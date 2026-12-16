package main

import (
	"fmt"
	"testing"
)

// A reversal whose answer was lost, and that a read of the transfer at the provider (here the answer to
// a hold) counted already, is counted once when the job finds it: counting it twice would show more taken
// back than was and free captured money for transfers that was never taken back.
func TestReview46ReversalCountedOnceAfterAProviderRead(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100000}]}`, r), 201)[0]["id"].(string)
	rv := b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":30000}`)["id"].(string)
	// The answer of the reversal was lost: it is creating, and the transfer shows nothing taken back.
	b.exec(`UPDATE transfer_reversals SET status = 'creating', provider_reversal_id = NULL, check_at = now() WHERE id = $1`, rv)
	b.exec(`UPDATE transfers SET status = 'processed', amount_reversed = 0 WHERE id = $1`, id)
	b.exec(`DELETE FROM outbox_events WHERE object_id = $1 AND type = 'transfer.reversed'`, id)
	// The answer to a hold carries the provider's amount_reversed, which includes the reversal.
	if o := b.call(200, "POST", "/v1/transfers/"+id+"/hold", ""); o["amount_reversed"] != float64(30000) || o["status"] != "partially_reversed" {
		t.Fatalf("held %v", o)
	}
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["amount_reversed"] != float64(30000) || o["status"] != "partially_reversed" {
		t.Fatalf("after the reversal was found %v", o)
	}
	if n := b.count(`SELECT count(*) FROM transfer_reversals WHERE id = $1 AND status = 'succeeded'`, rv); n != 1 {
		t.Fatalf("reversal not recorded: %d", n)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'transfer.reversed' AND object_id = $1`, id); n != 1 {
		t.Fatalf("%d reversed events", n)
	}
	// 30000 came back, so 30000 can be transferred again, not 60000.
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":40000}]}`, r), 400)
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":30000}]}`, r), 201)
	// And 70000 is left to reverse.
	b.call(400, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":70001}`)
}

// A held transfer that was partly reversed still has money with the recipient, held from settlement: it
// can be released (it answered 409 for ever).
func TestReview46PartlyReversedTransferCanBeReleased(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":50000,"on_hold":true}]}`, r), 201)[0]["id"].(string)
	b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":10000}`)
	if o := b.call(200, "POST", "/v1/transfers/"+id+"/release", ""); o["on_hold"] != false || o["status"] != "partially_reversed" ||
		o["amount_reversed"] != float64(10000) {
		t.Fatalf("released %v", o)
	}
	b.call(200, "POST", "/v1/transfers/"+id+"/hold", "")
	// A fully reversed transfer has nothing left to hold.
	b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{}`)
	b.call(409, "POST", "/v1/transfers/"+id+"/release", "")
}
