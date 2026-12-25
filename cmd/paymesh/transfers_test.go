package main

import (
	"fmt"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/transfers"
)

// recipient adds a recipient for a provider account id and returns its id.
func (b *batchTest) recipient(account string) string {
	b.t.Helper()
	return b.call(201, "POST", "/v1/transfer_recipients", fmt.Sprintf(`{"provider_account_id":%q,"name":"Seller %s"}`, account, account))["id"].(string)
}

func (b *batchTest) transfers(payment, body string, want int) []map[string]any {
	b.t.Helper()
	var out []map[string]any
	data, _ := b.call(want, "POST", "/v1/payments/"+payment+"/transfers", body)["data"].([]any)
	for _, x := range data {
		out = append(out, x.(map[string]any))
	}
	return out
}

func (b *batchTest) xfrCheckNow() {
	b.t.Helper()
	b.exec(`UPDATE transfers SET check_at = now() - interval '1 second' WHERE check_at IS NOT NULL`)
	b.exec(`UPDATE transfer_reversals SET check_at = now() - interval '1 second' WHERE check_at IS NOT NULL`)
	if err := b.s.xfr.Check(b.ctx); err != nil {
		b.t.Fatal(err)
	}
}

// A marketplace splits a payment between two sellers, holds one share, takes part of the other back,
// and can never transfer more than was captured.
func TestTransfersSplitAPayment(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	a, s := b.recipient("acc_sellerA"), b.recipient("acc_sellerB")
	b.call(409, "POST", "/v1/transfer_recipients", `{"provider_account_id":"acc_sellerA","name":"Again"}`)
	b.call(400, "POST", "/v1/transfer_recipients", `{"provider_account_id":"x","name":"Short"}`)
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":60000,"description":"Order 1"},
		{"recipient_id":%q,"amount":30000,"on_hold":true}]}`, a, s), 201)
	if len(got) != 2 || got[0]["status"] != "processed" || got[0]["amount"] != float64(60000) || got[1]["on_hold"] != true ||
		got[0]["payment_id"] != pay || got[0]["recipient_id"] != a {
		t.Fatalf("transfers %v", got)
	}
	ta, ts := got[0]["id"].(string), got[1]["id"].(string)
	b.inbound() // the provider's webhooks change nothing more
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'transfer.processed' AND object_id IN ($1, $2)`, ta, ts); n != 2 {
		t.Fatalf("%d processed events", n)
	}
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":20000}]}`, a), 400) // 10000 left
	if o := b.call(200, "POST", "/v1/transfers/"+ts+"/release", ""); o["on_hold"] != false {
		t.Fatalf("released %v", o)
	}
	rv := b.call(201, "POST", "/v1/transfers/"+ta+"/reversals", `{"amount":20000}`)
	if rv["status"] != "succeeded" || rv["amount"] != float64(20000) {
		t.Fatalf("reversal %v", rv)
	}
	if o := b.call(200, "GET", "/v1/transfers/"+ta, ""); o["status"] != "partially_reversed" || o["amount_reversed"] != float64(20000) {
		t.Fatalf("partly reversed %v", o)
	}
	b.call(400, "POST", "/v1/transfers/"+ta+"/reversals", `{"amount":50000}`)
	// What was reversed can be transferred again: 30000 is left now.
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":25000}]}`, s), 201)
	b.call(201, "POST", "/v1/transfers/"+ta+"/reversals", `{}`)
	if o := b.call(200, "GET", "/v1/transfers/"+ta, ""); o["status"] != "reversed" || o["amount_reversed"] != float64(60000) {
		t.Fatalf("reversed %v", o)
	}
	if l := b.call(200, "GET", "/v1/transfers/"+ta+"/reversals", "")["data"].([]any); len(l) != 2 {
		t.Fatalf("reversals %v", l)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'transfer.reversed' AND object_id = $1`, ta); n != 2 {
		t.Fatalf("%d reversed events", n)
	}
	if l := b.call(200, "GET", "/v1/transfers?payment_id="+pay, "")["data"].([]any); len(l) != 3 {
		t.Fatalf("list %v", l)
	}
	if n := b.count(`SELECT count(*) FROM audit_events WHERE action IN ('transfer.create','transfer.reverse','transfer.release','transfer_recipient.create')`); n != 7 {
		t.Fatalf("%d audit entries", n)
	}
	// A disabled recipient takes no transfer; a payment with a refund, or not captured, is not transferred.
	b.call(200, "PATCH", "/v1/transfer_recipients/"+s, `{"status":"disabled"}`)
	other, _ := b.pay(50000)
	b.transfers(other, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, s), 400)
	b.call(201, "POST", "/v1/refunds", fmt.Sprintf(`{"payment_id":%q,"amount":1000}`, other))
	b.transfers(other, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, a), 409)
	// A charged back payment is not sent on: the chargeback took the money back. Once won it is.
	// An early warning (an inquiry) takes no money and stops nothing.
	disputed, _ := b.pay(50000)
	b.exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status)
		SELECT 'dsp_01JDISPUTEDTRANSFER0000000', p.tenant_id, p.environment, p.id, a.id, a.connection_id, 'pd_xfr', 50000, 'INR', 'fraudulent', 'warning_needs_response'
		FROM payments p JOIN payment_attempts a ON a.id = p.current_attempt_id WHERE p.id = $1`, disputed)
	b.transfers(disputed, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, a), 201)
	for _, st := range []string{"needs_response", "lost"} {
		b.exec(`UPDATE disputes SET status = $1 WHERE id = 'dsp_01JDISPUTEDTRANSFER0000000'`, st)
		b.transfers(disputed, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, a), 409)
	}
	b.exec(`UPDATE disputes SET status = 'won' WHERE id = 'dsp_01JDISPUTEDTRANSFER0000000'`)
	b.transfers(disputed, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, a), 201)
	// A transfer plan of a payment with an open chargeback waits for the outcome instead of failing,
	// and is carried out once the merchant wins.
	planned := b.call(201, "POST", "/v1/payments", fmt.Sprintf(`{"amount":50000,"currency":"INR","order_id":"%s","payment_method":"card",
		"return_url":"https://shop.example/r","transfers":[{"recipient_id":%q,"amount":100}]}`, orderID(), a),
		"PayMesh-Sandbox-Scenario", "instant_success")["id"].(string)
	b.exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status)
		SELECT 'dsp_01JDISPUTEDPLAN00000000000', p.tenant_id, p.environment, p.id, a.id, a.connection_id, 'pd_plan', 50000, 'INR', 'fraudulent', 'needs_response'
		FROM payments p JOIN payment_attempts a ON a.id = p.current_attempt_id WHERE p.id = $1`, planned)
	if plan := b.planNow(planned); plan["status"] != "pending" {
		t.Fatalf("plan of a disputed payment %v", plan)
	}
	if n := b.count(`SELECT count(*) FROM payment_transfer_plans WHERE payment_id = $1 AND check_at > now() + interval '5 hours'`, planned); n != 1 {
		t.Fatal("the plan of a disputed payment is not postponed")
	}
	b.exec(`UPDATE disputes SET status = 'won' WHERE id = 'dsp_01JDISPUTEDPLAN00000000000'`)
	if plan := b.planNow(planned); plan["status"] != "done" {
		t.Fatalf("plan after the dispute was won %v", plan)
	}
}

// A transfer the provider refuses fails; a pending one is read until it is processed; a refused reversal
// fails and changes nothing.
func TestTransferFailedPendingAndRefusedReversal(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	fail, slow, poor := b.recipient("acc_fail1"), b.recipient("acc_slow1"), b.recipient("acc_poor1")
	got := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":1000},{"recipient_id":%q,"amount":2000},{"recipient_id":%q,"amount":3000}]}`,
		fail, slow, poor), 201)
	if got[0]["status"] != "failed" || got[0]["failure_code"] != "insufficient_funds" || got[1]["status"] != "pending" || got[2]["status"] != "processed" {
		t.Fatalf("transfers %v", got)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'transfer.failed' AND object_id = $1`, got[0]["id"]); n != 1 {
		t.Fatalf("%d failed events", n)
	}
	// A failed transfer does not count against the payment.
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":95000}]}`, poor), 201)
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+got[1]["id"].(string), ""); o["status"] != "processed" || o["processed_at"] == nil {
		t.Fatalf("pending transfer after the check %v", o)
	}
	rv := b.call(201, "POST", "/v1/transfers/"+got[2]["id"].(string)+"/reversals", `{}`)
	if rv["status"] != "failed" || rv["failure_message"] == nil {
		t.Fatalf("refused reversal %v", rv)
	}
	if o := b.call(200, "GET", "/v1/transfers/"+got[2]["id"].(string), ""); o["status"] != "processed" || o["amount_reversed"] != float64(0) {
		t.Fatalf("transfer after a refused reversal %v", o)
	}
}

