package subscriptions

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/checkout"
	"github.com/paymesh/paymesh/internal/db"
)

var waiting = sdk.PaymentObservation{State: sdk.AttemptRequiresAction, NextAction: &sdk.NextAction{Type: sdk.NextActionUPIIntent,
	UPIIntent: &sdk.UPIIntentAction{IntentURL: "upi://pay?pa=shop@bank&am=499.00"}}}

// open visits the pay link of a charge: GET (the landing page) and POST (start).
func (h *harness) open(method, payURL string) *httptest.ResponseRecorder {
	h.t.Helper()
	u, err := url.Parse(payURL)
	h.must(err)
	r := httptest.NewRequest(method, "http://localhost:8080"+u.Path, nil)
	r.Header.Set("Origin", "http://localhost:8080")
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	return w
}

// start opens the link and returns the checkout session it created.
func (h *harness) start(payURL string) string {
	h.t.Helper()
	w := h.open("POST", payURL)
	u, err := url.Parse(w.Header().Get("Location"))
	h.must(err)
	id := strings.TrimPrefix(u.Path, "/checkout/")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(id, "cs_") {
		h.t.Fatalf("start: %d to %s %s", w.Code, u.Path, w.Body)
	}
	return id
}

func (h *harness) pay(session string) error {
	_, err := h.co.Pay(h.ctx, h.sc, session, &sdk.PaymentMethod{Type: sdk.MethodUPI, UPI: &sdk.UPIMethod{Flow: "intent"}}, checkout.PayOptions{})
	return err
}

