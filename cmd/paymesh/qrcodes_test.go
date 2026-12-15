package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/qrcodes"
)

// inbound processes the provider webhooks received so far, as the worker would.
func (b *batchTest) inbound() {
	b.t.Helper()
	var list []int64
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(b.ctx, `SELECT id FROM inbound_webhooks WHERE tenant_id = $1 AND environment = $2 ORDER BY id`, b.sc.TenantID, b.sc.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			list = append(list, id)
		}
		return rows.Err()
	}); err != nil {
		b.t.Fatal(err)
	}
	for _, id := range list {
		if err := b.s.hooks.ProcessInbound(b.ctx, b.sc, id); err != nil {
			b.t.Fatal(err)
		}
	}
}

// qrPayments returns the payments of a code.
func (b *batchTest) qrPayments(id string) []map[string]any {
	b.t.Helper()
	var out []map[string]any
	for _, p := range b.call(200, "GET", "/v1/payments?qr_code_id="+id, "")["data"].([]any) {
		out = append(out, p.(map[string]any))
	}
	return out
}

// checkNow makes the code due and runs the job.
func (b *batchTest) checkNow(id string) {
	b.t.Helper()
	b.exec(`UPDATE qr_codes SET check_at = now() - interval '1 second' WHERE id = $1`, id)
	if err := b.s.qr.Check(b.ctx); err != nil {
		b.t.Fatal(err)
	}
}

// A code customers type the amount on takes payments until it is closed. Each payment is recorded
// once, also when the webhook comes again and the job lists it too, and can be refunded.
func TestQRCodeTakesPayments(t *testing.T) {
	b := newBatchTest(t)
	o := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR","name":"Counter 1","reference":"COUNTER-1","metadata":{"till":"1"}}`)
	id := o["id"].(string)
	if o["status"] != "active" || o["usage"] != "multiple_use" || o["amount"] != nil || o["provider"] != "sandbox" ||
		!strings.HasPrefix(fmt.Sprint(o["upi_uri"]), "upi://pay?") || !strings.HasPrefix(fmt.Sprint(o["svg"]), "<svg") {
		t.Fatalf("code %v", o)
	}
	b.call(409, "POST", "/v1/qr_codes", `{"currency":"INR","reference":"COUNTER-1"}`)
	if l := b.call(200, "GET", "/v1/qr_codes?reference=COUNTER-1", "")["data"].([]any); len(l) != 1 || l[0].(map[string]any)["svg"] != nil {
		t.Fatalf("list %v", l)
	}
	b.call(400, "POST", "/v1/qr_codes/"+id+"/test_payment", `{}`)
	b.call(200, "POST", "/v1/qr_codes/"+id+"/test_payment", `{"amount":25000}`)
	b.inbound()
	pays := b.qrPayments(id)
	if len(pays) != 1 {
		t.Fatalf("%d payments", len(pays))
	}
	p := pays[0]
	if p["status"] != "succeeded" || p["amount"] != float64(25000) || p["qr_code_id"] != id || !strings.HasPrefix(fmt.Sprint(p["order_id"]), "COUNTER-1/") ||
		p["provider"] != "sandbox" {
		t.Fatalf("payment %v", p)
	}
	o = b.call(200, "GET", "/v1/qr_codes/"+id, "")
	if o["payments_count"] != float64(1) || o["amount_received"] != float64(25000) || o["status"] != "active" {
		t.Fatalf("code after a payment %v", o)
	}
	// The job lists the code's payments: the one recorded is not recorded again.
	b.checkNow(id)
	if n := len(b.qrPayments(id)); n != 1 {
		t.Fatalf("%d payments after the listing", n)
	}
	// A refund of it goes the usual way.
	b.call(201, "POST", "/v1/refunds", fmt.Sprintf(`{"payment_id":%q,"amount":5000}`, p["id"]))
	// A payment whose webhook was lost is found by the listing; the late webhook then changes nothing.
	if err := b.s.sbx.PayQR(b.ctx, o["connection_id"].(string), b.providerQR(id), 777); err != nil {
		t.Fatal(err)
	}
	b.checkNow(id) // before the webhook is processed
	if n := len(b.qrPayments(id)); n != 2 {
		t.Fatalf("%d payments: the listing did not find the payment without a webhook", n)
	}
	b.inbound()
	if n := len(b.qrPayments(id)); n != 2 {
		t.Fatalf("%d payments after the late webhooks", n)
	}
	if n := b.count(`SELECT count(*) FROM qr_code_payments WHERE qr_code_id = $1`, id); n != 2 {
		t.Fatalf("%d payments in the ledger", n)
	}
	o = b.call(200, "GET", "/v1/qr_codes/"+id, "")
	if o["payments_count"] != float64(2) || o["amount_received"] != float64(25777) {
		t.Fatalf("code %v", o)
	}
	// Closing it stops payments; closing again changes nothing.
	o = b.call(200, "POST", "/v1/qr_codes/"+id+"/close", "")
	if o["status"] != "closed" || o["close_reason"] != "closed" {
		t.Fatalf("closed %v", o)
	}
	b.call(200, "POST", "/v1/qr_codes/"+id+"/close", "")
	b.call(409, "POST", "/v1/qr_codes/"+id+"/test_payment", `{"amount":100}`)
	for _, typ := range []string{"qr_code.created", "qr_code.closed"} {
		if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = $1 AND object_id = $2`, typ, id); n != 1 {
			t.Fatalf("%d %s events", n, typ)
		}
	}
	if n := b.count(`SELECT count(*) FROM audit_events WHERE object_id = $1 AND action IN ('qr_code.create','qr_code.close')`, id); n != 2 {
		t.Fatalf("%d audit entries", n)
	}
}

// providerQR is the provider's id of a code.
func (b *batchTest) providerQR(id string) (pid string) {
	b.t.Helper()
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT provider_qr_id FROM qr_codes WHERE id = $1`, id).Scan(&pid)
	}); err != nil {
		b.t.Fatal(err)
	}
	return pid
}

