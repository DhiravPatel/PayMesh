package payments

import (
	"strings"
	"sync"
	"testing"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
)

// refundAs creates a refund as actor with a rolling limit and returns the API error code ("" on
// success).
func (h *harness) refundAs(paymentID, actor string, amount int64, limit *int64) (string, *apierr.Error) {
	h.t.Helper()
	_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: paymentID, Amount: &amount, ActorID: actor, RefundLimit: limit})
	if err == nil {
		return "", nil
	}
	ae, ok := apierr.As(err)
	if !ok {
		h.t.Fatalf("refund %d as %s: %v", amount, actor, err)
	}
	return ae.Code, ae
}

func (h *harness) execSystem(sql string, args ...any) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, sql, args...)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

// A-7 / C-3 (09 §9.3, §9.4): a per-actor refund limit is a rolling 24-hour cap across payments,
// so splitting a refund into pieces under the limit does not get around it. Failed and
// cancelled refunds, refunds older than 24 hours and other actors' refunds do not count.
func TestActorRefundLimitIsRolling24Hours(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	p1, p2 := h.succeededCard(10000), h.succeededCard(10000)
	limit := int64(3000)
	const support = "usr_support_limit"

	if code, ae := h.refundAs(p1.ID, support, 3001, &limit); code != "permission_denied" || !strings.Contains(ae.Message, "24 hours") {
		t.Fatalf("single refund above the limit: %q %v", code, ae)
	}
	for i, p := range []*Object{p1, p2, p1} {
		if code, ae := h.refundAs(p.ID, support, 1000, &limit); code != "" {
			t.Fatalf("split refund %d within the limit: %s %v", i, code, ae)
		}
	}
	code, ae := h.refundAs(p2.ID, support, 1, &limit)
	if code != "permission_denied" || !strings.Contains(ae.Message, "per 24 hours") || ae.Details["refunded_in_window"] != int64(3000) {
		t.Fatalf("split refunds above the limit: %q %v %v", code, ae, ae.Details)
	}
	// The cap is per actor; actors without a limit are not bounded.
	if code, _ := h.refundAs(p2.ID, "usr_other_support", 1000, &limit); code != "" {
		t.Fatalf("another support user: %s", code)
	}
	if code, _ := h.refundAs(p2.ID, "usr_finance", 5000, nil); code != "" {
		t.Fatalf("actor without a limit: %s", code)
	}
	// A failed refund holds no money and no longer counts.
	h.execSystem(`UPDATE refunds SET status = 'failed' WHERE id = (SELECT id FROM refunds WHERE created_by = $1 ORDER BY created_at LIMIT 1)`, support)
	if code, _ := h.refundAs(p1.ID, support, 1000, &limit); code != "" {
		t.Fatalf("refund after one failed: %s", code)
	}
	if code, _ := h.refundAs(p1.ID, support, 1, &limit); code != "permission_denied" {
		t.Fatalf("refund above the limit again: %s", code)
	}
	// Refunds older than 24 hours leave the window.
	h.execSystem(`UPDATE refunds SET created_at = now() - interval '25 hours' WHERE created_by = $1`, support)
	if code, _ := h.refundAs(p1.ID, support, 3000, &limit); code != "" {
		t.Fatalf("refund after the window passed: %s", code)
	}
}

// The payment row lock covers one payment only: parallel refunds by one actor on two payments
// must still fit the actor's cap exactly (advisory lock per actor). Run with -race.
func TestActorRefundLimitParallelAcrossPayments(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	pays := []*Object{h.succeededCard(10000), h.succeededCard(10000)}
	const limit, each, n = int64(2500), int64(500), 20 // 20 × 500 = 10000 > 2500
	const actor = "key_parallel_limit"
	lim := limit

	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	var unexpected []error
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			amt := each
			_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: pays[i%2].ID, Amount: &amt, ActorID: actor, RefundLimit: &lim})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				accepted++
				return
			}
			if ae, ok := apierr.As(err); ok && ae.Code == "permission_denied" {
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
	if want := int(limit / each); accepted != want {
		t.Fatalf("accepted %d refunds, want exactly %d", accepted, want)
	}
	var total int64
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT coalesce(sum(amount),0) FROM refunds WHERE created_by = $1`, actor).Scan(&total)
	}); err != nil {
		t.Fatal(err)
	}
	if total != limit {
		t.Fatalf("refunded %d by %s, want the cap %d", total, actor, limit)
	}
}

// 09 §9.4 "refunds above threshold": the re-authentication threshold applies to the actor's
// refunds of the last 24 hours plus this one, so small refunds cannot add up past it unseen.
func TestRefundReauthThresholdCountsRollingTotal(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	p := h.succeededCard(10000)
	refund := func(amount int64, reauthenticated bool) string {
		_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: p.ID, Amount: &amount, ActorID: "usr_threshold",
			ReauthThreshold: 1500, Reauthenticated: reauthenticated})
		if err == nil {
			return ""
		}
		ae, _ := apierr.As(err)
		if ae == nil {
			t.Fatal(err)
		}
		return ae.Code
	}
	if code := refund(2000, false); code != "reauthentication_required" {
		t.Fatalf("single refund above the threshold: %q", code)
	}
	if code := refund(1000, false); code != "" {
		t.Fatalf("refund below the threshold: %q", code)
	}
	if code := refund(600, false); code != "reauthentication_required" {
		t.Fatalf("split refunds above the threshold: %q", code)
	}
	if code := refund(600, true); code != "" {
		t.Fatalf("re-authenticated refund: %q", code)
	}
}

// The refund limit is one budget in minor units whatever the currency: refunds the actor made in
// another currency count too, so a second currency gets no fresh budget, and neither does the
// re-authentication threshold.
func TestActorRefundLimitIsOneBudgetAcrossCurrencies(t *testing.T) {
	h := newHarness(t)
	h.addConn(0, nil)
	p1, p2 := h.succeededCard(10000), h.succeededCard(10000)
	limit := int64(3000)
	const actor = "key_multi_currency_limit"

	if code, ae := h.refundAs(p1.ID, actor, 2000, &limit); code != "" {
		t.Fatalf("first refund: %s %v", code, ae)
	}
	// As if that refund had been of a payment in another currency.
	h.execSystem(`UPDATE refunds SET currency = 'USD' WHERE created_by = $1`, actor)
	code, ae := h.refundAs(p2.ID, actor, 1001, &limit)
	if code != "permission_denied" || ae.Details["refunded_in_window"] != int64(2000) {
		t.Fatalf("refund in a second currency past the shared budget: %q %v", code, ae)
	}
	if code, ae := h.refundAs(p2.ID, actor, 1000, &limit); code != "" {
		t.Fatalf("refund within what is left of the budget: %s %v", code, ae)
	}

	const reauthActor = "usr_multi_currency_reauth"
	amount := int64(1000)
	if _, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: p1.ID, Amount: &amount, ActorID: reauthActor,
		ReauthThreshold: 1500}); err != nil {
		t.Fatal(err)
	}
	h.execSystem(`UPDATE refunds SET currency = 'USD' WHERE created_by = $1`, reauthActor)
	_, err := h.e.CreateRefund(h.ctx, h.s, RefundParams{PaymentID: p2.ID, Amount: &amount, ActorID: reauthActor, ReauthThreshold: 1500})
	if ae, ok := apierr.As(err); !ok || ae.Code != "reauthentication_required" {
		t.Fatalf("threshold in a second currency: %v", err)
	}
}
