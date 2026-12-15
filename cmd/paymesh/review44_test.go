package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// payQR pays a sandbox code n times without processing the webhooks, as if they were all lost.
func (b *batchTest) payQR(id string, n int) {
	b.t.Helper()
	var connID, pid string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT connection_id, provider_qr_id FROM qr_codes WHERE id = $1`, id).Scan(&connID, &pid)
	}); err != nil {
		b.t.Fatal(err)
	}
	for i := range n {
		if err := b.s.sbx.PayQR(b.ctx, connID, pid, int64(100+i)); err != nil {
			b.t.Fatal(err)
		}
	}
}

// More than a page of payments within the listing's overlap: the job pages on from the last payment
// listed. It went back listOverlap before it, listed the same 100 payments again on every run and
// never reached the others.
func TestReview44QRListingPagesPastBursts(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	b.payQR(id, 105)
	for range 3 {
		b.checkNow(id)
	}
	if n := b.count(`SELECT count(*) FROM qr_code_payments WHERE qr_code_id = $1`, id); n != 105 {
		t.Fatalf("%d of 105 payments recorded by the listing", n)
	}
	if o := b.call(200, "GET", "/v1/qr_codes/"+id, ""); o["payments_count"] != float64(105) {
		t.Fatalf("code %v", o)
	}
}

// The sandbox reports a listed payment at its time, which since filters on, not at its last change:
// a payment changed later (refunded) must not move the next page past payments made before it.
func TestReview44SandboxListingPagesByPaymentTime(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	b.payQR(id, 102)
	b.exec(`UPDATE sandbox_objects SET updated_at = now() + interval '1 hour' WHERE id = (SELECT o.id FROM sandbox_objects o
		JOIN sandbox_objects q ON q.id = o.parent_id WHERE q.reference = $1 AND o.kind = 'payment' ORDER BY o.created_at, o.id OFFSET 99 LIMIT 1)`, id)
	for range 3 {
		b.checkNow(id)
	}
	if n := b.count(`SELECT count(*) FROM qr_code_payments WHERE qr_code_id = $1`, id); n != 102 {
		t.Fatalf("%d of 102 payments recorded by the listing", n)
	}
}

// A code whose lookup at the provider keeps failing was never shown to anyone: after a day it fails
// instead of staying creating, looked up every two minutes for ever (and impossible to close).
func TestReview44QRCodeStuckCreatingFails(t *testing.T) {
	b := newBatchTest(t)
	young := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	old := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	for _, id := range []string{young, old} {
		b.exec(`UPDATE qr_codes SET status = 'creating', provider_qr_id = NULL, payload = NULL WHERE id = $1`, id)
		// The provider's lookup fails (an unreadable sandbox object).
		b.exec(`UPDATE sandbox_objects SET data = '[]' WHERE kind = 'qr_code' AND reference = $1`, id)
	}
	b.exec(`UPDATE qr_codes SET created_at = now() - interval '25 hours' WHERE id = $1`, old)
	b.checkNow(young)
	b.checkNow(old)
	if o := b.call(200, "GET", "/v1/qr_codes/"+young, ""); o["status"] != "creating" {
		t.Fatalf("young code %v", o)
	}
	if o := b.call(200, "GET", "/v1/qr_codes/"+old, ""); o["status"] != "failed" || o["failure_message"] == nil {
		t.Fatalf("code unconfirmed for a day %v", o)
	}
	if n := b.count(`SELECT count(*) FROM qr_codes WHERE id = $1 AND check_at IS NULL`, old); n != 1 {
		t.Fatal("the failed code is still checked")
	}
}

// A test payment on a code past expires_at, before the minute job closes it, is refused like one on a
// closed code: a multiple-use code took it, a single-use code answered 500 (the sandbox refused it).
func TestReview44QRTestPaymentAfterExpiry(t *testing.T) {
	b := newBatchTest(t)
	at := time.Now().Add(20 * time.Minute).UTC().Format(time.RFC3339)
	multi := b.call(201, "POST", "/v1/qr_codes", fmt.Sprintf(`{"currency":"INR","expires_at":%q}`, at))["id"].(string)
	single := b.call(201, "POST", "/v1/qr_codes", fmt.Sprintf(`{"usage":"single_use","amount":500,"currency":"INR","expires_at":%q}`, at))["id"].(string)
	b.exec(`UPDATE qr_codes SET expires_at = now() - interval '1 second' WHERE id IN ($1, $2)`, multi, single)
	b.exec(`UPDATE sandbox_objects SET data = jsonb_set(data, '{qr_expires}', to_jsonb(now() - interval '1 second'))
		WHERE kind = 'qr_code' AND reference = $1`, single)
	b.call(409, "POST", "/v1/qr_codes/"+multi+"/test_payment", `{"amount":100}`)
	b.call(409, "POST", "/v1/qr_codes/"+single+"/test_payment", `{}`)
	if n := b.count(`SELECT count(*) FROM qr_code_payments WHERE qr_code_id IN ($1, $2)`, multi, single); n != 0 {
		t.Fatalf("%d payments of expired codes", n)
	}
}
