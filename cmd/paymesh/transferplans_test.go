package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// planNow makes the payment's plan due and runs the job.
func (b *batchTest) planNow(payment string) map[string]any {
	b.t.Helper()
	b.exec(`UPDATE payment_transfer_plans SET check_at = now() - interval '1 second' WHERE payment_id = $1 AND status = 'pending'`, payment)
	if err := b.s.xfr.Check(b.ctx); err != nil {
		b.t.Fatal(err)
	}
	return b.call(200, "GET", "/v1/payments/"+payment+"/transfer_plan", "")
}

// A payment created with a split plan is captured at its recipients' connection and split once, by
// amount and by percent, with a hold that ends by itself.
func TestSplitPlanOfAPayment(t *testing.T) {
	b := newBatchTest(t)
	a, s := b.recipient("acc_sellerA"), b.recipient("acc_sellerB")
	body := func(plan string) string {
		return fmt.Sprintf(`{"amount":100000,"currency":"INR","order_id":"%s","payment_method":"card","return_url":"https://shop.example/r","transfers":%s}`,
			orderID(), plan)
	}
	sb := "PayMesh-Sandbox-Scenario"
	for _, bad := range []string{
		fmt.Sprintf(`[{"recipient_id":%q,"percent":60.555}]`, a),
		fmt.Sprintf(`[{"recipient_id":%q,"amount":60000},{"recipient_id":%q,"percent":50}]`, a, s),
		fmt.Sprintf(`[{"recipient_id":%q,"amount":100,"percent":1}]`, a),
		fmt.Sprintf(`[{"recipient_id":%q,"amount":100,"hold_days":3}]`, a),
	} {
		b.call(400, "POST", "/v1/payments", body(bad), sb, "instant_success")
	}
	b.call(404, "POST", "/v1/payments", body(`[{"recipient_id":"trcp_01JZZZZZZZZZZZZZZZZZZZZZZZ","amount":100}]`), sb, "instant_success")
	p := b.call(201, "POST", "/v1/payments", body(fmt.Sprintf(`[{"recipient_id":%q,"percent":60},{"recipient_id":%q,"amount":10000,"on_hold":true,"hold_days":7,"description":"Delivery"}]`, a, s)),
		sb, "instant_success")
	pay := p["id"].(string)
	var conn string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT connection_id FROM transfer_recipients WHERE id = $1`, a).Scan(&conn)
	}); err != nil {
		t.Fatal(err)
	}
	if p["status"] != "succeeded" || p["connection_id"] != conn {
		t.Fatalf("payment %v", p)
	}
	plan := b.planNow(pay)
	made := plan["transfer_ids"].([]any)
	if plan["status"] != "done" || len(made) != 2 {
		t.Fatalf("plan %v", plan)
	}
	got := map[string]map[string]any{}
	for _, id := range made {
		x := b.call(200, "GET", "/v1/transfers/"+id.(string), "")
		got[x["recipient_id"].(string)] = x
	}
	if got[a]["amount"] != float64(60000) || got[a]["status"] != "processed" || got[s]["amount"] != float64(10000) || got[s]["on_hold"] != true ||
		got[s]["description"] != "Delivery" {
		t.Fatalf("transfers %v", got)
	}
	until, _ := time.Parse(time.RFC3339, fmt.Sprint(got[s]["hold_until"]))
	if d := time.Until(until); d < 6*24*time.Hour || d > 8*24*time.Hour {
		t.Fatalf("held until %v", got[s]["hold_until"])
	}
	// Once: running the job again changes nothing.
	b.planNow(pay)
	if n := b.count(`SELECT count(*) FROM transfers WHERE payment_id = $1`, pay); n != 2 {
		t.Fatalf("%d transfers", n)
	}
	// A plan pins the connection: another one is refused.
	b.call(400, "POST", "/v1/payments", strings.Replace(body(fmt.Sprintf(`[{"recipient_id":%q,"percent":10}]`, a)), `"transfers"`,
		`"routing":{"connection_id":"conn_01JZZZZZZZZZZZZZZZZZZZZZZZ"},"transfers"`, 1), sb, "instant_success")
	// A payment that is never captured skips its plan.
	f := b.call(201, "POST", "/v1/payments", body(fmt.Sprintf(`[{"recipient_id":%q,"percent":10}]`, a)), sb, "decline")
	if pl := b.planNow(f["id"].(string)); pl["status"] != "skipped" {
		t.Fatalf("plan of a declined payment %v", pl)
	}
}

func orderID() string { return fmt.Sprintf("ord_%d", time.Now().UnixNano()) }

// payLink pays a link through its checkout as a customer would and returns the payment id.
func (b *batchTest) payLink(link map[string]any) string {
	b.t.Helper()
	token := link["url"].(string)[strings.LastIndex(link["url"].(string), "/")+1:]
	raw, err := b.s.checkout.StartLinkCheckout(b.ctx, token)
	if err != nil {
		b.t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	cs, secret := u.Path[strings.LastIndex(u.Path, "/")+1:], u.Query().Get("client_secret")
	paying := b.call(200, "POST", "/v1/checkout/sessions/"+cs+"/pay", `{"payment_method":"upi"}`, "Authorization", "", "PayMesh-Client-Secret", secret)
	pay := paying["payment"].(map[string]any)["id"].(string)
	var sbx string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT o.id FROM sandbox_objects o JOIN payment_attempts a ON a.provider_payment_id = o.id
			WHERE a.payment_id = $1 LIMIT 1`, pay).Scan(&sbx)
	}); err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.s.sbx.SimAct(b.ctx, sbx, "approve"); err != nil {
		b.t.Fatal(err)
	}
	// The sandbox sends its webhook a moment later on its own clock.
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, time.Minute); err != nil {
		b.t.Fatal(err)
	}
	if err := b.s.sbx.Tick(b.ctx); err != nil {
		b.t.Fatal(err)
	}
	b.inbound()
	if p := b.call(200, "GET", "/v1/payments/"+pay, ""); p["status"] != "succeeded" {
		b.t.Fatalf("link payment %v", p)
	}
	if s := b.call(200, "GET", "/v1/checkout/sessions/"+cs, ""); s["transfers"] == nil {
		b.t.Fatalf("session without the link's plan %v", s)
	}
	return pay
}

