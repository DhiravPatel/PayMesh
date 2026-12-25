package payments

import (
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// succeededCard creates a card payment the sandbox captures synchronously.
func (h *harness) succeededCard(amount int64) *Object {
	h.t.Helper()
	o := h.create(amount, card(), func(p *CreateParams) { p.Scenario = "instant_success" })
	wantStatus(h.t, o, "succeeded")
	if o.AmountCaptured != amount {
		h.t.Fatalf("captured %d, want %d", o.AmountCaptured, amount)
	}
	return o
}

// refundSums returns the PayMesh refund totals of a payment by status, and the sum of the
// provider-side (sandbox) refunds that are not failed.
func (h *harness) refundSums(paymentID string) (byStatus map[string]int64, provider int64) {
	h.t.Helper()
	byStatus = map[string]int64{}
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT status, sum(amount) FROM refunds WHERE payment_id = $1 GROUP BY status`, paymentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			var n int64
			if err := rows.Scan(&s, &n); err != nil {
				return err
			}
			byStatus[s] = n
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.QueryRow(h.ctx, `SELECT coalesce(sum(r.amount),0) FROM sandbox_objects r
			JOIN sandbox_objects p ON p.id = r.parent_id JOIN payment_attempts a ON a.id = p.data->>'attempt_id'
			WHERE r.kind = 'refund' AND r.state <> 'failed' AND a.payment_id = $1`, paymentID).Scan(&provider)
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return byStatus, provider
}

// settleRefunds moves the sandbox clock past refund settlement and asks the provider about
// every open refund of the payment (no webhooks needed).
func (h *harness) settleRefunds(paymentID string) {
	h.t.Helper()
	h.advance(15 * time.Second)
	var ids []string
	err := h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT id FROM refunds WHERE payment_id = $1 AND status IN ('processing','unknown') ORDER BY id`, paymentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := h.e.SyncRefund(h.ctx, h.s, id); err != nil {
			h.t.Fatalf("sync %s: %v", id, err)
		}
	}
}

// TST-RCN-006: concurrent refunds (50 parallel requests totaling > captured) → sum succeeded ≤
// captured. Run with -race.
func TestConcurrentRefundsNeverExceedCaptured(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	const captured, each, n = int64(100000), int64(3000), 50 // 50 × 3000 = 150000 > 100000
	o := h.succeededCard(captured)

	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	var unexpected []error
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			amt := each
			_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt, Reason: "requested_by_customer"})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				accepted++
				return
			}
			if ae, ok := apierr.As(err); ok && (ae.Code == "refund_amount_exceeds_refundable" || ae.Code == "payment_not_refundable") {
				return
			}
			unexpected = append(unexpected, err)
		}()
	}
	close(start)
	wg.Wait()
	if len(unexpected) > 0 {
		t.Fatalf("%d refunds failed with an unexpected error, first: %v", len(unexpected), unexpected[0])
	}
	// Serialised on the payment row: exactly floor(100000/3000) = 33 fit.
	if want := int(captured / each); accepted != want {
		t.Fatalf("accepted %d refunds, want %d", accepted, want)
	}
	p := h.get(o.ID)
	if p.AmountRefunded+p.AmountRefundPending > captured {
		t.Fatalf("INV-02 violated: refunded %d + pending %d > captured %d", p.AmountRefunded, p.AmountRefundPending, captured)
	}

	h.deliverOff.Store(true)
	h.settleRefunds(o.ID)
	by, provider := h.refundSums(o.ID)
	if by["succeeded"] > captured || provider > captured {
		t.Fatalf("succeeded %d, provider-side %d, captured %d", by["succeeded"], provider, captured)
	}
	if by["succeeded"] != int64(accepted)*each || provider != by["succeeded"] {
		t.Fatalf("succeeded %d (by status %v), provider %d, want %d", by["succeeded"], by, provider, int64(accepted)*each)
	}
	p = h.get(o.ID)
	if p.AmountRefunded != by["succeeded"] || p.AmountRefundPending != 0 || p.RefundStatus != "partial" {
		t.Fatalf("payment refunded %d pending %d status %s", p.AmountRefunded, p.AmountRefundPending, p.RefundStatus)
	}
	h.assertRefundBookkeeping()
}

