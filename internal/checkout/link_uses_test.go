package checkout

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/payments"
)

// A max_uses=1 link: sessions opened before the link completed cannot be paid afterwards
// (the hook expires the unpaid ones and Pay refuses), while a payment already in flight may
// finish (the documented overshoot). A deactivated link's open sessions refuse new payments.
func TestPaymentLinkMaxUsesClosesEarlierSessions(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	one := 1
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR", MaxUses: &one}, nil)
	if err != nil {
		t.Fatal(err)
	}
	open := func(link *LinkObject) (id, secret string) {
		t.Helper()
		u, _ := url.Parse(link.URL)
		w := h.do("POST", u.Path, nil, nil)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("start: %d %s", w.Code, w.Body)
		}
		loc, _ := url.Parse(w.Header().Get("Location"))
		return strings.TrimPrefix(loc.Path, "/checkout/"), loc.Query().Get("client_secret")
	}
	closed := func(err error) bool {
		ae, ok := apierr.As(err)
		return ok && ae.Code == "checkout_session_closed"
	}
	first, _ := open(l)
	idle, idleSecret := open(l)
	inFlight, _ := open(l)

	pf, err := h.svc.Pay(h.ctx, h.s, inFlight, upiMethod("intent", ""), PayOptions{})
	if err != nil || pf.Payment == nil || pf.Payment.Status != "requires_customer_action" {
		t.Fatalf("in-flight session: %+v %v", pf, err)
	}
	p1, err := h.svc.Pay(h.ctx, h.s, first, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.sim(p1.Payment.ID, "approve")
	if got, _ := h.svc.GetLink(h.ctx, h.s, l.ID); got.Uses != 1 || got.Status != LinkCompleted {
		t.Fatalf("link after the first payment: %+v", got)
	}

	// The unpaid session opened earlier is expired and cannot be paid.
	if got := h.session(idle); got.Status != StatusExpired {
		t.Fatalf("idle session after the link completed: %s", got.Status)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, idle, upiMethod("intent", ""), PayOptions{}); !closed(err) {
		t.Fatalf("pay on an expired link session: %v", err)
	}
	w := h.do("POST", "/checkout/"+idle+"/pay", strings.NewReader(url.Values{"client_secret": {idleSecret}, "method": {"upi"},
		"upi_flow": {"intent"}}.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("hosted form on an expired link session: %d %s", w.Code, w.Body)
	}

	// The session whose payment was in flight stays open; a repeated Pay shows that payment
	// and starts nothing new, another method is not accepted, and the payment may finish.
	if got := h.session(inFlight); got.Status != StatusOpen {
		t.Fatalf("in-flight session: %s", got.Status)
	}
	again, err := h.svc.Pay(h.ctx, h.s, inFlight, upiMethod("intent", ""), PayOptions{})
	if err != nil || again.Payment == nil || again.Payment.ID != pf.Payment.ID {
		t.Fatalf("repeated pay: %+v %v", again, err)
	}
	if again, err = h.svc.Pay(h.ctx, h.s, inFlight, upiMethod("collect", "asha@okbank"), PayOptions{}); err != nil ||
		again.Payment.ID != pf.Payment.ID {
		t.Fatalf("another method on a closed link: %+v %v", again, err)
	}
	if p, err := h.e.Get(h.ctx, h.s, pf.Payment.ID, payments.Expand{}); err != nil || p.PaymentMethod == nil ||
		p.PaymentMethod.UPI == nil || p.PaymentMethod.UPI.Flow != "intent" {
		t.Fatalf("the in-flight payment was re-confirmed: %+v %v", p, err)
	}
	h.sim(pf.Payment.ID, "approve")
	if got := h.session(inFlight); got.Status != StatusComplete {
		t.Fatalf("in-flight payment did not complete: %s", got.Status)
	}
	if got, _ := h.svc.GetLink(h.ctx, h.s, l.ID); got.Uses != 2 {
		t.Fatalf("uses %d, want the documented overshoot of 2", got.Uses)
	}

	// Deactivation: a session still open refuses new payments and its page shows it closed.
	l2, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s2, secret2 := open(l2)
	if _, err := h.svc.DeactivateLink(h.ctx, h.s, l2.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, s2, upiMethod("intent", ""), PayOptions{}); !closed(err) {
		t.Fatalf("pay after deactivation: %v", err)
	}
	if ps, err := h.svc.PublicSession(h.ctx, h.s, s2); err != nil || len(ps.EligibleMethods) != 0 {
		t.Fatalf("public session of a deactivated link: %+v %v", ps, err)
	}
	page := h.do("GET", "/checkout/"+s2+"?client_secret="+url.QueryEscape(secret2), nil, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "This payment session has expired") {
		t.Fatalf("page of a deactivated link session: %d", page.Code)
	}
	var n int
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM payments WHERE checkout_session_id = ANY($1)`, []string{s2, idle}).Scan(&n)
	}); err != nil || n != 0 {
		t.Fatalf("payments created for closed link sessions: %d %v", n, err)
	}
}
