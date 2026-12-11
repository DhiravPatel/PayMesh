package checkout

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/payments"
	sm "github.com/paymesh/paymesh/internal/statemachine"
)

func isDeadlock(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "40P01"
}

// lockWaiters counts the backends of the test database that wait for a lock.
func (h *harness) lockWaiters() (n int) {
	h.t.Helper()
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		return tx.QueryRow(h.ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n)
	}); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) waitLockWaiters(n int) {
	h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); h.lockWaiters() < n; {
		if time.Now().After(deadline) {
			h.t.Fatalf("fewer than %d transactions wait for a lock", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Defect: countLinkPayment inserted the ledger row first (its foreign key takes FOR KEY SHARE on the
// link row) and then locked the link row FOR UPDATE, which conflicts with KEY SHARE. Two payments of
// the same link succeeding at once both got KEY SHARE and then waited for each other's FOR UPDATE:
// a deadlock, one payment's saving transaction aborted after deadlock_timeout and re-ran.
func TestReview32ConcurrentLinkPaymentsDeadlock(t *testing.T) {
	h := newHarness(t)
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A third transaction holds the link row (another payment being counted), so both payments
	// queue up behind it after inserting their ledger rows, as they do under load.
	held, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		locked := false
		err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			if _, err := tx.Exec(h.ctx, `SELECT 1 FROM payment_links WHERE id = $1 AND tenant_id = $2 FOR NO KEY UPDATE`, l.ID, h.s.TenantID); err != nil {
				return err
			}
			locked = true
			close(held)
			<-release
			return nil
		})
		if !locked { // otherwise the test below waits for ever
			t.Errorf("hold the link row: %v", err)
			close(held)
		}
	}()
	<-held
	var deadlocks atomic.Int32
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
				_, err := h.svc.countLinkPayment(h.ctx, tx, h.s, l.ID, &payments.Payment{ID: "pay_dl" + string(rune('a'+i)), Amount: 25000, Status: sm.PaymentSucceeded})
				if isDeadlock(err) {
					deadlocks.Add(1)
				}
				return err
			})
		}()
	}
	h.waitLockWaiters(2)
	close(release)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := deadlocks.Load(); n != 0 {
		t.Fatalf("%d deadlocks counting two payments of one link", n)
	}
	if got := h.link(l.ID); got.Uses != 2 || got.AmountPaid != 50000 {
		t.Fatalf("uses %d, paid %d", got.Uses, got.AmountPaid)
	}
}

// Defect: reserveLinkAmount locked the link row and then the session row, while the payment hook
// holds the session row and then locks the link row (countLinkPayment): opposite lock orders. A
// customer retrying in a session whose earlier payment succeeds late at that moment deadlocked.
func TestReview32ReserveDeadlocksWithHook(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 90000, Currency: "INR", AcceptPartial: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sid, _, _ := h.openPart(l, "300")
	var cs *session
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) error {
		cs, err = loadSession(h.ctx, tx, h.s, sid, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var deadlocks atomic.Int32
	locked, goOn := make(chan struct{}), make(chan struct{})
	var hookErr, reserveErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // the payment hook of the session's earlier payment, which succeeds late
		defer wg.Done()
		first := true
		hookErr = h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			if _, err := loadSession(h.ctx, tx, h.s, sid, true); err != nil {
				return err
			}
			if first {
				first = false
				close(locked)
				<-goOn
			}
			_, err := h.svc.countLinkPayment(h.ctx, tx, h.s, l.ID, &payments.Payment{ID: "pay_laterv", Amount: 30000, Status: sm.PaymentSucceeded})
			if isDeadlock(err) {
				deadlocks.Add(1)
			}
			return err
		})
	}()
	<-locked
	go func() { // Pay retrying in the same session
		defer wg.Done()
		reserveErr = h.svc.reserveLinkAmount(h.ctx, h.s, cs)
		if isDeadlock(reserveErr) {
			deadlocks.Add(1)
		}
	}()
	h.waitLockWaiters(1)
	start := time.Now()
	close(goOn)
	wg.Wait()
	if hookErr != nil || reserveErr != nil {
		t.Fatal(hookErr, reserveErr)
	}
	// The victim of a deadlock is found after deadlock_timeout (1 s) and its transaction re-run by
	// db.run, so the deadlock shows as the wait; without one, reserve goes on once the hook commits.
	if n, took := deadlocks.Load(), time.Since(start); n != 0 || took > 900*time.Millisecond {
		t.Fatalf("%d deadlocks seen by the hook; reserve waited %s", n, took)
	}
}