// TST-RCN-007: refund timeout → unknown, reservation held, resolved by GetRefund.
func TestRefundTimeoutUnknownResolvedByInquiry(t *testing.T) {
	h := newHarness(t)
	fp := h.useFaultProvider()
	h.addConn(0, nil)
	h.deliverOff.Store(true) // the resolution must come from GetRefund, not a webhook
	o := h.succeededCard(50000)

	amt := int64(5006) // sandbox …06: the provider accepts, the response is lost (timeout)
	r, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &amt})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != string(sdk.RefundUnknown) {
		t.Fatalf("refund after a timeout: %s, want unknown", r.Status)
	}
	if got := fp.count("create_refund"); got != 1 {
		t.Fatalf("create_refund called %d times, want 1 (an ambiguous refund is never resent)", got)
	}
	// The provider may hold the refund: it can no longer be cancelled (that would release the
	// reservation of money the provider is refunding).
	if _, err := h.e.CancelRefund(h.ctx, h.s, r.ID); err == nil {
		t.Fatal("an unknown refund was cancelled")
	}
	// The reservation is held: the refundable amount excludes the unknown refund.
	p := h.get(o.ID)
	if p.AmountRefundPending != amt || p.AmountRefunded != 0 {
		t.Fatalf("pending %d refunded %d, want the reservation %d held", p.AmountRefundPending, p.AmountRefunded, amt)
	}
	over := 50000 - amt + 1
	_, err = h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &over})
	if ae, ok := apierr.As(err); !ok || ae.Code != "refund_amount_exceeds_refundable" {
		t.Fatalf("refund ignoring the held reservation: %v", err)
	}

	// The refunds poller (cron refunds.poll) asks the provider once the check is due.
	h.advance(15 * time.Second) // the provider settles the accepted refund
	h.e.Now = func() time.Time { return time.Now().Add(time.Minute) }
	if err := h.e.PollRefunds(h.ctx); err != nil {
		t.Fatal(err)
	}
	if fp.count("get_refund") == 0 {
		t.Fatal("the unknown refund was not resolved by GetRefund")
	}
	got, err := h.e.GetRefund(h.ctx, h.s, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != string(sdk.RefundSucceeded) || got.ProviderRefundID == "" {
		t.Fatalf("after inquiry: %s (%q)", got.Status, got.ProviderRefundID)
	}
	p = h.get(o.ID)
	if p.AmountRefunded != amt || p.AmountRefundPending != 0 {
		t.Fatalf("after resolution: refunded %d pending %d", p.AmountRefunded, p.AmountRefundPending)
	}
	if fp.count("create_refund") != 1 { // never resent; the over-refund never reached the provider
		t.Fatalf("create_refund calls %d, want 1", fp.count("create_refund"))
	}
	if evs := h.events(r.ID); count(evs, "refund.succeeded") != 1 || count(evs, "refund.created") != 1 {
		t.Fatalf("refund events %v", evs)
	}
	h.assertRefundBookkeeping()
}

// TST-RCN-008: a disabled connection still processes refunds and status inquiries. Per the
// recorded decision (IMPLEMENTATION_NOTES §10.1, spec 08 §8.1.4) "disabled" for a provider
// switch is disabled_for_new_payments: new payments avoid it, refunds work. A fully `disabled`
// connection refuses new money movement (409 connection_disabled) but still resolves what is in
// flight: payment and refund status inquiries, and webhooks.
func TestDisabledConnectionStillRefundsAndInquires(t *testing.T) {
	h := newHarness(t)
	// Webhooks of the old connection are held for an hour so the inquiry path is observable.
	old := h.addConn(0, map[string]any{"webhook_delay": "1h"})
	paid := h.succeededCard(40000)
	// In flight on the old connection: two UPI collects still processing at the provider
	// (…03: success after 30 s) and a refund the provider is processing.
	collect := func(amount int64) *Object {
		o := h.create(amount, upi("collect", "someone@okbank"), func(p *CreateParams) { p.ExpiresIn = 3 * 3600 })
		if o.Status == "succeeded" || o.ConnectionID != old {
			t.Fatalf("in-flight payment: %s on %s", o.Status, o.ConnectionID)
		}
		return o
	}
	byInquiry, byWebhook := collect(20003), collect(30003)
	amt := int64(1000)
	first, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: paid.ID, Amount: &amt})
	if err != nil || first.Status != string(sdk.RefundProcessing) {
		t.Fatalf("refund before the switch: %+v %v", first, err)
	}

	setStatus := func(status string) {
		t.Helper()
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(h.ctx, `UPDATE provider_connections SET status = $2, disabled_at = now() WHERE id = $1`, old, status)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		h.reg.Invalidate(h.ctx, old)
	}

	// Provider switch: new payments go to the new connection, refunds still use the old one.
	setStatus("disabled_for_new_payments")
	newConn := h.addConn(1, nil)
	if fresh := h.succeededCard(15000); fresh.ConnectionID != newConn {
		t.Fatalf("new payment routed to %s, want %s", fresh.ConnectionID, newConn)
	}
	second, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: paid.ID, Amount: &amt})
	if err != nil {
		t.Fatalf("refund on a disabled_for_new_payments connection: %v", err)
	}
	if second.ConnectionID != old || second.Status != string(sdk.RefundProcessing) {
		t.Fatalf("refund on %s status %s", second.ConnectionID, second.Status)
	}

	// Fully disabled: no new refunds, but everything in flight still resolves.
	setStatus("disabled")
	_, err = h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: paid.ID, Amount: &amt})
	if ae, ok := apierr.As(err); !ok || ae.Code != "connection_disabled" {
		t.Fatalf("refund on a disabled connection: %v", err)
	}
	oldDelivered := func() int {
		return h.num(`SELECT count(*) FROM sandbox_webhooks WHERE connection_id = $1 AND delivered_at IS NOT NULL`, old)
	}
	h.settleRefunds(paid.ID) // refund status inquiries (moves the sandbox clock 15 s)
	h.advance(time.Minute)
	if oldDelivered() != 0 {
		t.Fatal("a held webhook of the old connection was delivered early")
	}
	for _, id := range []string{first.ID, second.ID} {
		r, err := h.e.GetRefund(h.ctx, h.s, id)
		if err != nil || r.Status != string(sdk.RefundSucceeded) {
			t.Fatalf("refund %s on the disabled connection: %+v %v", id, r, err)
		}
	}
	if p := h.get(paid.ID); p.AmountRefunded != 2*amt || p.AmountRefundPending != 0 {
		t.Fatalf("refunded %d pending %d", p.AmountRefunded, p.AmountRefundPending)
	}
	h.inquireAll(byInquiry.ID) // payment status inquiry
	wantStatus(t, h.get(byInquiry.ID), "succeeded")

	// Provider webhooks for the disabled connection are verified and applied.
	wantStatus(t, h.get(byWebhook.ID), "processing")
	h.advance(2 * time.Hour)
	if oldDelivered() == 0 {
		t.Fatal("no webhook of the disabled connection was processed")
	}
	wantStatus(t, h.get(byWebhook.ID), "succeeded")
	h.assertRefundBookkeeping()
}

