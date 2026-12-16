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
	"github.com/paymesh/paymesh/internal/vaccounts"
)

// vaPayments returns the credits of an account.
func (b *batchTest) vaPayments(id string) []map[string]any {
	b.t.Helper()
	var out []map[string]any
	for _, p := range b.call(200, "GET", "/v1/payments?virtual_account_id="+id, "")["data"].([]any) {
		out = append(out, p.(map[string]any))
	}
	return out
}

// vaCheckNow makes the account due and runs the job.
func (b *batchTest) vaCheckNow(id string) {
	b.t.Helper()
	b.exec(`UPDATE virtual_accounts SET check_at = now() - interval '1 second' WHERE id = $1`, id)
	if err := b.s.va.Check(b.ctx); err != nil {
		b.t.Fatal(err)
	}
}

func (b *batchTest) providerVA(id string) (connID, pid string) {
	b.t.Helper()
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT connection_id, coalesce(provider_va_id,'') FROM virtual_accounts WHERE id = $1`, id).Scan(&connID, &pid)
	}); err != nil {
		b.t.Fatal(err)
	}
	return connID, pid
}

// An account takes bank transfers and UPI payments until it is closed; each credit is recorded once,
// with how it came but without the payer's name or full account number, and can be refunded.
func TestVirtualAccountTakesTransfers(t *testing.T) {
	b := newBatchTest(t)
	cus := b.call(201, "POST", "/v1/customers", `{"email":"buyer@example.com","name":"Buyer"}`)["id"].(string)
	o := b.call(201, "POST", "/v1/virtual_accounts", fmt.Sprintf(`{"receivers":["vpa","bank_account"],"name":"Acme","reference":"ACME-1","customer_id":%q}`, cus))
	id := o["id"].(string)
	ba, _ := o["bank_account"].(map[string]any)
	if o["status"] != "active" || o["currency"] != "INR" || o["provider"] != "sandbox" || ba == nil || len(fmt.Sprint(ba["account_number"])) != 16 ||
		ba["ifsc"] != "PMSB0VA0001" || !strings.HasSuffix(fmt.Sprint(o["vpa"]), "@sandbox") || o["customer_id"] != cus {
		t.Fatalf("account %v", o)
	}
	b.call(409, "POST", "/v1/virtual_accounts", `{"reference":"ACME-1"}`)
	b.call(400, "POST", "/v1/virtual_accounts", `{"receivers":["card"]}`)
	if l := b.call(200, "GET", "/v1/virtual_accounts?customer_id="+cus, "")["data"].([]any); len(l) != 1 {
		t.Fatalf("list %v", l)
	}
	b.call(200, "POST", "/v1/virtual_accounts/"+id+"/test_transfer", `{"amount":2500000,"mode":"RTGS"}`)
	b.inbound()
	pays := b.vaPayments(id)
	if len(pays) != 1 {
		t.Fatalf("%d payments", len(pays))
	}
	p := pays[0]
	pm := p["payment_method"].(map[string]any)
	bt, _ := pm["details"].(map[string]any)["bank_transfer"].(map[string]any)
	if p["status"] != "succeeded" || p["amount"] != float64(2500000) || p["virtual_account_id"] != id || p["customer_id"] != cus ||
		!strings.HasPrefix(fmt.Sprint(p["order_id"]), "ACME-1/") || pm["type"] != "bank_transfer" || bt == nil || bt["mode"] != "RTGS" ||
		bt["payer_account_last4"] != "4321" || bt["payer_ifsc"] != "HDFC0001234" {
		t.Fatalf("payment %v", p)
	}
	// A UPI payment to the account's UPI ID is a UPI payment.
	b.call(200, "POST", "/v1/virtual_accounts/"+id+"/test_transfer", `{"amount":1000,"mode":"UPI"}`)
	b.inbound()
	var upi map[string]any
	for _, x := range b.vaPayments(id) {
		if x["amount"] == float64(1000) {
			upi = x
		}
	}
	if upi == nil || upi["payment_method"].(map[string]any)["type"] != "upi" {
		t.Fatalf("upi credit %v", upi)
	}
	if d, _ := upi["payment_method"].(map[string]any)["details"].(map[string]any); d != nil && (d["bank_transfer"] != nil || d["transfer_mode"] != nil) {
		t.Fatalf("a UPI credit with bank transfer details: %v", d)
	}
	// The job lists the credits: those recorded are not recorded again; one whose webhook was not
	// processed yet is found by the listing, and the late webhook then changes nothing.
	connID, pid := b.providerVA(id)
	if err := b.s.sbx.CreditVA(b.ctx, connID, pid, 777, sdk.TransferIMPS); err != nil {
		t.Fatal(err)
	}
	b.vaCheckNow(id)
	if n := len(b.vaPayments(id)); n != 3 {
		t.Fatalf("%d payments after the listing", n)
	}
	b.inbound()
	if n := b.count(`SELECT count(*) FROM virtual_account_payments WHERE virtual_account_id = $1`, id); n != 3 {
		t.Fatalf("%d credits in the ledger", n)
	}
	o = b.call(200, "GET", "/v1/virtual_accounts/"+id, "")
	if o["payments_count"] != float64(3) || o["amount_received"] != float64(2501777) {
		t.Fatalf("account %v", o)
	}
	b.call(201, "POST", "/v1/refunds", fmt.Sprintf(`{"payment_id":%q,"amount":500000}`, p["id"]))
	// Closing it stops credits.
	o = b.call(200, "POST", "/v1/virtual_accounts/"+id+"/close", "")
	if o["status"] != "closed" || o["close_reason"] != "closed" {
		t.Fatalf("closed %v", o)
	}
	b.call(409, "POST", "/v1/virtual_accounts/"+id+"/test_transfer", `{"amount":100}`)
	for _, typ := range []string{"virtual_account.created", "virtual_account.closed"} {
		if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = $1 AND object_id = $2`, typ, id); n != 1 {
			t.Fatalf("%d %s events", n, typ)
		}
	}
	if n := b.count(`SELECT count(*) FROM audit_events WHERE object_id = $1 AND action IN ('virtual_account.create','virtual_account.close')`, id); n != 2 {
		t.Fatalf("%d audit entries", n)
	}
}