// Defect: a reminder postponed by the tenant's hourly e-mail limit was dropped when its time came if
// it was the link's last scheduled one (typically the reminder a day before expiry): remind() asked
// for a schedule point at the postponed time, and there is none.
func TestReview32PostponedReminderSent(t *testing.T) {
	h := newHarness(t)
	h.svc.mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: h.v, BaseURL: testBase}
	live := db.Scope{TenantID: h.s.TenantID, Environment: "live"}
	ends := time.Now().Add(10 * 24 * time.Hour)
	l, err := h.svc.CreateLink(h.ctx, live, CreateLinkParams{Amount: 25000, Currency: "INR", ExpiresAt: &ends,
		RemindBeforeExpiry: true, CustomerNotify: &NotifyInput{Email: "ravi@example.com"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	queued := func() (n int) {
		t.Helper()
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			return tx.QueryRow(h.ctx, `SELECT count(*) FROM jobs WHERE kind = $1`, notify.JobKind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	reminderAt := l.NextReminderAt.Time
	at := func(when time.Time) {
		t.Helper()
		h.offset.Store(int64(time.Until(when)))
		if err := h.svc.SendReminders(h.ctx); err != nil {
			t.Fatal(err)
		}
	}
	// The tenant e-mailed 500 other links in the last hour when the reminder is due.
	if err := h.d.System(h.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(h.ctx, `INSERT INTO payment_links (id, tenant_id, environment, token, status, amount, currency, emailed_at)
			SELECT 'plink_bulk_' || i, $1, 'live', 'bulk-token-' || i, 'active', 100, 'INR', $3 FROM generate_series(1, $2::int) i`,
			live.TenantID, maxLinkEmailsPerHour, reminderAt.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := queued()
	at(reminderAt.Add(time.Minute))
	got, err := h.svc.GetLink(h.ctx, live, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	if queued() != before || got.NextReminderAt == nil {
		t.Fatalf("over the limit: %d queued, next %v", queued()-before, got.NextReminderAt)
	}
	at(got.NextReminderAt.Add(time.Minute))
	if got, err = h.svc.GetLink(h.ctx, live, l.ID); err != nil {
		t.Fatal(err)
	}
	if queued() != before+1 || got.RemindersSent != 1 {
		t.Fatalf("the postponed reminder was not sent: %d queued, %+v", queued()-before, got)
	}
}

// Defect: the amount typed on the page of a link paid in parts had every comma removed, so "1,50"
// (one and a half in most of Europe) became 150.00: a hundred times what the customer meant.
// Commas are accepted only as digit grouping (1,500.00 or 1,50,000).
func TestReview32AmountCommaNotDecimal(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 500000000, Currency: "INR", AcceptPartial: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"1,50", "12,5", "1,5000", ",150", "150,", "1,,500"} {
		if sid, code, _ := h.openPart(l, in); code != http.StatusUnprocessableEntity {
			got := ""
			if sid != "" {
				got = h.formatSession(sid)
			}
			t.Errorf("%q opened a session (%d) %s", in, code, got)
		}
	}
	for in, want := range map[string]int64{"1,500": 150000, "1,50,000.50": 15000050, "1,500,000": 150000000, "2500": 250000} {
		sid, code, body := h.openPart(l, in)
		if code != http.StatusSeeOther {
			t.Errorf("%q: %d %.80s", in, code, body)
			continue
		}
		if got := h.session(sid).Amount; got != want {
			t.Errorf("%q: session amount %d, want %d", in, got, want)
		}
	}
}

func (h *harness) formatSession(id string) string {
	s := h.session(id)
	return formatAmount(s.Amount, s.Currency)
}

// Defect: countLinkPayment completed a link only from `active`. A payment in flight when the link
// expired (or was deactivated) that then succeeded used the link up, or paid it in full, but left it
// `expired` with no payment_link.completed event; a PATCH of expires_at then stored it as `active`
// while the API showed it `completed`, so GET ?status=active listed a link that takes no payments.
func TestReview32LateSuccessCompletesExpiredLink(t *testing.T) {
	h := newHarness(t)
	h.addConn()
	one := 1
	soon := time.Now().Add(2 * time.Minute)
	l, err := h.svc.CreateLink(h.ctx, h.s, CreateLinkParams{Amount: 25000, Currency: "INR", MaxUses: &one, ExpiresAt: &soon}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sid, _, _ := h.openPart(l, "")
	p, err := h.svc.Pay(h.ctx, h.s, sid, upiMethod("intent", ""), PayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.offset.Store(int64(3 * time.Minute))
	if err := h.svc.ExpireDue(h.ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.link(l.ID); got.Status != LinkExpired {
		t.Fatalf("not expired: %s", got.Status)
	}
	h.sim(p.Payment.ID, "approve")
	got := h.link(l.ID)
	if got.Uses != 1 || got.Status != LinkCompleted {
		t.Fatalf("a link used up by a late payment: status %s, uses %d", got.Status, got.Uses)
	}
	if ev := h.events(l.ID); len(ev) == 0 || ev[len(ev)-1] != EvLinkCompleted {
		t.Fatalf("events %v", ev)
	}
	var up UpdateLinkParams
	up.ExpiresAt = []byte(`"` + time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339) + `"`)
	if _, err := h.svc.UpdateLink(h.ctx, h.s, l.ID, up, nil); !isCode(err, "state_transition_invalid") {
		t.Fatalf("a used-up link was changed: %v", err)
	}
	if list, _, err := h.svc.ListLinks(h.ctx, h.s, httpx.Page{Limit: 10}, LinkFilter{Status: LinkActive}); err != nil || len(list) != 0 {
		t.Fatalf("active links: %+v %v", list, err)
	}
}