// After a lost answer the transfer is found by its id at the provider; one the provider does not have is
// never sent again, and fails after a day.
func TestTransferLostAnswerIsNeverSentTwice(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":5000}]}`, r), 201)[0]["id"].(string)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, id)
	b.exec(`DELETE FROM outbox_events WHERE object_id = $1`, id)
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["status"] != "processed" {
		t.Fatalf("found transfer %v", o)
	}
	// Not at the provider: it stays creating and nothing is sent.
	id2 := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":5000}]}`, r), 201)[0]["id"].(string)
	b.exec(`DELETE FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id2)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, id2)
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id2, ""); o["status"] != "creating" {
		t.Fatalf("transfer missing at the provider %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id2); n != 0 {
		t.Fatalf("the transfer was sent again: %d", n)
	}
	b.exec(`UPDATE transfers SET created_at = now() - interval '25 hours' WHERE id = $1`, id2)
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id2, ""); o["status"] != "failed" || o["failure_code"] != "provider_unconfirmed" {
		t.Fatalf("unconfirmed transfer %v", o)
	}
}

// Two requests at the same moment cannot transfer more than was captured between them: they wait for
// the payment row, and the second sees the first's transfer.
func TestTransfersNeverExceedTheCapturedAmountUnderRace(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	release := b.hold(`SELECT 1 FROM payments WHERE id = $1 FOR UPDATE`, pay)
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			codes <- b.status("POST", "/v1/payments/"+pay+"/transfers", fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":60000}]}`, r))
		}()
	}
	b.waitLockWaiters(2)
	release()
	got := map[int]int{}
	for range 2 {
		got[<-codes]++
	}
	if got[201] != 1 || got[400] != 1 {
		t.Fatalf("answers %v", got)
	}
	if n := b.count(`SELECT coalesce(sum(amount), 0)::int FROM transfers WHERE payment_id = $1 AND status <> 'failed'`, pay); n != 60000 {
		t.Fatalf("%d transferred", n)
	}
}

