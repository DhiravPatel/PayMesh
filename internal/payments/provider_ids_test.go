package payments

import (
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// A same-state webhook cannot re-point an attempt at another provider payment: refunds are
// sent against the stored id, and some callbacks carry ids outside their signature (PayU's
// mihpayid, which the payer's browser posts). The stored ids stay, the new value is only a
// reason to ask the provider (attempt.inquire); empty ids are still filled in.
func TestSameStateWebhookKeepsProviderIDs(t *testing.T) {
	h := newHarness(t)
	connID := h.addConn(0, nil)
	o := h.create(30000, card(), func(p *CreateParams) { p.Scenario = "instant_success" })
	wantStatus(t, o, "succeeded")
	a := h.onlyAttempt(o.ID)
	if a.ProviderPaymentID == "" || a.UTR != "" {
		t.Fatalf("sandbox card attempt: id %q utr %q", a.ProviderPaymentID, a.UTR)
	}
	c, err := h.reg.Get(h.ctx, h.s, connID)
	if err != nil {
		t.Fatal(err)
	}
	inquiries := func() int {
		return h.num(`SELECT count(*) FROM jobs WHERE kind = $1 AND unique_key = $2`, JobAttemptInquire, "attempt.inquire:"+a.ID)
	}
	h.sql(`DELETE FROM jobs WHERE kind = $1`, JobAttemptInquire)
	webhook := func(ppid, utr string) {
		t.Helper()
		err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment,
			PaymentRef: &sdk.PaymentRef{ProviderReference: a.ProviderReference},
			Payment: &sdk.PaymentObservation{State: sdk.AttemptSucceeded, AmountCaptured: 30000, Source: sdk.SourceWebhook,
				ProviderPaymentID: ppid, RRN: a.RRN, UTR: utr, ObservedAt: time.Now()}})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Same id, a new fact: filled in, nothing to resolve.
	webhook(a.ProviderPaymentID, "UTR000111")
	got := h.onlyAttempt(o.ID)
	if got.ProviderPaymentID != a.ProviderPaymentID || got.UTR != "UTR000111" || inquiries() != 0 {
		t.Fatalf("same ids: %s utr %q, %d inquiries", got.ProviderPaymentID, got.UTR, inquiries())
	}

	// Other ids: kept, and an inquiry is queued.
	webhook("999999999999999999", "UTR999999")
	got = h.onlyAttempt(o.ID)
	if got.ProviderPaymentID != a.ProviderPaymentID || got.UTR != "UTR000111" {
		t.Fatalf("a same-state webhook replaced provider ids: %s utr %q", got.ProviderPaymentID, got.UTR)
	}
	if inquiries() != 1 {
		t.Fatalf("%d inquiries queued, want 1", inquiries())
	}
	// The inquiry (server to server) keeps the provider's own id.
	h.inquireAll(o.ID)
	if got = h.onlyAttempt(o.ID); got.ProviderPaymentID != a.ProviderPaymentID {
		t.Fatalf("after the inquiry: %s", got.ProviderPaymentID)
	}
}

