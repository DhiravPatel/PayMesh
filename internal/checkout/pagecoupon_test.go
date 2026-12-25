package checkout

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// coupon adds a coupon of the test tenant: percent (basis points) or an amount in INR off. set
// changes it afterwards, such as "max_redemptions = 1".
func (h *harness) coupon(code string, percent int, amount int64, set ...string) string {
	h.t.Helper()
	id := ids.New(ids.Coupon)
	var p, a, cur any
	if percent > 0 {
		p = percent
	} else {
		a, cur = amount, "INR"
	}
	h.exec(`INSERT INTO coupons (id, tenant_id, environment, code, name, duration, applies_to, percent_off, amount_off, currency)
		VALUES ($1, $2, $3, $4, 'Offer', 'once', '{payment_pages}', $5, $6, $7)`, id, h.s.TenantID, h.s.Environment, code, p, a, cur)
	for _, e := range set {
		h.exec(`UPDATE coupons SET `+e+` WHERE id = $1`, id)
	}
	return id
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, q, args...)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) count(q string, args ...any) (n int) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error { return tx.QueryRow(h.ctx, q, args...).Scan(&n) }); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// A discount code takes its percentage off the order's total: "Apply" shows it without ordering,
// the session is for the total after it, the order records it, its use is counted when the order
// is paid, and the invoice has a discount line.
func TestPaymentPageCoupon(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{Email: askRequired},
		Items: []PageItemInput{{Name: "Place", Amount: 150000, MaxQuantity: nint(4), Required: true}}})
	if !p.AllowCoupons {
		t.Fatal("allow_coupons not saved")
	}
	cpn := h.coupon("SAVE10", 1000, 0)
	place := "qty_" + p.Items[0].ID
	if w := h.open("/page/" + p.Slug); !strings.Contains(w.Body.String(), `name="coupon"`) {
		t.Fatal("no discount code field")
	}
	// Apply: the page again, with the discount and nothing ordered.
	_, code, body := h.order(p, url.Values{place: {"2"}, "coupon": {" save10 "}, "apply": {"1"}})
	if strings.Contains(body, "Enter your email") {
		t.Error("Apply complains about details the customer has not filled in yet")
	}
	if code != http.StatusOK || !strings.Contains(body, "Discount (SAVE10)") || !strings.Contains(body, "−₹300.00") || !strings.Contains(body, `data-percent="1000"`) {
		t.Fatalf("apply: %d %s", code, body)
	}
	if n := h.count(`SELECT count(*) FROM payment_page_orders`); n != 0 {
		t.Fatalf("apply made %d orders", n)
	}
	for c, want := range map[string]string{"NOPE": "not valid", "": "Enter a discount code."} {
		if _, code, body := h.order(p, url.Values{place: {"1"}, "coupon": {c}, "apply": {"1"}}); code != 422 || !strings.Contains(body, want) {
			t.Errorf("code %q: %d, want %q", c, code, want)
		}
	}
	cs, code, body := h.order(p, url.Values{place: {"2"}, "coupon": {"save10"}, "email": {"asha@example.com"}})
	if code != http.StatusSeeOther {
		t.Fatalf("order: %d %s", code, body)
	}
	if got := h.session(cs); got.Amount != 270000 {
		t.Fatalf("session amount %d", got.Amount)
	}
	_, list := h.orders("/v1/payment_page_orders", "payments:read")
	if len(list) != 1 || list[0].Amount != 270000 || list[0].Discount == nil || *list[0].Discount != (OrderDiscount{CouponID: cpn, Code: "SAVE10", Amount: 30000}) {
		t.Fatalf("order %+v", list)
	}
	if n := h.count(`SELECT times_redeemed FROM coupons WHERE id = $1`, cpn); n != 0 {
		t.Fatalf("counted before it was paid: %d", n)
	}
	h.sim2(t, cs, "approve")
	if n := h.count(`SELECT times_redeemed FROM coupons WHERE id = $1`, cpn); n != 1 {
		t.Fatalf("times_redeemed %d", n)
	}
	if got := h.page(p.ID); got.AmountPaid != 270000 {
		t.Fatalf("amount_paid %d", got.AmountPaid)
	}
	var items []OrderLine
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) (err error) {
		pay := h.session(cs).PaymentID
		items, err = PageItems(h.ctx, tx, h.s, pay)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, it := range items {
		sum += it.Amount
	}
	if len(items) != 2 || items[1].Name != "Discount (SAVE10)" || sum != 270000 {
		t.Fatalf("invoice lines %+v", items)
	}
}

