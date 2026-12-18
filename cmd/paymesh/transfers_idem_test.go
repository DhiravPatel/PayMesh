package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// sandboxProfile sets the sandbox connection's profile and returns the connection id.
func (b *batchTest) sandboxProfile(profile string) string {
	b.t.Helper()
	var id string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT id FROM provider_connections WHERE tenant_id = $1 AND environment = 'test' AND adapter_code = 'sandbox'
			ORDER BY created_at LIMIT 1`, b.sc.TenantID).Scan(&id)
	}); err != nil {
		b.t.Fatal(err)
	}
	b.call(200, "PATCH", "/v1/admin/connections/"+id, `{"settings":{"sandbox_profile":`+profile+`}}`)
	return id
}

// At a provider whose transfers are idempotent (Cashfree), a lost answer is asked again with the same ids:
// the transfer or reversal the provider made is returned, one it never made is made, never twice.
func TestTransfersIdempotentProviderIsAskedAgain(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_idempotent":true}`)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":30000}]}`, r), 201)[0]["id"].(string)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, id)
	b.exec(`DELETE FROM outbox_events WHERE object_id = $1`, id)
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["status"] != "processed" {
		t.Fatalf("asked again %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id); n != 1 {
		t.Fatalf("%d transfers at the provider", n)
	}
	// Never made at the provider: made now, once.
	id2 := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":20000}]}`, r), 201)[0]["id"].(string)
	b.exec(`DELETE FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id2)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, id2)
	b.xfrCheckNow()
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id2, ""); o["status"] != "processed" {
		t.Fatalf("made again %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id2); n != 1 {
		t.Fatalf("%d transfers at the provider", n)
	}
	// A reversal whose answer was lost: asked again, counted once.
	rv := b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":10000}`)["id"].(string)
	b.exec(`UPDATE transfer_reversals SET status = 'creating', provider_reversal_id = NULL, check_at = now() WHERE id = $1`, rv)
	b.exec(`UPDATE transfers SET amount_reversed = 0, status = 'processed' WHERE id = $1`, id)
	b.xfrCheckNow()
	if o := b.call(200, "GET", "/v1/transfers/"+id, ""); o["amount_reversed"] != float64(10000) || o["status"] != "partially_reversed" {
		t.Fatalf("reversal asked again %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'reversal' AND reference = $1`, rv); n != 1 {
		t.Fatalf("%d reversals at the provider", n)
	}
}

// A provider that takes transfers only a while after the capture (Cashfree: 2 minutes): a request before
// says when to try again and stores nothing; a split plan waits for it.
func TestTransfersWaitForTheProvidersDelay(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_delay":"3m"}`)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	e := b.call(409, "POST", "/v1/payments/"+pay+"/transfers", fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":1000}]}`, r))
	if msg := fmt.Sprint(e["error"].(map[string]any)["message"]); !strings.Contains(msg, "try again then") {
		t.Fatalf("answer %v", e)
	}
	if n := b.count(`SELECT count(*) FROM transfers WHERE payment_id = $1`, pay); n != 0 {
		t.Fatalf("%d transfers stored", n)
	}
	planned := b.call(201, "POST", "/v1/payments", fmt.Sprintf(`{"amount":100000,"currency":"INR","order_id":%q,"payment_method":"card",
		"return_url":"https://shop.example/r","transfers":[{"recipient_id":%q,"percent":10}]}`, orderID(), r), "PayMesh-Sandbox-Scenario", "instant_success")["id"].(string)
	if plan := b.planNow(planned); plan["status"] != "pending" {
		t.Fatalf("plan before the delay %v", plan)
	}
	// Four minutes on, for PayMesh and the sandbox.
	b.s.xfr.Now = func() time.Time { return time.Now().Add(4 * time.Minute) }
	defer func() { b.s.xfr.Now = nil }()
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, 4*time.Minute); err != nil {
		t.Fatal(err)
	}
	if plan := b.planNow(planned); plan["status"] != "done" {
		t.Fatalf("plan after the delay %v", plan)
	}
	b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":1000}]}`, r), 201)
}

// A re-sent request may follow one the provider made: its refusal is no proof that nothing moved, so the
// transfer or reversal stays creating. Past the re-send window PayMesh only looks, then gives up.
func TestTransfersResendRefusalIsNotFailure(t *testing.T) {
	b := newBatchTest(t)
	b.sandboxProfile(`{"transfer_idempotent":true}`)
	pay, _ := b.pay(100000)
	r := b.recipient("acc_seller")
	id := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":30000}]}`, r), 201)[0]["id"].(string)
	rv := b.call(201, "POST", "/v1/transfers/"+id+"/reversals", `{"amount":10000}`)["id"].(string)
	id2 := b.transfers(pay, fmt.Sprintf(`{"transfers":[{"recipient_id":%q,"amount":20000}]}`, r), 201)[0]["id"].(string)

	// The provider now refuses every request: a re-sent transfer and reversal are not failed.
	b.sandboxProfile(`{"transfer_idempotent":true,"transfer_delay":"1000h"}`)
	b.exec(`UPDATE sandbox_objects SET data = jsonb_set(data, '{amount_reversed}', '30000') WHERE kind = 'transfer' AND reference = $1`, id)
	b.exec(`DELETE FROM sandbox_objects WHERE kind = 'reversal' AND reference = $1`, rv)
	b.exec(`UPDATE transfer_reversals SET status = 'creating', provider_reversal_id = NULL, check_at = now() WHERE id = $1`, rv)
	b.exec(`UPDATE transfers SET status = 'creating', provider_transfer_id = NULL, check_at = now() WHERE id = $1`, id2)
	b.xfrCheckNow()
	if s := b.str(`SELECT status FROM transfers WHERE id = $1`, id2); s != "creating" {
		t.Fatalf("re-sent transfer %s after a refusal", s)
	}
	if s := b.str(`SELECT status FROM transfer_reversals WHERE id = $1`, rv); s != "creating" {
		t.Fatalf("re-sent reversal %s after a refusal", s)
	}

	// Past the window: looked up, not asked again. The transfer the provider made is found.
	b.s.xfr.Now = func() time.Time { return time.Now().Add(time.Hour) }
	defer func() { b.s.xfr.Now = nil }()
	b.exec(`UPDATE transfers SET check_at = now() WHERE id = $1`, id2)
	b.exec(`UPDATE transfer_reversals SET check_at = now() WHERE id = $1`, rv)
	b.xfrCheckNow()
	if s := b.str(`SELECT status FROM transfers WHERE id = $1`, id2); s != "processed" {
		t.Fatalf("looked-up transfer %s", s)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'transfer' AND reference = $1`, id2); n != 1 {
		t.Fatalf("%d transfers at the provider", n)
	}
	if s := b.str(`SELECT status FROM transfer_reversals WHERE id = $1`, rv); s != "creating" {
		t.Fatalf("reversal past the window %s", s)
	}
	// A day on: the reversal the provider never showed gives up.
	b.s.xfr.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	b.exec(`UPDATE transfer_reversals SET check_at = now() WHERE id = $1`, rv)
	b.xfrCheckNow()
	if s := b.str(`SELECT status FROM transfer_reversals WHERE id = $1`, rv); s != "failed" {
		t.Fatalf("reversal after a day %s", s)
	}
}

func (b *batchTest) str(q string, args ...any) (s string) {
	b.t.Helper()
	if err := b.d.System(b.ctx, func(tx db.Tx) error { return tx.QueryRow(b.ctx, q, args...).Scan(&s) }); err != nil {
		b.t.Fatal(err)
	}
	return s
}
