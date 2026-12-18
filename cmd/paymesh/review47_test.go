package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// Fixed amounts so large that their sum wraps around int64 were taken as fitting in the payment: a split
// plan (and POST /v1/payments/{id}/transfers) then made transfers far above the captured amount.
func TestReview47TransfersCannotOverflowTheCapturedAmount(t *testing.T) {
	b := newBatchTest(t)
	a, s := b.recipient("acc_sellerA"), b.recipient("acc_sellerB")
	const half = int64(1) << 62 // two of them add up to 2^63, which wraps to a negative sum
	b.call(400, "POST", "/v1/payments", fmt.Sprintf(`{"amount":100000,"currency":"INR","order_id":%q,"payment_method":"card",
		"return_url":"https://shop.example/r","transfers":[{"recipient_id":%q,"amount":%d},{"recipient_id":%q,"amount":%d}]}`,
		orderID(), a, half, s, half), "PayMesh-Sandbox-Scenario", "instant_success")
	pay, _ := b.pay(100000)
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":%d},{"recipient_id":%q,"amount":%d}]}`, a, half, s, half), 400)
	if n := b.count(`SELECT count(*) FROM transfers WHERE recipient_id IN ($1, $2)`, a, s); n != 0 {
		t.Fatalf("%d transfers", n)
	}
}

// A checkout session with a split plan offered the methods of every connection, though its payment is
// captured at the recipients' connection only: a customer choosing a method only another connection takes
// was sent to a payment that could only fail.
func TestReview47SplitSessionOffersOnlyItsConnectionsMethods(t *testing.T) {
	b := newBatchTest(t)
	a := b.recipient("acc_sellerA")
	// The recipients' connection takes UPI only; another one takes cards.
	b.exec(`UPDATE provider_connections SET enabled_methods = '{"upi":["intent","qr"]}' WHERE tenant_id = $1`, b.sc.TenantID)
	b.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies,
		settings, routing_order) VALUES ($1,$2,'test','sandbox','Cards','active','{"card":[]}','{INR}','{}',5)`, ids.New(ids.Connection), b.sc.TenantID)
	methods := func(amount int64, plan string) []string {
		cs := b.call(201, "POST", "/v1/checkout/sessions", fmt.Sprintf(`{"amount":%d,"currency":"INR","order_id":%q,
			"return_url":"https://shop.example/r"%s}`, amount, orderID(), plan))
		pub := b.call(200, "GET", "/v1/checkout/sessions/"+cs["id"].(string)+"/public", "", "Authorization", "",
			"PayMesh-Client-Secret", cs["client_secret"].(string))
		var out []string
		for _, m := range pub["eligible_methods"].([]any) {
			out = append(out, fmt.Sprint(m.(map[string]any)["type"]))
		}
		return out
	}
	if got := methods(41000, ""); fmt.Sprint(got) != "[upi card]" && fmt.Sprint(got) != "[card upi]" {
		t.Fatalf("methods without a plan %v", got)
	}
	if got := methods(42000, fmt.Sprintf(`,"transfers":[{"recipient_id":%q,"percent":50}]`, a)); fmt.Sprint(got) != "[upi]" {
		t.Fatalf("methods of a split session %v", got)
	}
}

// A payment that failed, expired or was cancelled can still succeed late (the provider's verified word):
// its plan, skipped meanwhile, was never carried out, though the money was captured at the recipients'
// connection.
func TestReview47LateSuccessCarriesOutTheSkippedPlan(t *testing.T) {
	b := newBatchTest(t)
	a := b.recipient("acc_sellerA")
	p := b.call(201, "POST", "/v1/payments", fmt.Sprintf(`{"amount":80000,"currency":"INR","order_id":%q,"payment_method":"upi",
		"return_url":"https://shop.example/r","transfers":[{"recipient_id":%q,"percent":25}]}`, orderID(), a))
	pay := p["id"].(string)
	if p["status"] != "requires_customer_action" {
		t.Fatalf("payment %v", p)
	}
	b.call(200, "POST", "/v1/payments/"+pay+"/cancel", `{}`)
	if pl := b.planNow(pay); pl["status"] != "skipped" {
		t.Fatalf("plan of a cancelled payment %v", pl)
	}
	// The customer had paid at the provider after all: its verified webhook makes the payment succeed late.
	var sbx string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.provider_payment_id = o.id
			WHERE a.payment_id = $1 LIMIT 1`, pay).Scan(&sbx)
	}); err != nil {
		t.Fatal(err)
	}
	b.exec(`UPDATE sandbox_objects SET state = 'requires_action' WHERE id = $1`, sbx)
	if _, err := b.s.sbx.SimAct(b.ctx, sbx, "approve"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := b.s.sbx.Tick(b.ctx); err != nil {
		t.Fatal(err)
	}
	b.inbound()
	if g := b.call(200, "GET", "/v1/payments/"+pay, ""); g["status"] != "succeeded" || g["late_success"] != true {
		t.Fatalf("payment after the late webhook %v", g)
	}
	pl := b.planNow(pay)
	if pl["status"] != "done" || len(pl["transfer_ids"].([]any)) != 1 {
		t.Fatalf("plan after a late success %v", pl)
	}
	if x := b.call(200, "GET", "/v1/transfers/"+pl["transfer_ids"].([]any)[0].(string), ""); x["amount"] != float64(20000) {
		t.Fatalf("transfer %v", x)
	}
	// Once: the next run (and a second success webhook) changes nothing.
	b.planNow(pay)
	if n := b.count(`SELECT count(*) FROM transfers WHERE payment_id = $1`, pay); n != 1 {
		t.Fatalf("%d transfers", n)
	}
}

// The job read a payment as failed and skipped its plan while the payment's late success was being
// recorded: that transaction found no skipped plan to reopen, the job then skipped it, and the plan was
// never carried out. Skipping waits for the payment row now.
func TestReview47PlanNotSkippedWhileThePaymentSucceeds(t *testing.T) {
	b := newBatchTest(t)
	a := b.recipient("acc_sellerA")
	p := b.call(201, "POST", "/v1/payments", fmt.Sprintf(`{"amount":80000,"currency":"INR","order_id":%q,"payment_method":"card",
		"return_url":"https://shop.example/r","transfers":[{"recipient_id":%q,"percent":25}]}`, orderID(), a), "PayMesh-Sandbox-Scenario", "decline")
	pay := p["id"].(string)
	if p["status"] != "failed" {
		t.Fatalf("payment %v", p)
	}
	b.exec(`UPDATE payment_transfer_plans SET check_at = now() - interval '1 second' WHERE payment_id = $1`, pay)
	// The late success is being recorded: the payment row is held until it commits.
	release := b.hold(`UPDATE payments SET status = 'succeeded', amount_captured = amount, late_success = true WHERE id = $1`, pay)
	done := make(chan error, 1)
	go func() { done <- b.s.xfr.Check(b.ctx) }()
	for deadline := time.Now().Add(10 * time.Second); b.count(`SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`) < 1; time.Sleep(20 * time.Millisecond) {
		select {
		case <-done:
			release()
			t.Fatalf("plan ended without waiting for the payment: %v", b.call(200, "GET", "/v1/payments/"+pay+"/transfer_plan", "")["status"])
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the job neither ended nor waited")
		}
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pl := b.call(200, "GET", "/v1/payments/"+pay+"/transfer_plan", ""); pl["status"] != "pending" {
		t.Fatalf("plan of a payment that succeeded %v", pl)
	}
	if pl := b.planNow(pay); pl["status"] == "skipped" || pl["status"] == "pending" {
		t.Fatalf("plan after the next run %v", pl)
	}
}