// A single-use code takes its amount once and closes; one that expires unpaid is closed by the job.
func TestQRCodeSingleUse(t *testing.T) {
	b := newBatchTest(t)
	b.call(400, "POST", "/v1/qr_codes", `{"usage":"single_use","currency":"INR"}`)
	b.call(400, "POST", "/v1/qr_codes", `{"currency":"USD"}`)
	o := b.call(201, "POST", "/v1/qr_codes", `{"usage":"single_use","amount":9900,"currency":"INR","description":"Invoice 7"}`)
	id := o["id"].(string)
	if o["expires_at"] == nil {
		t.Fatalf("a single-use code without an expiry: %v", o)
	}
	b.call(400, "POST", "/v1/qr_codes/"+id+"/test_payment", `{"amount":100}`)
	b.call(200, "POST", "/v1/qr_codes/"+id+"/test_payment", `{}`)
	b.inbound()
	o = b.call(200, "GET", "/v1/qr_codes/"+id, "")
	if o["status"] != "closed" || o["close_reason"] != "paid" || o["payments_count"] != float64(1) {
		t.Fatalf("paid code %v", o)
	}
	if p := b.qrPayments(id); len(p) != 1 || p[0]["amount"] != float64(9900) || p[0]["description"] != "Invoice 7" {
		t.Fatalf("payments %v", p)
	}
	// Expiry.
	at := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
	e := b.call(201, "POST", "/v1/qr_codes", fmt.Sprintf(`{"usage":"single_use","amount":500,"currency":"INR","expires_at":%q}`, at))["id"].(string)
	b.exec(`UPDATE qr_codes SET expires_at = now() - interval '1 second' WHERE id = $1`, e)
	b.checkNow(e)
	if o := b.call(200, "GET", "/v1/qr_codes/"+e, ""); o["status"] != "closed" || o["close_reason"] != "expired" {
		t.Fatalf("expired code %v", o)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'qr_code.closed' AND object_id = $1`, e); n != 1 {
		t.Fatalf("%d closed events", n)
	}
	// The sandbox's clock ahead of PayMesh's: the code closed there first, a test payment is refused (not a 500).
	ahead := b.call(201, "POST", "/v1/qr_codes", fmt.Sprintf(`{"usage":"single_use","amount":500,"currency":"INR","expires_at":%q}`, at))["id"].(string)
	if _, err := b.s.sbx.AdvanceClock(b.ctx, b.sc.TenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	b.call(409, "POST", "/v1/qr_codes/"+ahead+"/test_payment", `{}`)
}

// A code whose create answer was lost is found at the provider, not made twice; one the provider
// never made is asked for again.
func TestQRCodeLostAnswer(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	pid := b.providerQR(id)
	// As if the provider's answer had not been stored (nor its event sent).
	b.exec(`UPDATE qr_codes SET status = 'creating', provider_qr_id = NULL, payload = NULL WHERE id = $1`, id)
	b.exec(`DELETE FROM outbox_events WHERE object_id = $1`, id)
	b.checkNow(id)
	if o := b.call(200, "GET", "/v1/qr_codes/"+id, ""); o["status"] != "active" || b.providerQR(id) != pid {
		t.Fatalf("recovered code %v", o)
	}
	if n := b.count(`SELECT count(*) FROM sandbox_objects WHERE kind = 'qr_code' AND reference = $1`, id); n != 1 {
		t.Fatalf("%d codes at the provider", n)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'qr_code.created' AND object_id = $1`, id); n != 1 {
		t.Fatalf("%d created events", n)
	}
	// Never made at the provider: made now.
	b.exec(`DELETE FROM sandbox_objects WHERE kind = 'qr_code' AND reference = $1`, id)
	b.exec(`UPDATE qr_codes SET status = 'creating', provider_qr_id = NULL, payload = NULL WHERE id = $1`, id)
	b.checkNow(id)
	if o := b.call(200, "GET", "/v1/qr_codes/"+id, ""); o["status"] != "active" || b.providerQR(id) == pid {
		t.Fatalf("code made again %v", o)
	}
	// After three tries the code fails.
	b.exec(`DELETE FROM sandbox_objects WHERE kind = 'qr_code' AND reference = $1`, id)
	b.exec(`UPDATE qr_codes SET status = 'creating', provider_qr_id = NULL, payload = NULL, create_tries = 3 WHERE id = $1`, id)
	b.checkNow(id)
	if o := b.call(200, "GET", "/v1/qr_codes/"+id, ""); o["status"] != "failed" || o["failure_message"] == nil {
		t.Fatalf("code %v", o)
	}
	b.call(409, "POST", "/v1/qr_codes/"+id+"/test_payment", `{"amount":100}`)
}