func count(xs []string, s string) int {
	n := 0
	for _, x := range xs {
		if x == s {
			n++
		}
	}
	return n
}

// assertRefundBookkeeping checks every payment's refund totals against its refunds (the
// INV-02 bookkeeping check of `paymesh verify invariants`, cmd/paymesh/verify.go).
func (h *harness) assertRefundBookkeeping() {
	h.t.Helper()
	n := h.num(`SELECT count(*) FROM payments p
		LEFT JOIN (SELECT r.payment_id,
				sum(r.amount) FILTER (WHERE r.status = 'succeeded') AS refunded,
				sum(r.amount) FILTER (WHERE r.status IN ('pending','processing','unknown')) AS pending
			FROM refunds r JOIN payment_attempts a ON a.id = r.attempt_id
			WHERE NOT a.duplicate_capture AND r.provider_payment_id IS NULL GROUP BY r.payment_id) s ON s.payment_id = p.id
		WHERE p.amount_refunded <> coalesce(s.refunded, 0) OR p.amount_refund_pending <> coalesce(s.pending, 0)`)
	if n != 0 {
		h.t.Fatalf("%d payments whose refund totals do not match their refunds", n)
	}
}

// A refund the provider reverses (succeeded → failed, sandbox …12) gives the amount back to
// the refundable balance, and the bookkeeping stays exact through every refund state.
func TestRefundReversalBookkeeping(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.deliverOff.Store(true)
	o := h.succeededCard(60000)
	for _, amt := range []int64{10012, 5000, 3001} { // reversed later, succeeds, rejected
		a := amt
		if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: o.ID, Amount: &a}); err != nil {
			t.Fatal(err)
		}
		h.assertRefundBookkeeping()
	}
	h.settleRefunds(o.ID)
	h.assertRefundBookkeeping()
	h.advance(2 * time.Minute) // the provider reverses the …12 refund
	var reversedID string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT id FROM refunds WHERE payment_id = $1 AND amount = 10012`, o.ID).Scan(&reversedID)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.SyncRefund(h.ctx, h.s, reversedID); err != nil {
		t.Fatal(err)
	}
	r, err := h.e.GetRefund(h.ctx, h.s, reversedID)
	if err != nil || r.Status != string(sdk.RefundFailed) || !r.Reversed {
		t.Fatalf("reversal: %+v %v", r, err)
	}
	if p := h.get(o.ID); p.AmountRefunded != 5000 || p.AmountRefundPending != 0 {
		t.Fatalf("after reversal: refunded %d pending %d", p.AmountRefunded, p.AmountRefundPending)
	}
	h.assertRefundBookkeeping()
	if evs := h.events(reversedID); count(evs, "refund.reversed") != 1 {
		t.Fatalf("events %v", evs)
	}
}

// A chargeback the merchant lost or accepted gave the customer the money back already: refunding
// it as well would pay twice. An open dispute holds its amount too; a won one gives it back.
func TestNoRefundOfChargedBackMoney(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	h.deliverOff.Store(true)
	dispute := func(o *Object, amount int64, status string) string {
		t.Helper()
		a := h.onlyAttempt(o.ID)
		id := ids.New(ids.Dispute)
		h.sql(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status)
			VALUES ($1,$2,$3,$4,$5,$6,$1,$7,'INR','fraudulent',$8)`, id, h.s.TenantID, h.s.Environment, o.ID, a.ID, a.ConnectionID, amount, status)
		return id
	}
	refund := func(o *Object, amount int64) error {
		t.Helper()
		p := RefundParams{PaymentID: o.ID}
		if amount > 0 {
			p.Amount = &amount
		}
		_, err := h.e.CreateRefund(h.ctx, h.s, p)
		return err
	}

	lost := h.succeededCard(60000)
	dispute(lost, 60000, "lost")
	if ae, ok := apierr.As(refund(lost, 0)); !ok || ae.Code != "payment_not_refundable" || ae.Details["reason"] != "charged_back" {
		t.Fatalf("refund of a lost chargeback: %v", ae)
	}

	part := h.succeededCard(60000)
	dispute(part, 20000, "accepted")
	if ae, ok := apierr.As(refund(part, 40001)); !ok || ae.Code != "refund_amount_exceeds_refundable" {
		t.Fatalf("refund over the part not charged back: %v", ae)
	}
	if err := refund(part, 40000); err != nil {
		t.Fatalf("refund of the rest: %v", err)
	}

	// An early warning (an inquiry) takes no money: refunding then is what the networks advise.
	warned := h.succeededCard(60000)
	dispute(warned, 60000, "warning_needs_response")
	if err := refund(warned, 0); err != nil {
		t.Fatalf("refund under an early warning: %v", err)
	}
	// A dispute reported in another currency (a provider's settlement currency, say) cannot be
	// compared with the charge: it takes the whole charge, or the customer could be paid twice.
	other := h.succeededCard(60000)
	h.sql(`UPDATE disputes SET currency='USD' WHERE id=$1`, dispute(other, 200, "lost"))
	if ae, ok := apierr.As(refund(other, 1)); !ok || ae.Code != "payment_not_refundable" || ae.Details["reason"] != "charged_back" {
		t.Fatalf("refund past a dispute in another currency: %v", ae)
	}
	if ae, ok := apierr.As(refund(other, 0)); !ok || ae.Code != "payment_not_refundable" || ae.Details["reason"] != "charged_back" {
		t.Fatalf("full refund past a dispute in another currency: %v", ae)
	}
	// One that took no money (won) blocks nothing, whatever its currency.
	wonOther := h.succeededCard(60000)
	h.sql(`UPDATE disputes SET currency='USD' WHERE id=$1`, dispute(wonOther, 200, "won"))
	if err := refund(wonOther, 60000); err != nil {
		t.Fatalf("refund past a won dispute in another currency: %v", err)
	}

	open := h.succeededCard(60000)
	d := dispute(open, 60000, "needs_response")
	if err := refund(open, 0); err == nil {
		t.Fatal("refund of an open dispute")
	}
	h.sql(`UPDATE disputes SET status='won' WHERE id=$1`, d)
	if err := refund(open, 0); err != nil {
		t.Fatalf("refund after the dispute was won: %v", err)
	}
	h.assertRefundBookkeeping()
}