// Codes that cannot be used say why, next to the field; a page that does not accept codes ignores one.
func TestPaymentPageCouponRefused(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 10000}}})
	h.coupon("OFF", 500, 0, "active = false")
	h.coupon("SUBS", 500, 0, "applies_to = '{subscriptions}'")
	h.coupon("OLD", 500, 0, "redeem_by = now() - interval '1 day'")
	h.coupon("USED", 500, 0, "max_redemptions = 2", "times_redeemed = 2")
	h.coupon("USD5", 0, 500, "currency = 'USD'")
	h.coupon("ALL", 10000, 0)
	h.coupon("BIG", 0, 20000)
	for code, want := range map[string]string{"OFF": "not valid", "SUBS": "not valid", "OLD": "expired", "USED": "used up",
		"USD5": "payments in USD", "ALL": "cannot be used for this order", "BIG": "cannot be used for this order"} {
		if _, status, body := h.order(p, url.Values{"coupon": {code}}); status != 422 || !strings.Contains(body, want) {
			t.Errorf("%s: %d, want %q", code, status, want)
		}
	}
	if n := h.count(`SELECT count(*) FROM payment_page_orders`); n != 0 {
		t.Fatalf("%d orders with refused codes", n)
	}
	plain := h.newPage(CreatePageParams{CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 10000}}})
	h.coupon("FIVE", 500, 0)
	cs, status, _ := h.order(plain, url.Values{"coupon": {"FIVE"}})
	if status != http.StatusSeeOther || h.session(cs).Amount != 10000 {
		t.Fatalf("a page without codes: %d", status)
	}
	if w := h.open("/page/" + plain.Slug); strings.Contains(w.Body.String(), `name="coupon"`) {
		t.Fatal("a page without codes asks for one")
	}
}

// A coupon that may be used once cannot be used twice by customers paying at the same moment, and
// a payment that succeeds after it was used up is not counted beyond its limit.
func TestPaymentPageCouponOnce(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 10000}}})
	cpn := h.coupon("ONCE", 0, 1000, "max_redemptions = 1")
	var sessions []string
	for range 4 {
		cs, status, body := h.order(p, url.Values{"coupon": {"once"}})
		if status != http.StatusSeeOther {
			t.Fatalf("order: %d %s", status, body)
		}
		sessions = append(sessions, cs)
	}
	// Both payments must wait for the coupon, which this transaction holds, and then go one after the
	// other: the second sees the first one's hold.
	release := h.holdRow(`SELECT 1 FROM coupons WHERE id = $1 FOR UPDATE`, cpn)
	started := make([]string, len(sessions))
	var wg sync.WaitGroup
	for i, cs := range sessions[:2] {
		wg.Go(func() {
			ps, err := h.svc.Pay(h.ctx, h.s, cs, upiMethod("intent", ""), PayOptions{})
			switch {
			case err == nil:
				started[i] = ps.Payment.ID
			case !isParam(err, "coupon"):
				t.Errorf("payment %d: %v", i, err)
			}
		})
	}
	h.waitLockWaiters(2)
	release()
	wg.Wait()
	var running []string
	for _, id := range started {
		if id != "" {
			running = append(running, id)
		}
	}
	if len(running) != 1 {
		t.Fatalf("%d payments started with a coupon for one", len(running))
	}
	if _, status, body := h.order(p, url.Values{"coupon": {"ONCE"}, "apply": {"1"}}); status != 422 || !strings.Contains(body, "used up") {
		t.Fatalf("while held: %d", status)
	}
	// The checkout page says why the others cannot pay.
	h.sim(running[0], "approve")
	if n := h.count(`SELECT times_redeemed FROM coupons WHERE id = $1`, cpn); n != 1 {
		t.Fatalf("times_redeemed %d", n)
	}
	// Used up meanwhile: the payment's success is kept, the count stays within the limit.
	h.exec(`UPDATE coupons SET max_redemptions = 2, times_redeemed = 1 WHERE id = $1`, cpn)
	late := ""
	for i, id := range started {
		if id == "" {
			ps, err := h.svc.Pay(h.ctx, h.s, sessions[i], upiMethod("intent", ""), PayOptions{})
			if err != nil {
				t.Fatal(err)
			}
			late = ps.Payment.ID
			break
		}
	}
	h.exec(`UPDATE coupons SET times_redeemed = 2 WHERE id = $1`, cpn)
	h.sim(late, "approve")
	if n := h.count(`SELECT times_redeemed FROM coupons WHERE id = $1`, cpn); n != 2 {
		t.Fatalf("times_redeemed %d beyond max_redemptions", n)
	}
	if n := h.count(`SELECT count(*) FROM payment_page_orders WHERE status = 'paid'`); n != 2 {
		t.Fatalf("%d paid orders", n)
	}
}

