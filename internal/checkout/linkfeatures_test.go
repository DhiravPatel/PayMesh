package checkout

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

// openPart posts the link page with the amount a customer typed and returns the session it opened,
// or the status of the page shown instead.
func (h *harness) openPart(l *LinkObject, amount string) (session string, code int, body string) {
	h.t.Helper()
	u, _ := url.Parse(l.URL)
	w := h.do("POST", u.Path, strings.NewReader(url.Values{"amount": {amount}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if w.Code != http.StatusSeeOther {
		return "", w.Code, w.Body.String()
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	return strings.TrimPrefix(loc.Path, "/checkout/"), w.Code, ""
}

func (h *harness) link(id string) *LinkObject {
	h.t.Helper()
	l, err := h.svc.GetLink(h.ctx, h.s, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return l
}

// A link paid in parts: the customer chooses each amount (at least min_partial_amount unless it is
// what is left, at most what is due), and the link completes when its amount is paid.
func TestPaymentLinkPaidInParts(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	least := int64(10000)
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 90000, Currency: "INR", AcceptPartial: true, MinPartialAmount: &least,
		Reference: "INV-2026-001"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.AmountDue == nil || *l.AmountDue != 90000 || !l.AcceptPartial || l.Reference != "INV-2026-001" {
		t.Fatalf("new link: %+v", l)
	}
	page := h.open(strings.TrimPrefix(l.URL, testBase))
	if !strings.Contains(page.Body.String(), `name="amount"`) || strings.Contains(page.Body.String(), "data-auto-submit") {
		t.Fatalf("the page of a link paid in parts must ask for the amount: %s", page.Body)
	}
	for amount, want := range map[string]string{"50": "at least", "1000": "at most", "abc": "such as", "-5": "Enter the amount"} {
		if _, code, body := h.openPart(l, amount); code != http.StatusUnprocessableEntity || !strings.Contains(body, want) {
			t.Errorf("amount %s: %d, want 422 with %q", amount, code, want)
		}
	}
	pay := func(session string) {
		t.Helper()
		p, err := h.svc.Pay(h.ctx, h.s, session, upiMethod("intent", ""), PayOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h.sim(p.Payment.ID, "approve")
	}
	first, _, _ := h.openPart(l, "300")
	if got := h.session(first); got.Amount != 30000 {
		t.Fatalf("session amount %d", got.Amount)
	}
	pay(first)
	got := h.link(l.ID)
	if got.AmountPaid != 30000 || *got.AmountDue != 60000 || got.Status != LinkActive || got.Uses != 1 {
		t.Fatalf("after the first part: %+v", got)
	}
	// What is left may be less than min_partial_amount: 55 000, then the 5 000 left.
	second, _, _ := h.openPart(l, "550")
	pay(second)
	last, code, body := h.openPart(l, "50")
	if code != http.StatusSeeOther {
		t.Fatalf("the last part, below the minimum: %d %s", code, body)
	}
	pay(last)
	got = h.link(l.ID)
	if got.AmountPaid != 90000 || *got.AmountDue != 0 || got.Status != LinkCompleted || got.Active {
		t.Fatalf("paid in full: %+v", got)
	}
	ev := h.events(l.ID)
	if strings.Join(ev, ",") != "payment_link.paid,payment_link.paid,payment_link.paid,payment_link.completed" {
		t.Fatalf("events %v", ev)
	}
	if _, code, _ := h.openPart(l, "1"); code != http.StatusGone {
		t.Fatalf("a link paid in full opened a session: %d", code)
	}
}

// Two customers paying a link in parts at once cannot pay more than is due between them: a payment
// holds its amount from its start until it fails.
func TestPaymentLinkPartsCannotOverpay(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 90000, Currency: "INR", AcceptPartial: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := h.openPart(l, "600")
	b, _, _ := h.openPart(l, "600") // both fit when they open: nothing is in flight yet
	pa, err := h.svc.Pay(h.ctx, h.s, a, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, b, upiMethod("intent", ""), PayOptions{}); !isCode(err, "invalid_request") ||
		!strings.Contains(err.Error(), "300") {
		t.Fatalf("second payment beyond what is due: %v", err)
	}
	h.sim(pa.Payment.ID, "decline")
	pb, err := h.svc.Pay(h.ctx, h.s, b, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatalf("after the first payment failed its amount is free again: %v", err)
	}
	if _, err := h.svc.Pay(h.ctx, h.s, a, upiMethod("intent", ""), PayOptions{}); !isCode(err, "invalid_request") {
		t.Fatalf("the declined session tried again beyond what is due: %v", err)
	}
	h.sim(pb.Payment.ID, "approve")
	if got := h.link(l.ID); got.AmountPaid != 60000 || *got.AmountDue != 30000 {
		t.Fatalf("after one part: %+v", got)
	}
}

// A payment is counted once however often its success is seen, also after its session closed.
func TestPaymentLinkPaymentCountedOnce(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &payments.Payment{ID: "pay_late1", Amount: 25000, Status: sm.PaymentAuthorized}
	count := func() {
		t.Helper()
		if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			_, err := h.svc.countLinkPayment(h.ctx, tx, h.s, l.ID, p)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	count() // an authorization can still be voided: it is counted when captured
	if got := h.link(l.ID); got.Uses != 0 || got.AmountPaid != 0 {
		t.Fatalf("an authorization counted: %+v", got)
	}
	p.Status = sm.PaymentSucceeded
	for range 3 {
		count()
	}
	if got := h.link(l.ID); got.Uses != 1 || got.AmountPaid != 25000 {
		t.Fatalf("counted %d times, %d paid", got.Uses, got.AmountPaid)
	}
}

func TestPaymentLinkValidation(t *testing.T) {
	h := newHarness(t)
	one, least, big := 1, int64(100), int64(30000)
	for name, c := range map[string]struct {
		p     CreateLinkParams
		param string
	}{
		"parts with max_uses":        {CreateLinkParams{AcceptPartial: true, MaxUses: &one}, "max_uses"},
		"minimum without parts":      {CreateLinkParams{MinPartialAmount: &least}, "min_partial_amount"},
		"minimum above the amount":   {CreateLinkParams{AcceptPartial: true, MinPartialAmount: &big}, "min_partial_amount"},
		"reminders without address":  {CreateLinkParams{ReminderDays: []int{2}}, "reminder_days"},
		"reminder before no expiry":  {CreateLinkParams{RemindBeforeExpiry: true, CustomerNotify: &NotifyInput{Email: "a@example.com"}}, "remind_before_expiry"},
		"four reminders":             {CreateLinkParams{ReminderDays: []int{1, 2, 3, 4}, CustomerNotify: &NotifyInput{Email: "a@example.com"}}, "reminder_days"},
		"reminder after 60 days":     {CreateLinkParams{ReminderDays: []int{61}, CustomerNotify: &NotifyInput{Email: "a@example.com"}}, "reminder_days"},
		"same reminder twice":        {CreateLinkParams{ReminderDays: []int{3, 3}, CustomerNotify: &NotifyInput{Email: "a@example.com"}}, "reminder_days"},
		"reference with a space":     {CreateLinkParams{Reference: "INV 1"}, "reference"},
		"reference with card number": {CreateLinkParams{Reference: "4111111111111111"}, ""},
	} {
		c.p.Amount, c.p.Currency = 25000, "INR"
		_, err := h.svc.CreateLink(h.ctx, h.s, c.p, nil)
		if ae, ok := apierr.As(err); !ok || c.param != "" && ae.Param != c.param {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR", Reference: "INV-1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR", Reference: "INV-1"}, nil); !isCode(err, "invalid_request") {
		t.Fatalf("a second link with the same reference: %v", err)
	}
	if _, err := h.svc.CreateLink(h.ctx, db.Scope{TenantID: h.s.TenantID, Environment: "live"}, CreateLinkParams{Amount: 100, Currency: "INR",
		Reference: "INV-1"}, nil); err != nil {
		t.Fatalf("references are per environment: %v", err)
	}
}

// PATCH changes what customers do not hold yet; an expired link comes back with a later expiry;
// activate undoes deactivate; a completed link cannot change.
func TestPaymentLinkUpdate(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	actor := &audit.Event{TenantID: h.s.TenantID, Environment: "test", ActorType: audit.ActorSystem, ActorID: "test"}
	soon := time.Now().Add(2 * time.Minute)
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR", ExpiresAt: &soon, Reference: "A-1"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR", Reference: "A-2"}, actor); err != nil {
		t.Fatal(err)
	}
	up := func(body string) (*LinkObject, error) {
		var p UpdateLinkParams
		if err := httpx.DecodeBytes([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		return h.svc.UpdateLink(h.ctx, h.s, l.ID, p, actor)
	}
	if _, err := up(`{"reference":"A-2"}`); !isCode(err, "invalid_request") {
		t.Fatalf("a taken reference: %v", err)
	}
	got, err := up(`{"description":"Rent, December","metadata":{"flat":"4B"},"reference":null}`)
	if err != nil || got.Description != "Rent, December" || got.Metadata["flat"] != "4B" || got.Reference != "" || got.Amount != 25000 {
		t.Fatalf("update: %+v %v", got, err)
	}
	h.offset.Store(int64(3 * time.Minute))
	if err := h.svc.ExpireDue(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.link(l.ID); got.Status != LinkExpired {
		t.Fatalf("not expired: %s", got.Status)
	}
	if ev := h.events(l.ID); len(ev) != 1 || ev[0] != EvLinkExpired {
		t.Fatalf("events %v", ev)
	}
	if _, err := h.svc.ActivateLink(h.ctx, h.s, l.ID, actor); !isCode(err, "state_transition_invalid") {
		t.Fatalf("activate an expired link: %v", err)
	}
	if got, err := up(`{"expires_at":null}`); err != nil || got.Status != LinkActive || got.ExpiresAt != nil {
		t.Fatalf("an expired link without expiry: %+v %v", got, err)
	}
	if _, err := h.svc.DeactivateLink(h.ctx, h.s, l.ID, actor); err != nil {
		t.Fatal(err)
	}
	if got, err := h.svc.ActivateLink(h.ctx, h.s, l.ID, actor); err != nil || got.Status != LinkActive {
		t.Fatalf("activate: %+v %v", got, err)
	}
	if _, err := up(`{"max_uses":0}`); !isCode(err, "invalid_request") {
		t.Fatalf("max_uses 0: %v", err)
	}
	if _, err := up(`{"max_uses":1}`); err != nil {
		t.Fatal(err)
	}
	s, _, _ := h.openPart(l, "")
	p, err := h.svc.Pay(h.ctx, h.s, s, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.sim(p.Payment.ID, "approve")
	if _, err := up(`{"description":"x"}`); !isCode(err, "state_transition_invalid") {
		t.Fatalf("a completed link changed: %v", err)
	}
	var actions []string
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(h.ctx, `SELECT action FROM audit_events WHERE object_id = $1 ORDER BY seq`, l.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			actions = append(actions, a)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(strings.Join(actions, ","), "payment_link.update") != 3 || !strings.Contains(strings.Join(actions, ","), "payment_link.activate") {
		t.Fatalf("audit %v", actions)
	}

	// Filters.
	list, _, err := h.svc.ListLinks(h.ctx, h.s, httpx.Page{Limit: 10}, LinkFilter{Reference: "A-2"})
	if err != nil || len(list) != 1 || list[0].Reference != "A-2" {
		t.Fatalf("by reference: %+v %v", list, err)
	}
	if list, _, err = h.svc.ListLinks(h.ctx, h.s, httpx.Page{Limit: 10}, LinkFilter{Status: LinkCompleted}); err != nil || len(list) != 1 || list[0].ID != l.ID {
		t.Fatalf("completed: %+v %v", list, err)
	}
}

// Reminders go to live links' customers on the chosen days and a day before expiry, until paid.
func TestPaymentLinkReminders(t *testing.T) {
	h := newHarness(t)
	h.svc.mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: h.v, BaseURL: testBase}
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	queued := func() (n int) {
		t.Helper()
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind = $1`, notify.JobKind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ends := time.Now().Add(10 * 24 * time.Hour)
	l, err := h.svc.CreateLink(h.ctx, live, CreateLinkParams{Amount: 25000, Currency: "INR", ExpiresAt: &ends, ReminderDays: []int{3, 1},
		RemindBeforeExpiry: true, CustomerNotify: &NotifyInput{Email: "ravi@example.com"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if queued() != 1 || l.NextReminderAt == nil || l.NextReminderAt.Sub(l.CreatedAt.Time) != 24*time.Hour || len(l.ReminderDays) != 2 || l.ReminderDays[0] != 1 {
		t.Fatalf("new link: %d queued, %+v", queued(), l)
	}
	test, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 100, Currency: "INR", ReminderDays: []int{1},
		CustomerNotify: &NotifyInput{Email: "ravi@example.com"}}, nil)
	if err != nil || test.NextReminderAt != nil {
		t.Fatalf("test links are never e-mailed: %+v %v", test, err)
	}
	get := func() *LinkObject {
		t.Helper()
		o, err := h.svc.GetLink(h.ctx, live, l.ID)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	at := func(d time.Duration) {
		t.Helper()
		h.offset.Store(int64(d))
		if err := h.svc.SendReminders(h.ctx); err != nil {
			t.Fatal(err)
		}
	}
	at(23 * time.Hour)
	if queued() != 1 {
		t.Fatal("a reminder before its day")
	}
	at(25 * time.Hour)
	if o := get(); queued() != 2 || o.RemindersSent != 1 || o.NextReminderAt.Sub(o.CreatedAt.Time) != 3*24*time.Hour {
		t.Fatalf("day 1: %d queued, %+v", queued(), o)
	}
	at(8 * 24 * time.Hour) // the worker was away on day 3: that reminder goes late, once; the one before expiry (day 9) is next
	if o := get(); queued() != 3 || o.NextReminderAt == nil || o.NextReminderAt.Sub(ends) > -23*time.Hour || o.NextReminderAt.Sub(ends) < -25*time.Hour {
		t.Fatalf("late day 3: %d queued, %+v", queued(), o)
	}
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `UPDATE payment_links SET uses = 1 WHERE id = $1`, l.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	at(9*24*time.Hour + time.Minute)
	if o := get(); queued() != 3 || o.NextReminderAt != nil {
		t.Fatalf("a paid link was reminded: %d queued, %+v", queued(), o)
	}
}

// A payment that could not be started gives back what its session held, so that other payers are
// not held up until the session expires.
func TestPaymentLinkHoldReleasedWhenPaymentNotStarted(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 90000, Currency: "INR", AcceptPartial: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := h.openPart(l, "900")
	var cs *session
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		var err error
		cs, err = loadSession(h.ctx, tx, h.s, id, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.reserveLinkAmount(h.ctx, h.s, cs); err != nil {
		t.Fatal(err)
	}
	other, _, _ := h.openPart(l, "100")
	if _, err := h.svc.Pay(h.ctx, h.s, other, upiMethod("intent", ""), PayOptions{}); err == nil {
		t.Fatal("the held amount was paid twice")
	}
	h.svc.releaseUnstarted(h.ctx, h.s, cs)
	if _, err := h.svc.Pay(h.ctx, h.s, other, upiMethod("intent", ""), PayOptions{}); err != nil {
		t.Fatalf("after the release: %v", err)
	}
}
