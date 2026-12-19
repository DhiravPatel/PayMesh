package main

import (
	"fmt"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// review49Split pays 100000 and transfers 60000 to seller a and 30000 to seller s.
func (b *batchTest) review49Split(a, s string) (pay, ta, tb string) {
	b.t.Helper()
	pay, _ = b.pay(100000)
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":60000},{"recipient_id":%q,"amount":30000}]}`, a, s), 201)
	return pay, got[0]["id"].(string), got[1]["id"].(string)
}

// review49Observe applies a provider observation of a refund (a webhook).
func (b *batchTest) review49Sellers() (a, s string) {
	b.t.Helper()
	return b.recipient("acc_sellerA"), b.recipient("acc_sellerB")
}

func (b *batchTest) review49Observe(refund string, state sdk.RefundState) {
	b.t.Helper()
	conn, err := b.s.reg.Get(b.ctx, b.sc, b.str(`SELECT connection_id FROM refunds WHERE id = $1`, refund))
	if err != nil {
		b.t.Fatal(err)
	}
	if err := b.s.eng.ApplyObservation(b.ctx, conn, sdk.Observation{Kind: sdk.ObsRefund, RefundRef: &sdk.RefundRef{RefundID: refund},
		Refund: &sdk.RefundObservation{State: state, Source: sdk.SourceWebhook}}); err != nil {
		b.t.Fatal(err)
	}
}

// A refund with reverse_transfers took 30% of the payment; a refund without it took the other 70% and
// succeeded before the job came by for the first one. "Refunded in full" was read when the job ran, so the
// first refund took everything back from the sellers, 70% of it for a refund that never asked; had the job
// come a minute earlier, it would have taken 30%.
func TestReview49FullRefundIsCountedUpToTheRefund(t *testing.T) {
	b := newBatchTest(t)
	sa, sb := b.review49Sellers()
	pay, ta, tb := b.review49Split(sa, sb)
	r1 := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":30000,"reverse_transfers":true}`)["id"].(string)
	r2 := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":70000}`)["id"].(string)
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{r1, r2} { // the first one first
		if o := b.call(200, "POST", "/v1/refunds/"+r+"/sync", ""); o["status"] != "succeeded" {
			t.Fatalf("refund %v", o)
		}
	}
	if rr := b.refundReversalNow(r1); rr["status"] != "done" {
		t.Fatalf("reversal %v", rr)
	}
	if n, _ := b.reversed(ta); n != 18000 {
		t.Fatalf("seller A gave back %v of 60000 for a refund of 30%%", n)
	}
	if n, _ := b.reversed(tb); n != 9000 {
		t.Fatalf("seller B gave back %v of 30000 for a refund of 30%%", n)
	}

	// When every refund asked for it, the one that completes the payment's refunds takes back all that is left
	// (the rounding of the shares included).
	pay2, tc, td := b.review49Split(sa, sb)
	b.call(201, "POST", "/v1/payments/"+pay2+"/refunds", `{"amount":33333,"speed":"instant","reverse_transfers":true}`)
	r3 := b.call(201, "POST", "/v1/payments/"+pay2+"/refunds", `{"amount":66667,"speed":"instant","reverse_transfers":true}`)["id"].(string)
	if rr := b.refundReversalNow(r3); rr["status"] != "done" {
		t.Fatalf("reversal %v", rr)
	}
	for _, id := range []string{tc, td} {
		if _, st := b.reversed(id); st != "reversed" {
			t.Fatalf("transfer %s %s after the refund that completed the payment's refunds", id, st)
		}
	}
}

// A refund given up as unknown to the provider (failed, not_found_at_provider) ended its reversal skipped;
// the provider then reported it made, and the payment counts it refunded. Only pending rows were made due
// again, so the sellers kept their whole share of a refund that succeeded.
func TestReview49RefundFoundLaterTakesTransfersBack(t *testing.T) {
	b := newBatchTest(t)
	sa, sb := b.review49Sellers()
	pay, ta, tb := b.review49Split(sa, sb)
	r := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":50000,"reverse_transfers":true}`)["id"].(string)
	// The inquiry gave up: the provider did not know the refund (internal/payments inquireRefund).
	b.exec(`UPDATE payments SET amount_refund_pending = amount_refund_pending - 50000 WHERE id = $1`, pay)
	b.exec(`UPDATE refunds SET status = 'failed', failure_code = 'not_found_at_provider', completed_at = now(), next_status_check_at = NULL
		WHERE id = $1`, r)
	if rr := b.refundReversalNow(r); rr["status"] != "skipped" {
		t.Fatalf("reversal of the failed refund %v", rr)
	}
	b.review49Observe(r, sdk.RefundSucceeded)
	if o := b.call(200, "GET", "/v1/refunds/"+r, ""); o["status"] != "succeeded" {
		t.Fatalf("refund %v", o)
	}
	rr := b.refundReversalNow(r)
	if rr["status"] != "done" || len(rr["reversal_ids"].([]any)) != 2 || rr["failure_message"] != nil {
		t.Fatalf("reversal of the refund found later %v", rr)
	}
	if n, _ := b.reversed(ta); n != 30000 {
		t.Fatalf("seller A gave back %v", n)
	}
	if n, _ := b.reversed(tb); n != 15000 {
		t.Fatalf("seller B gave back %v", n)
	}
	// Once: the job finds nothing more to do.
	b.refundReversalNow(r)
	if n := b.count(`SELECT count(*) FROM transfer_reversals WHERE refund_id = $1`, r); n != 2 {
		t.Fatalf("%d reversals", n)
	}
}

// The refund's status was read before the transfers were locked: a refund reversed by the bank (succeeded,
// then failed) while the reversal waited for the locks still took the sellers' shares back.
func TestReview49RefundReversedMeanwhileTakesNothing(t *testing.T) {
	b := newBatchTest(t)
	sa, sb := b.review49Sellers()
	pay, ta, tb := b.review49Split(sa, sb)
	release := b.hold(`SELECT 1 FROM transfers WHERE payment_id = $1 FOR UPDATE`, pay)
	done := make(chan int, 1)
	go func() {
		done <- b.status("POST", "/v1/payments/"+pay+"/refunds", `{"amount":50000,"speed":"instant","reverse_transfers":true}`)
	}()
	b.waitLockWaiters(1) // the refund succeeded; its reversal waits for the transfers
	r := b.str(`SELECT id FROM refunds WHERE payment_id = $1`, pay)
	if st := b.str(`SELECT status FROM refunds WHERE id = $1`, r); st != "succeeded" {
		t.Fatalf("refund %s", st)
	}
	b.review49Observe(r, sdk.RefundFailed) // reversed by the bank
	release()
	if code := <-done; code != 201 {
		t.Fatalf("refund answered %d", code)
	}
	if n := b.count(`SELECT count(*) FROM transfer_reversals WHERE refund_id = $1`, r); n != 0 {
		t.Fatalf("%d reversals for a refund that was reversed", n)
	}
	if rr := b.refundReversalNow(r); rr["status"] != "skipped" {
		t.Fatalf("reversal %v", rr)
	}
	for _, id := range []string{ta, tb} {
		if n, _ := b.reversed(id); n != 0 {
			t.Fatalf("transfer %s gave back %v", id, n)
		}
	}
}

// Not a defect: the request's CarryOutRefundReversal and the job reverse a refund's transfers at the same
// moment; the transfers' locks and the pending → reversing step make the reversals once.
func TestReview49RefundReversalOnceUnderRace(t *testing.T) {
	b := newBatchTest(t)
	sa, sb := b.review49Sellers()
	pay, ta, tb := b.review49Split(sa, sb)
	release := b.hold(`SELECT 1 FROM transfers WHERE payment_id = $1 FOR UPDATE`, pay)
	done := make(chan int, 2)
	go func() {
		done <- b.status("POST", "/v1/payments/"+pay+"/refunds", `{"amount":50000,"speed":"instant","reverse_transfers":true}`)
	}()
	b.waitLockWaiters(1)
	r := b.str(`SELECT id FROM refunds WHERE payment_id = $1`, pay)
	go func() {
		b.s.xfr.CarryOutRefundReversal(b.ctx, b.sc, r) // as the job would
		done <- 0
	}()
	b.waitLockWaiters(2)
	release()
	<-done
	<-done
	if n := b.count(`SELECT count(*) FROM transfer_reversals WHERE refund_id = $1`, r); n != 2 {
		t.Fatalf("%d reversals", n)
	}
	if rr := b.refundReversalNow(r); rr["status"] != "done" {
		t.Fatalf("reversal %v", rr)
	}
	if n, _ := b.reversed(ta); n != 30000 {
		t.Fatalf("seller A gave back %v", n)
	}
	if n, _ := b.reversed(tb); n != 15000 {
		t.Fatalf("seller B gave back %v", n)
	}
}

// A final refund taking transfers back after refunds that did not: the recipient gives back its share of
// this refund only, not of the refunds the merchant paid alone.
func TestReview49FinalRefundTakesOnlyItsShare(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_sellerA")
	tid := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":60000}]}`, r), 201)[0]["id"].(string)
	b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":70000,"speed":"instant"}`)
	last := b.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":30000,"speed":"instant","reverse_transfers":true}`)["id"].(string)
	if rr := b.refundReversalNow(last); rr["status"] != "done" {
		t.Fatalf("reversal %v", rr)
	}
	if n, _ := b.reversed(tid); n != 18000 {
		t.Fatalf("seller gave back %v of 60000 for a refund of 30%%", n)
	}
}