// Codes ask for payments like payment links: payment_links:write is enough, refunds:write is not.
func TestQRCodePermissions(t *testing.T) {
	b := newBatchTest(t)
	links := b.newKey("restricted", nil, auth.ScopePaymentLinksWrite)
	c := &contractClient{t: t, h: b.h, key: links.Secret}
	id := c.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	c.call(200, "GET", "/v1/qr_codes/"+id, "")
	refunds := b.newKey("restricted", nil, auth.ScopeRefundsWrite)
	r := &contractClient{t: t, h: b.h, key: refunds.Secret}
	r.call(403, "POST", "/v1/qr_codes", `{"currency":"INR"}`)
	r.call(403, "GET", "/v1/qr_codes/"+id, "")
	// An event about a code PayMesh does not know is not matched.
	var connID string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT connection_id FROM qr_codes WHERE id = $1`, id).Scan(&connID)
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := b.s.reg.Get(b.ctx, b.sc, connID)
	if err != nil {
		t.Fatal(err)
	}
	obs := sdk.Observation{Kind: sdk.ObsQRCode, QRCode: &sdk.QRCodeObservation{ProviderQRID: "sbx_qr_unknown", State: sdk.QRActive}}
	if err := b.s.qr.Apply(b.ctx, conn, obs); !errors.Is(err, qrcodes.ErrUnmatched) {
		t.Fatalf("an event about an unknown code: %v", err)
	}
}

// The webhook and the job's listing report the same payment at the same moment: it is recorded once.
// Both queue behind a lock on the code; the second then finds the first's row in qr_code_payments.
func TestQRCodePaymentRecordedOnceUnderRace(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/qr_codes", `{"currency":"INR"}`)["id"].(string)
	var connID, pid string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT connection_id, provider_qr_id FROM qr_codes WHERE id = $1`, id).Scan(&connID, &pid)
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := b.s.reg.Get(b.ctx, b.sc, connID)
	if err != nil {
		t.Fatal(err)
	}
	obs := func(src sdk.ObservationSource) sdk.Observation {
		return sdk.Observation{Kind: sdk.ObsQRCode, QRCode: &sdk.QRCodeObservation{ProviderQRID: pid, State: sdk.QRActive,
			Payment: &sdk.QRPayment{Amount: sdk.Money{Amount: 4200, Currency: "INR"}, Payment: sdk.PaymentObservation{
				State: sdk.AttemptSucceeded, ProviderPaymentID: "sbx_pay_race", AmountCaptured: 4200, Source: src}}}}
	}
	release := b.hold(`SELECT 1 FROM qr_codes WHERE id = $1 FOR UPDATE`, id)
	errs := make(chan error, 2)
	for _, src := range []sdk.ObservationSource{sdk.SourceWebhook, sdk.SourceStatusInquiry} {
		go func() { errs <- b.s.qr.Apply(b.ctx, conn, obs(src)) }()
	}
	b.waitLockWaiters(2) // one at the code, the other at the first one's row of qr_code_payments
	release()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := len(b.qrPayments(id)); n != 1 {
		t.Fatalf("%d payments of one provider payment", n)
	}
	if o := b.call(200, "GET", "/v1/qr_codes/"+id, ""); o["payments_count"] != float64(1) || o["amount_received"] != float64(4200) {
		t.Fatalf("code %v", o)
	}
}