// The provider closes an idle account without an event: the job sees it. One that expires is closed by
// PayMesh.
func TestVirtualAccountClosedByProviderAndExpiry(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/virtual_accounts", `{}`)["id"].(string)
	_, pid := b.providerVA(id)
	b.exec(`UPDATE sandbox_objects SET state = 'closed', data = data || '{"close_reason":"idle"}' WHERE id = $1`, pid)
	b.vaCheckNow(id)
	if o := b.call(200, "GET", "/v1/virtual_accounts/"+id, ""); o["status"] != "closed" || o["close_reason"] != "idle" {
		t.Fatalf("idle account %v", o)
	}
	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	e := b.call(201, "POST", "/v1/virtual_accounts", fmt.Sprintf(`{"expires_at":%q}`, at))["id"].(string)
	b.exec(`UPDATE virtual_accounts SET expires_at = now() - interval '1 second' WHERE id = $1`, e)
	b.call(409, "POST", "/v1/virtual_accounts/"+e+"/test_transfer", `{"amount":100}`)
	b.vaCheckNow(e)
	if o := b.call(200, "GET", "/v1/virtual_accounts/"+e, ""); o["status"] != "closed" || o["close_reason"] != "expired" {
		t.Fatalf("expired account %v", o)
	}
}

// An account whose open answer was lost is found at the provider, not opened twice; after three tries
// it fails.
func TestVirtualAccountLostAnswer(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/virtual_accounts", `{}`)["id"].(string)
	_, pid := b.providerVA(id)
	b.exec(`UPDATE virtual_accounts SET status = 'creating', provider_va_id = NULL, account_number = NULL WHERE id = $1`, id)
	b.exec(`DELETE FROM outbox_events WHERE object_id = $1`, id)
	b.vaCheckNow(id)
	if o := b.call(200, "GET", "/v1/virtual_accounts/"+id, ""); o["status"] != "active" || o["bank_account"] == nil {
		t.Fatalf("recovered account %v", o)
	}
	if _, again := b.providerVA(id); again != pid {
		t.Fatalf("a second account was opened: %s, not %s", again, pid)
	}
	if n := b.count(`SELECT count(*) FROM outbox_events WHERE type = 'virtual_account.created' AND object_id = $1`, id); n != 1 {
		t.Fatalf("%d created events", n)
	}
	b.exec(`DELETE FROM sandbox_objects WHERE kind = 'virtual_account' AND reference = $1`, id)
	b.exec(`UPDATE virtual_accounts SET status = 'creating', provider_va_id = NULL, account_number = NULL, create_tries = 3 WHERE id = $1`, id)
	b.vaCheckNow(id)
	if o := b.call(200, "GET", "/v1/virtual_accounts/"+id, ""); o["status"] != "failed" {
		t.Fatalf("account %v", o)
	}
}

