package checkout

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// Review 40, defect: the payment hook locked a page's items and then the page (countPageOrder), while
// a change of the page locks the page and then its items. A merchant who saved a page while a payment
// of it succeeded deadlocked with it, which held up the payment for a second.
func TestReview40PageChangeDeadlocksWithPayment(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{Items: []PageItemInput{{Name: "Place", Amount: 10000, Stock: n64(5)}}, CustomerFields: &CustomerFields{}})
	id, code, body := h.order(p, url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("order: %d %s", code, body)
	}
	var wg sync.WaitGroup
	var hookErr error
	err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		if _, err := loadPage(h.ctx, tx, h.s, p.ID, true); err != nil { // as UpdatePage starts
			return err
		}
		wg.Add(1)
		go func() { // the hook of the order's payment
			defer wg.Done()
			hookErr = h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
				cs, err := loadSession(h.ctx, tx, h.s, id, true)
				if err != nil {
					return err
				}
				return h.svc.countPageOrder(h.ctx, tx, cs, &payments.Payment{ID: "pay_dl", Amount: cs.Amount, Status: sm.PaymentSucceeded})
			})
		}()
		h.waitLockWaiters(1)
		// The other side waits for us: waiting for it now would be a deadlock.
		if _, err := tx.Exec(h.ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
			return err
		}
		_, err := tx.Exec(h.ctx, `UPDATE payment_page_items SET name = 'Seat' WHERE page_id = $1 AND tenant_id = $2 AND environment = $3`,
			p.ID, h.s.TenantID, h.s.Environment)
		return err
	})
	wg.Wait()
	if err != nil || hookErr != nil {
		t.Fatalf("change of the page: %v; payment: %v", err, hookErr)
	}
	if got := h.page(p.ID); got.OrdersPaid != 1 || got.Items[0].Sold != 1 || got.Items[0].Name != "Seat" {
		t.Fatalf("page %+v %+v", got, got.Items[0])
	}
}

// Review 40, defect: replaceItems wrote the ids of new items into the caller's items, so when the
// transaction ran again after a deadlock, it refused them as ids the page does not have.
func TestReview40PageChangeRunsAgain(t *testing.T) {
	h := newHarness(t)
	p := h.newPage(CreatePageParams{Items: []PageItemInput{{Name: "Place", Amount: 10000}}})
	items, err := checkItems([]PageItemInput{{ID: p.Items[0].ID, Name: "Place", Amount: 10000}, {Name: "Apron", Amount: 500}})
	if err != nil {
		t.Fatal(err)
	}
	tries := 0
	err = h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		pp, err := loadPage(h.ctx, tx, h.s, p.ID, true)
		if err != nil {
			return err
		}
		if err := replaceItems(h.ctx, tx, h.s, pp, items); err != nil {
			return err
		}
		if tries++; tries == 1 {
			return &pgconn.PgError{Code: "40P01"}
		}
		return nil
	})
	if err != nil || tries != 2 {
		t.Fatalf("after %d tries: %v", tries, err)
	}
	if got := h.page(p.ID); len(got.Items) != 2 || got.Items[1].Name != "Apron" {
		t.Fatalf("items %+v", got.Items)
	}
}

// Review 40, defect: a page was accepted that could never take an order, because what it passes on to
// its checkout sessions was too long for them: a title of 100 letters in Devanagari (300 bytes, where a
// session's description has at most 255), or metadata so full that payment_page_id no longer fits.
func TestReview40PageThatCanTakeNoOrders(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{Title: strings.Repeat("क", 100), Items: []PageItemInput{{Name: "Place", Amount: 10000}}, CustomerFields: &CustomerFields{}})
	id, code, _ := h.order(p, url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("order on a page with a long title: %d", code)
	}
	if d := h.session(id).Description; len(d) > 255 || !strings.HasPrefix(p.Title, d) || d == "" {
		t.Fatalf("description %q", d)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, id, upiMethod("intent", ""), PayOptions{}); err != nil {
		t.Fatal(err)
	}

	full := map[string]string{}
	for i := range 16 {
		full["key_"+string(rune('a'+i))] = strings.Repeat("x", 500)
	}
	full["rest"] = strings.Repeat("x", 8192-16*505-4)
	c := CreatePageParams{Title: "Full", Currency: "INR", Items: []PageItemInput{{Name: "Place", Amount: 10000}}, CustomerFields: &CustomerFields{}, Metadata: full}
	if _, err := h.svc.CreatePage(h.ctx, h.s, c, nil); !isParam(err, "metadata") {
		t.Fatalf("metadata without room for payment_page_id: %v", err)
	}
	full["rest"] = strings.Repeat("x", 8192-16*505-4-len("payment_page_id")-len(p.ID))
	if _, code, _ := h.order(h.newPage(c), url.Values{}); code != http.StatusSeeOther {
		t.Fatalf("order on a page with much metadata: %d", code)
	}
}

// Review 40, defect: the payment hook decrypted what the customer had entered on the page, only to leave
// it out of the event. When it could not (a key that cannot be reached or was lost), a payment that
// had succeeded could not be saved as such.
func TestReview40PaymentNeedsNoCustomerDetails(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	p := h.newPage(CreatePageParams{Items: []PageItemInput{{Name: "Place", Amount: 10000}}, CustomerFields: &CustomerFields{Name: askRequired}})
	id, _, _ := h.order(p, url.Values{"name": {"Asha"}})
	ps, err := h.svc.Pay(h.ctx, h.s, id, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		tag, err := tx.Exec(h.ctx, `UPDATE payment_page_orders SET details_enc = '\x00' WHERE session_id = $1 AND details_enc IS NOT NULL`, id)
		if err == nil && tag.RowsAffected() != 1 {
			err = errors.New("no details")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.sim(ps.Payment.ID, "approve")
	if got := h.page(p.ID); got.OrdersPaid != 1 {
		t.Fatalf("%d orders paid", got.OrdersPaid)
	}
}