func (h *harness) paymentOf(session string) (id string) {
	h.t.Helper()
	h.must(h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT payment_id FROM checkout_sessions WHERE id=$1`, session).Scan(&id)
	}))
	return id
}

func (h *harness) customerPayments(want int) {
	h.t.Helper()
	h.p.mu.Lock()
	defer h.p.mu.Unlock()
	if h.p.paid != want {
		h.t.Fatalf("%d customer payments at the provider, want %d", h.p.paid, want)
	}
}

// failed is a subscription whose first debit was declined.
func (h *harness) failed(code sdk.FailureCode) (string, *Charge) {
	h.t.Helper()
	h.p.result = declined(code)
	id := h.subscribe("")
	h.run()
	c := h.charges(id)[0]
	if c.PayURL == "" {
		h.t.Fatalf("no pay_url: %+v", c)
	}
	return id, c
}

func TestCustomerPays(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailExpiredCard) // not retried
	h.status(id, StatusUnpaid)
	if w := h.open("GET", c.PayURL); w.Code != 200 || !strings.Contains(w.Body.String(), "499.00") {
		t.Fatalf("landing: %d %s", w.Code, w.Body)
	}
	h.p.checkout = ok
	h.must(h.pay(h.start(c.PayURL)))
	h.customerPayments(1)
	h.debits(1)
	h.status(id, StatusActive)
	got := h.charges(id)[0]
	if got.Status != ChargePaid || got.PayURL != "" || got.PaymentID == c.PaymentID {
		t.Fatalf("charge %+v", got)
	}
	if ev := h.events(c.ID); ev != "failed paid" {
		t.Fatalf("events %q", ev)
	}
	if w := h.open("GET", c.PayURL); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "already paid") {
		t.Fatalf("paid link: %d", w.Code)
	}
	if w := h.open("POST", c.PayURL); w.Code != http.StatusGone {
		t.Fatalf("paid link: %d", w.Code)
	}
}

// A retry waits while the customer is paying, and the merchant cannot retry or void meanwhile.
func TestRetryWaitsForCustomer(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailInsufficientFunds)
	h.p.checkout = waiting
	first, second := h.start(c.PayURL), h.start(c.PayURL)
	h.must(h.pay(first))
	if err := h.pay(second); err == nil { // the test account allows repeated order ids
		t.Fatal("two payments for one charge")
	}
	h.customerPayments(1)
	if w := h.open("POST", c.PayURL); w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "/checkout/pay/pay_") {
		t.Fatalf("the link does not lead to the started payment: %d %s", w.Code, w.Header().Get("Location"))
	}
	path := "/v1/subscriptions/" + id + "/charges/" + c.ID
	h.call(409, "POST", path+"/retry", "{}")
	h.call(409, "POST", path+"/void", "{}")
	h.p.result = ok
	h.wait(25 * time.Hour)
	h.debits(1)

	paymentID := h.paymentOf(first)
	h.resolve(paymentID, declined(sdk.FailUPICustomerDeclined))
	h.wait(time.Hour)
	h.debits(2)
	h.status(id, StatusActive)
	// The customer's page is paid after all: the merchant must refund one of the two.
	h.resolve(paymentID, ok)
	if got := h.charges(id)[0]; got.DuplicatePaymentID != paymentID || got.Status != ChargePaid {
		t.Fatalf("second payment: %+v", got)
	}
	if ev := h.events(c.ID); ev != "failed paid duplicate_payment" {
		t.Fatalf("events %q", ev)
	}
}

// The provider never reports the result of the customer's payment: nobody may charge again.
func TestCustomerPaymentUncertain(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailInsufficientFunds)
	h.p.checkout, h.p.later = processing, processing
	session := h.start(c.PayURL)
	h.must(h.pay(session))
	pid := h.paymentOf(session)
	for range 12 {
		h.wait(day)
		h.system(`UPDATE payments SET next_expiry_check_at = $2 WHERE id=$1 AND status='processing'`, pid, h.svc.now().Add(-time.Minute))
		h.must(h.e.ExpireDue(h.ctx))
	}
	h.debits(1)
	h.status(id, StatusUnpaid)
	got := h.charges(id)[0]
	if got.FailureCode != codeUncertain || got.PayURL != "" || got.PaymentID != pid {
		t.Fatalf("%+v", got)
	}
	h.call(409, "POST", "/v1/subscriptions/"+id+"/charges/"+c.ID+"/retry", "")
	if w := h.open("POST", c.PayURL); w.Code != http.StatusConflict {
		t.Fatalf("link after an unknown result: %d", w.Code)
	}
	h.resolve(pid, ok)
	h.status(id, StatusActive)
	h.customerPayments(1)
}

// A declined customer can try again, in the same session or through the link.
func TestCustomerTriesAgain(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailExpiredCard)
	h.p.checkout = declined(sdk.FailInsufficientFunds)
	session := h.start(c.PayURL)
	_ = h.pay(session)
	_ = h.pay(session)
	h.customerPayments(2)
	h.status(id, StatusUnpaid)
	h.p.checkout = ok
	h.must(h.pay(h.start(c.PayURL)))
	h.customerPayments(3)
	h.status(id, StatusActive)
}

func TestLinkAfterCustomerDeleted(t *testing.T) {
	h := newHarness(t)
	_, c := h.failed(sdk.FailExpiredCard)
	h.must(h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error { _, _, err := h.e.Customers.Erase(h.ctx, tx, h.sc, h.customer); return err }))
	if w := h.open("POST", c.PayURL); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), h.customer) {
		t.Fatalf("link of a deleted customer: %d %s", w.Code, w.Body)
	}
	h.customerPayments(0)
}

func TestLinkClosedDuringDebit(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailInsufficientFunds)
	h.p.checkout = ok
	session := h.start(c.PayURL)
	h.p.result = processing
	h.wait(25 * time.Hour)
	h.debits(2)
	if w := h.open("GET", c.PayURL); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "do not pay again") {
		t.Fatalf("link during a debit: %d", w.Code)
	}
	if err := h.pay(session); err == nil {
		t.Fatal("the customer paid during a debit")
	}
	h.customerPayments(0)
	if got := h.charges(id)[0]; got.PayURL != "" {
		t.Fatalf("pay_url during a debit: %+v", got)
	}
}

func TestLinkClosedAfterCancel(t *testing.T) {
	h := newHarness(t)
	id, c := h.failed(sdk.FailExpiredCard)
	h.call(200, "POST", "/v1/subscriptions/"+id+"/cancel", "{}")
	if w := h.open("GET", c.PayURL); w.Code != http.StatusGone || h.charges(id)[0].PayURL != "" {
		t.Fatalf("link of a cancelled subscription: %d", w.Code)
	}
}

// The customer pays at the moment the retry is due: one of them takes the money, never both.
func TestCustomerAndRetryRace(t *testing.T) {
	h := newHarness(t)
	for i := range 12 {
		id, c := h.failed(sdk.FailInsufficientFunds)
		h.p.mu.Lock()
		h.p.checkout, h.p.result = waiting, processing
		before := len(h.p.debits) + h.p.paid
		h.p.mu.Unlock()
		session := h.start(c.PayURL)
		h.system(`UPDATE subscription_charges SET next_attempt_at=$2 WHERE id=$1`, c.ID, time.Unix(0, h.now.Load()))
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = h.pay(session) }()
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				time.Sleep(time.Duration(i) * 2 * time.Millisecond)
			}
			if err := h.svc.Bill(h.ctx, h.sc, id); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		h.p.mu.Lock()
		n := len(h.p.debits) + h.p.paid - before
		h.p.mu.Unlock()
		if n != 1 {
			t.Fatalf("run %d: %d payments started, want 1", i, n)
		}
	}
}