// The webhook and the listing report the same credit at the same moment: it is recorded once.
func TestVirtualAccountCreditRecordedOnceUnderRace(t *testing.T) {
	b := newBatchTest(t)
	id := b.call(201, "POST", "/v1/virtual_accounts", `{}`)["id"].(string)
	connID, pid := b.providerVA(id)
	conn, err := b.s.reg.Get(b.ctx, b.sc, connID)
	if err != nil {
		t.Fatal(err)
	}
	obs := func(src sdk.ObservationSource) sdk.Observation {
		return sdk.Observation{Kind: sdk.ObsVirtualAccount, VirtualAccount: &sdk.VAObservation{ProviderVAID: pid, State: sdk.VAActive,
			Payment: &sdk.VAPayment{Amount: sdk.Money{Amount: 4200, Currency: "INR"}, Mode: sdk.TransferNEFT, Payment: sdk.PaymentObservation{
				State: sdk.AttemptSucceeded, ProviderPaymentID: "sbx_pay_varace", AmountCaptured: 4200, Source: src}}}}
	}
	release := b.hold(`SELECT 1 FROM virtual_accounts WHERE id = $1 FOR UPDATE`, id)
	errs := make(chan error, 2)
	for _, src := range []sdk.ObservationSource{sdk.SourceWebhook, sdk.SourceStatusInquiry} {
		go func() { errs <- b.s.va.Apply(b.ctx, conn, obs(src)) }()
	}
	b.waitLockWaiters(2)
	release()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := len(b.vaPayments(id)); n != 1 {
		t.Fatalf("%d payments of one credit", n)
	}
	if o := b.call(200, "GET", "/v1/virtual_accounts/"+id, ""); o["payments_count"] != float64(1) || o["amount_received"] != float64(4200) {
		t.Fatalf("account %v", o)
	}
}

// Accounts ask for payments like payment links; events about unknown accounts are not matched.
func TestVirtualAccountPermissions(t *testing.T) {
	b := newBatchTest(t)
	links := b.newKey("restricted", nil, auth.ScopePaymentLinksWrite)
	c := &contractClient{t: t, h: b.h, key: links.Secret}
	id := c.call(201, "POST", "/v1/virtual_accounts", `{}`)["id"].(string)
	c.call(200, "GET", "/v1/virtual_accounts/"+id, "")
	refunds := b.newKey("restricted", nil, auth.ScopeRefundsWrite)
	r := &contractClient{t: t, h: b.h, key: refunds.Secret}
	r.call(403, "POST", "/v1/virtual_accounts", `{}`)
	r.call(403, "GET", "/v1/virtual_accounts/"+id, "")
	connID, _ := b.providerVA(id)
	conn, err := b.s.reg.Get(b.ctx, b.sc, connID)
	if err != nil {
		t.Fatal(err)
	}
	obs := sdk.Observation{Kind: sdk.ObsVirtualAccount, VirtualAccount: &sdk.VAObservation{ProviderVAID: "sbx_va_unknown", State: sdk.VAActive}}
	if err := b.s.va.Apply(b.ctx, conn, obs); !errors.Is(err, vaccounts.ErrUnmatched) {
		t.Fatalf("an event about an unknown account: %v", err)
	}
}