// A payment link splits each of its payments; one whose amount varies takes percents only. A recipient
// disabled after the link was made never stops a customer from paying: the plan fails instead, and says so.
func TestSplitPlanOfAPaymentLink(t *testing.T) {
	b := newBatchTest(t)
	a := b.recipient("acc_sellerA")
	b.call(400, "POST", "/v1/payment_links", fmt.Sprintf(`{"amount":50000,"currency":"INR","amount_type":"customer_choice","min_amount":1000,
		"transfers":[{"recipient_id":%q,"amount":500}]}`, a))
	link := b.call(201, "POST", "/v1/payment_links", fmt.Sprintf(`{"amount":50000,"currency":"INR","transfers":[{"recipient_id":%q,"percent":12.5}]}`, a))
	if tr, _ := link["transfers"].([]any); len(tr) != 1 {
		t.Fatalf("link %v", link)
	}
	pay := b.payLink(link)
	plan := b.planNow(pay)
	if plan["status"] != "done" {
		t.Fatalf("plan %v", plan)
	}
	x := b.call(200, "GET", "/v1/transfers/"+plan["transfer_ids"].([]any)[0].(string), "")
	if x["amount"] != float64(6250) || x["recipient_id"] != a {
		t.Fatalf("transfer %v", x)
	}
	b.call(200, "PATCH", "/v1/transfer_recipients/"+a, `{"status":"disabled"}`)
	pay2 := b.payLink(link)
	if plan := b.planNow(pay2); plan["status"] != "failed" || plan["failure_message"] == nil {
		t.Fatalf("plan with a disabled recipient %v", plan)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'transfer_plan.failed' AND object_id = $1`, pay2); n != 1 {
		t.Fatalf("%d failed events", n)
	}
}