// Recipients are destinations for money: payments:write may transfer to them, not add them.
func TestTransferPermissions(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	payer := b.newKey("restricted", nil, auth.ScopePaymentsWrite)
	c := &contractClient{t: t, h: b.h, key: payer.Secret}
	c.call(403, "POST", "/v1/transfer_recipients", `{"provider_account_id":"acc_other","name":"Other"}`)
	c.call(403, "PATCH", "/v1/transfer_recipients/"+r, `{"status":"disabled"}`)
	c.call(201, "POST", "/v1/payments/"+pay+"/transfers", fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, r))
	refunds := b.newKey("restricted", nil, auth.ScopeRefundsWrite)
	rc := &contractClient{t: t, h: b.h, key: refunds.Secret}
	rc.call(403, "POST", "/v1/payments/"+pay+"/transfers", fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":100}]}`, r))
	rc.call(403, "GET", "/v1/transfers", "")
	// A refund may take transfers back only for a key that could reverse them itself.
	rc.call(403, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":100,"reverse_transfers":true}`)
	rc.call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":100}`)
	both := b.newKey("restricted", nil, auth.ScopeRefundsWrite, auth.ScopePaymentsWrite)
	(&contractClient{t: t, h: b.h, key: both.Secret}).call(201, "POST", "/v1/payments/"+pay+"/refunds", `{"amount":100,"reverse_transfers":true}`)
}

// A transfer PayMesh gave up on is shown made by the provider later: the provider wins (the money moved),
// and it counts against the payment again.
func TestTransferSeenAfterGivingUp(t *testing.T) {
	b := newBatchTest(t)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":70000}]}`, r), 201)[0]["id"].(string)
	b.exec(`UPDATE transfers SET status = 'failed', failure_code = 'provider_unconfirmed', failure_message = 'x', provider_transfer_id = NULL WHERE id = $1`, id)
	// It may still turn up made, so its amount stays used meanwhile.
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":40000}]}`, r), 400)
	var connID string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT connection_id FROM transfers WHERE id = $1`, id).Scan(&connID)
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := b.s.reg.Get(b.ctx, b.sc, connID)
	if err != nil {
		t.Fatal(err)
	}
	obs := sdk.Observation{Kind: sdk.ObsTransfer, Transfer: &sdk.TransferObservation{ProviderTransferID: "sbx_trf_late", TransferID: id,
		State: sdk.TransferProcessed, Amount: sdk.Money{Amount: 70000, Currency: "INR"}}}
	if err := b.s.xfr.Apply(b.ctx, conn, obs); err != nil {
		t.Fatal(err)
	}
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["status"] != "processed" || o["failure_code"] != nil {
		t.Fatalf("late transfer %v", o)
	}
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":40000}]}`, r), 400)
	// A retry after a crash answers with the transfers of that request, in one list.
	two := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":1000},{"recipient_id":%q,"amount":2000}]}`, r, r), 201)
	resolve := b.s.xfr.Resolvers()["xfrl_"]
	got, final, err := resolve(b.ctx, b.sc, "xfrl_"+two[0]["id"].(string))
	if err != nil || !final {
		t.Fatalf("resume final=%v err=%v", final, err)
	}
	if l := got.(httpx.ListEnvelope).Data.([]*transfers.Object); len(l) != 2 || l[0].Amount+l[1].Amount != 3000 {
		t.Fatalf("resumed %v", l)
	}
}
