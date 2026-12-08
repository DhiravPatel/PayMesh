package subscriptions

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/idempotency"
)

// Found by the code review of December 2026.

// A billing job that failed for good does not block the next one.
func TestDeadJobDoesNotStopBilling(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.must(h.svc.Sweep(h.ctx))
	h.system(`UPDATE jobs SET failed_at=now() WHERE unique_key=$1`, JobBill+":"+id)
	h.wait(10 * time.Minute)
	h.debits(1)
}

// The retry is overdue when the next period begins: one debit, never two.
func TestOverdueRetry(t *testing.T) {
	for name, stop := range map[string]func(h *harness, id string){
		"outage": func(h *harness, _ string) { h.now.Add(int64(40 * day)) },
		"mandate paused": func(h *harness, id string) {
			h.setMandate(h.get(id), sdk.MandatePaused)
			h.wait(40 * day)
			h.setMandate(h.get(id), sdk.MandateActive)
		},
		"merchant paused": func(h *harness, id string) {
			h.call(200, "POST", "/v1/subscriptions/"+id+"/pause", "{}")
			h.wait(40 * day)
			h.call(200, "POST", "/v1/subscriptions/"+id+"/resume", "{}")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			id, c := h.failed(sdk.FailInsufficientFunds)
			h.p.result = ok
			stop(h, id)
			h.run()
			h.debits(1)
			h.status(id, StatusUnpaid)
			h.call(200, "POST", "/v1/subscriptions/"+id+"/charges/"+c.ID+"/retry", "{}")
			h.debits(2)
			h.status(id, StatusActive)
		})
	}
}

// The process died after the payment was created and before it was sent.
func TestDebitCreatedButNotSent(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	_, err := h.d.Pool.Exec(h.ctx, `CREATE FUNCTION boom() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'boom'; END $$`)
	h.must(err)
	_, err = h.d.Pool.Exec(h.ctx, `CREATE TRIGGER boom BEFORE INSERT ON payment_attempts FOR EACH ROW EXECUTE FUNCTION boom()`)
	h.must(err)
	_ = h.svc.Bill(h.ctx, h.sc, id)
	h.debits(0)
	_, err = h.d.Pool.Exec(h.ctx, `DROP TRIGGER boom ON payment_attempts`)
	h.must(err)
	h.wait(10 * time.Minute)
	h.debits(1)
	if c := h.charges(id)[0]; c.Status != ChargePaid {
		t.Fatalf("%+v", c)
	}
}

// Nobody can find out what happened to a debit: the merchant gets to decide.
func TestStuckDebit(t *testing.T) {
	h := newHarness(t)
	h.p.result, h.p.later = processing, processing
	id := h.subscribe("")
	h.run()
	c := h.charges(id)[0]
	h.must(h.svc.GiveUp(h.ctx))
	h.status(id, StatusActive)
	h.system(`UPDATE payments SET outcome_uncertain=true WHERE id=$1`, c.PaymentID)
	h.system(`UPDATE payment_attempts SET manual_review=true WHERE payment_id=$1`, c.PaymentID)
	h.must(h.svc.GiveUp(h.ctx))
	h.status(id, StatusUnpaid)
	path := "/v1/subscriptions/" + id + "/charges/" + c.ID
	h.call(409, "POST", path+"/retry", "{}")
	h.call(200, "POST", path+"/void", "{}")
	h.status(id, StatusActive)
}

func TestPlannedCancellationWhilePaused(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	h.run()
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", `{"at_period_end":true}`)
	h.setMandate(h.get(id), sdk.MandatePaused)
	h.wait(32 * day)
	h.status(id, StatusCancelled)
}