// A suspended account takes no new payments or mandates, whatever starts them (its API keys
// stop already; hosted pages call the engine directly). Debits of approved mandates go on.
func TestSuspendedAccountTakesNoPayments(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	open := h.create(5000, upi("intent", ""))
	h.sql(`UPDATE tenants SET status = 'suspended' WHERE id = $1`, h.s.TenantID)
	h.e.Tenants.Invalidate(h.s.TenantID)
	refused := func(what string, err error) {
		t.Helper()
		if ae, ok := apierr.As(err); !ok || ae.Code != "permission_denied" {
			t.Fatalf("%s for a suspended account: %v", what, err)
		}
	}
	_, err := h.e.Create(h.ctx, h.s, h.createParams(5000, card()))
	refused("payment", err)
	_, err = h.e.Confirm(h.ctx, h.s, open.ID, ConfirmParams{})
	refused("confirm", err)
	_, err = h.newMandate()
	refused("mandate", err)
	h.sql(`UPDATE tenants SET status = 'active' WHERE id = $1`, h.s.TenantID)
	h.e.Tenants.Invalidate(h.s.TenantID)
	if _, err := h.e.Create(h.ctx, h.s, h.createParams(5000, card())); err != nil {
		t.Fatalf("payment after the suspension ended: %v", err)
	}
}