// holdRow locks one row in another transaction until the returned release is called (also at the
// end of the test), so that concurrent payments must queue behind it.
func (h *harness) holdRow(query string, args ...any) (release func()) {
	h.t.Helper()
	held, done := make(chan struct{}), make(chan struct{})
	go func() {
		_ = h.d.System(h.ctx, func(tx db.Tx) error {
			if _, err := tx.Exec(h.ctx, query, args...); err != nil {
				return err
			}
			close(held)
			<-done
			return nil
		})
	}()
	<-held
	var once sync.Once
	release = func() { once.Do(func() { close(done) }) }
	h.t.Cleanup(release)
	return release
}

// Discount codes cannot be guessed one request at a time: after a budget of wrong codes the page
// stops checking the client's codes, valid ones too (otherwise its answers still tell), and
// starts again as the budget refills. Buyers can still order without a code.
func TestPaymentPageCodeGuessing(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{AllowCoupons: true, CustomerFields: &CustomerFields{}, Items: []PageItemInput{{Name: "Fee", Amount: 10000}}})
	h.coupon("SAVE20", 2000, 0)
	for i := range clientCodeBurst {
		if _, status, body := h.order(p, url.Values{"coupon": {fmt.Sprintf("GUESS%d", i)}}); status != 422 || !strings.Contains(body, "not valid") {
			t.Fatalf("guess %d: %d", i, status)
		}
	}
	if _, status, body := h.order(p, url.Values{"coupon": {"SAVE20"}}); status != 422 || !strings.Contains(body, "Too many wrong discount codes") {
		t.Fatalf("a valid code after the budget is spent: %d", status)
	}
	if cs, status, _ := h.order(p, url.Values{}); status != http.StatusSeeOther || h.session(cs).Amount != 10000 {
		t.Fatalf("an order without a code: %d", status)
	}
	h.offset.Add(int64(2 * clientCodeEvery))
	if cs, status, _ := h.order(p, url.Values{"coupon": {"SAVE20"}}); status != http.StatusSeeOther || h.session(cs).Amount != 8000 {
		t.Fatalf("the valid code once the budget refilled: %d", status)
	}
}

func TestCodeGuardRefills(t *testing.T) {
	g := newCodeGuard()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	for range clientCodeBurst {
		if !g.reserve("t", "a", now) {
			t.Fatal("closed early")
		}
	}
	if g.reserve("t", "a", now) || !g.reserve("t", "b", now) || !g.reserve("u", "a", now) {
		t.Fatal("the budget is per account and client")
	}
	if !g.reserve("t", "a", now.Add(clientCodeEvery)) {
		t.Fatal("no refill")
	}
	// A valid code gives its guess back.
	g.refund("t", "a", now.Add(clientCodeEvery))
	if !g.reserve("t", "a", now.Add(clientCodeEvery)) || g.reserve("t", "a", now.Add(clientCodeEvery)) {
		t.Fatal("refund")
	}
	// The account's backstop stops guesses from every client.
	g2 := newCodeGuard()
	for i := range tenantCodeBurst {
		if !g2.reserve("t", fmt.Sprint(i), now) {
			t.Fatalf("closed early at %d", i)
		}
	}
	if g2.reserve("t", "fresh", now) {
		t.Fatal("no account-wide backstop")
	}
}