// The customer was told that nothing more is taken: a declined payment is not tried again.
func TestNoRetryAfterCustomerCancelled(t *testing.T) {
	h := newHarness(t)
	h.p.result = processing
	id := h.subscribe("")
	h.run()
	h.post(id, "cancel", "later", h.e.PageToken(id))
	h.resolve(h.charges(id)[0].PaymentID, declined(sdk.FailInsufficientFunds))
	h.status(id, StatusCancelled)
	h.wait(5 * day)
	h.debits(1)

	// The last period of a fixed term failed: they can still cancel.
	h.p.result = declined(sdk.FailInsufficientFunds)
	id = h.subscribe(`,"total_cycles":1`)
	h.run()
	h.has(h.visit(id), "Cancel subscription")
	h.post(id, "cancel", "now", h.e.PageToken(id))
	h.wait(5 * day)
	h.debits(2)
}

// The customer has a payment page open and cancels: the link is closed and the payment is cancelled.
func TestCancelWhilePaying(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailInsufficientFunds)
	h.p.checkout = waiting
	session := h.start(c.PayURL)
	h.must(h.pay(session))
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", "{}")
	if w := h.open("GET", c.PayURL); w.Code != http.StatusGone {
		t.Fatalf("link of a cancelled subscription: %d", w.Code)
	}
	var n int
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind=$1`, JobClosePayment).Scan(&n)
	}))
	if n != 1 {
		t.Fatalf("%d jobs to cancel the payment", n)
	}
}

// A plan name in Hindi is longer in bytes than in characters.
func TestLongPlanName(t *testing.T) {
	h := newHarness(t)
	h.plan = h.call(201, "POST", "/v1/plans", fmt.Sprintf(`{"name":%q,"amount":49900,"currency":"INR","frequency":"monthly"}`, strings.Repeat("\u0938", 99)))["id"].(string)
	id := h.subscribe("")
	h.run()
	h.debits(1)
	h.status(id, StatusActive)
}

// Only those who may cancel get the link that cancels.
func TestManageURLNeedsWriteScope(t *testing.T) {
	h := newHarness(t)
	id := h.subscribe("")
	p := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: h.sc.TenantID, Environment: h.sc.Environment, Scopes: []string{auth.ScopeMandatesRead}}
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/subscriptions/"+id, nil).WithContext(httpx.WithPrincipal(h.ctx, p)))
	if w.Code != 200 || strings.Contains(w.Body.String(), "manage_url") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if h.get(id)["manage_url"] == nil {
		t.Fatal("no manage_url with the write scope")
	}
}

// UPI cycles are counted in India, whatever the account's time zone.
func TestUPIDatesInIndia(t *testing.T) {
	h := newHarness(t)
	h.system(`UPDATE tenants SET timezone='UTC' WHERE id=$1`, h.sc.TenantID)
	h.e.Tenants.Invalidate(h.sc.TenantID)
	id := h.subscribe("")
	var zone string
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT timezone FROM subscriptions WHERE id=$1`, id).Scan(&zone)
	}))
	if zone != "Asia/Kolkata" {
		t.Fatalf("time zone %s", zone)
	}
}

// A request repeated with its Idempotency-Key finds the subscription instead of making a second one.
func TestCreateIsTiedToItsKey(t *testing.T) {
	h := newHarness(t)
	store := &idempotency.Store{DB: h.d, Retention: time.Hour}
	begin := func() idempotency.Result {
		t.Helper()
		res, err := store.Begin(h.ctx, h.sc, "key-1", "POST", "/v1/subscriptions", []byte("hash"))
		h.must(err)
		return res
	}
	begin()
	old := h.ctx
	h.ctx = idempotency.WithKey(old, "key-1")
	id := h.call(201, "POST", "/v1/subscriptions", `{"customer_id":"`+h.customer+`","plan_id":"`+h.plan+`","method":{"type":"upi"}}`)["id"]
	h.ctx = old
	// The answer got lost: the key is released, as after a 5xx or a client that hung up.
	h.must(store.Release(h.ctx, h.sc, "key-1"))
	h.must(store.Unlock(h.ctx, h.sc, "key-1"))
	if res := begin(); res.Outcome != idempotency.Resume || res.ResourceID != id {
		t.Fatalf("%+v, want to resume %v", res, id)
	}
}