// A webhook success that leaves the attempt without a provider payment id (PayU callbacks carry
// none PayMesh trusts) queues an inquiry, which fills the id in from the provider.
func TestWebhookSuccessWithoutProviderIDIsInquired(t *testing.T) {
	h := newHarness(t)
	connID := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(50000, upi("intent", ""))
	wantStatus(t, o, "requires_customer_action")
	if _, err := h.sbx.SimAct(h.ctx, h.sbxObject(o.ID), "approve"); err != nil {
		t.Fatal(err)
	}
	a := h.onlyAttempt(o.ID)
	want := a.ProviderPaymentID
	h.sql(`UPDATE payment_attempts SET provider_payment_id = NULL WHERE id = $1`, a.ID)
	h.sql(`DELETE FROM jobs WHERE kind = $1`, JobAttemptInquire)
	c, err := h.reg.Get(h.ctx, h.s, connID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment,
		PaymentRef: &sdk.PaymentRef{ProviderReference: a.ProviderReference},
		Payment:    &sdk.PaymentObservation{State: sdk.AttemptSucceeded, AmountCaptured: 50000, Source: sdk.SourceWebhook, ObservedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, h.get(o.ID), "succeeded")
	if n := h.num(`SELECT count(*) FROM jobs WHERE kind = $1 AND unique_key = $2`, JobAttemptInquire, "attempt.inquire:"+a.ID); n != 1 {
		t.Fatalf("%d inquiries queued, want 1", n)
	}
	h.inquireAll(o.ID)
	if got := h.onlyAttempt(o.ID); want == "" || got.ProviderPaymentID != want {
		t.Fatalf("provider payment id after the inquiry: %q, want %q", got.ProviderPaymentID, want)
	}
}

// A signed webhook may still be about another payment: a provider account serves other orders
// too, and some fields of a payment (Razorpay's notes) are set in the customer's browser. A
// webhook that names another provider order, or less money than the attempt's amount, does not
// mark the payment paid: the provider is asked about this attempt instead.
func TestWebhookForAnotherOrderOrLessMoneyIsInquired(t *testing.T) {
	h := newHarness(t)
	connID := h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.create(50000, upi("intent", ""))
	wantStatus(t, o, "requires_customer_action")
	a := h.onlyAttempt(o.ID)
	h.sql(`UPDATE payment_attempts SET provider_order_id = 'order_ours' WHERE id = $1`, a.ID)
	c, err := h.reg.Get(h.ctx, h.s, connID)
	if err != nil {
		t.Fatal(err)
	}
	inquiries := func() int {
		return h.num(`SELECT count(*) FROM jobs WHERE kind = $1 AND unique_key = $2`, JobAttemptInquire, "attempt.inquire:"+a.ID)
	}
	webhook := func(state sdk.AttemptState, order string, amount int64) {
		t.Helper()
		h.sql(`DELETE FROM jobs WHERE kind = $1`, JobAttemptInquire)
		obs := &sdk.PaymentObservation{State: state, Source: sdk.SourceWebhook, ProviderOrderID: order, ObservedAt: time.Now()}
		if state == sdk.AttemptAuthorized {
			obs.AmountAuthorized = amount
		} else {
			obs.AmountCaptured = amount
		}
		if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment,
			PaymentRef: &sdk.PaymentRef{ProviderReference: a.ProviderReference}, Payment: obs}); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []struct {
		state  sdk.AttemptState
		order  string
		amount int64
	}{{sdk.AttemptSucceeded, "order_ours", 100}, {sdk.AttemptAuthorized, "order_ours", 49999}, {sdk.AttemptSucceeded, "order_theirs", 50000}} {
		webhook(bad.state, bad.order, bad.amount)
		if p := h.get(o.ID); p.Status != "requires_customer_action" || inquiries() != 1 {
			t.Fatalf("webhook %+v: payment %s, %d inquiries", bad, p.Status, inquiries())
		}
	}
	// The same minor units in another currency are not this payment's money, also when only the
	// reference names the amount.
	for _, paid := range []sdk.Money{{Amount: 50000, Currency: "USD"}, {Amount: 100, Currency: "INR"}} {
		h.sql(`DELETE FROM jobs WHERE kind = $1`, JobAttemptInquire)
		if err := h.e.ApplyObservation(h.ctx, c, sdk.Observation{Kind: sdk.ObsPayment,
			PaymentRef: &sdk.PaymentRef{ProviderReference: a.ProviderReference, Amount: paid},
			Payment:    &sdk.PaymentObservation{State: sdk.AttemptSucceeded, Source: sdk.SourceWebhook, ProviderOrderID: "order_ours", ObservedAt: time.Now()}}); err != nil {
			t.Fatal(err)
		}
		if p := h.get(o.ID); p.Status != "requires_customer_action" || inquiries() != 1 {
			t.Fatalf("webhook paying %+v: payment %s, %d inquiries", paid, p.Status, inquiries())
		}
	}
	webhook(sdk.AttemptSucceeded, "order_ours", 50000)
	if p := h.get(o.ID); p.Status != "succeeded" || p.AmountCaptured != 50000 {
		t.Fatalf("the real webhook: %s %d", p.Status, p.AmountCaptured)
	}
}
