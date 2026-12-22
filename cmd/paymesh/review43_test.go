package main

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/jobs"
)

// hold locks rows in another transaction until the returned release is called (also at the end of
// the test), so that the code under test must queue behind it.
func (b *batchTest) hold(query string, args ...any) (release func()) {
	b.t.Helper()
	held, done := make(chan struct{}), make(chan struct{})
	go func() {
		_ = b.d.System(b.ctx, func(tx db.Tx) error {
			if _, err := tx.Exec(b.ctx, query, args...); err != nil {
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
	b.t.Cleanup(release)
	return release
}

// waitLockWaiters waits until n transactions of the test database wait for a lock.
func (b *batchTest) waitLockWaiters(n int) {
	b.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); b.count(`SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`) < n; {
		if time.Now().After(deadline) {
			b.t.Fatalf("fewer than %d transactions wait for a lock", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// status calls the API and returns only the status code: safe in another goroutine.
func (b *batchTest) status(method, target, body string) int {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = "198.51.100.7:5000"
	r.Header.Set("Authorization", "Bearer "+b.key)
	r.Header.Set("Idempotency-Key", ids.New("idem_"))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	return w.Code
}

func (b *batchTest) exec(q string, args ...any) {
	b.t.Helper()
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, q, args...)
		return err
	}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *batchTest) location() *time.Location {
	b.t.Helper()
	t0, err := b.s.tenants.Get(b.ctx, b.sc.TenantID)
	if err != nil {
		b.t.Fatal(err)
	}
	loc, err := time.LoadLocation(t0.Timezone)
	if err != nil || t0.Timezone == "" {
		return time.UTC
	}
	return loc
}

// Review 43, defect: a batch looked up its creator's permission once per 45-second slice, so a key
// revoked (or a member removed, an account suspended) while a batch of refunds ran went on refunding
// for the rest of the slice. It is looked up before every row now. Rows are made several at a time
// since, so the next row here is a second refund of the same payment: it starts only after the first
// one, which is after the key was revoked. (Rows already being made when a key is revoked finish.)
func TestReview43BatchStopsAtTheNextRow(t *testing.T) {
	b := newBatchTest(t)
	main := b.key
	p1, _ := b.pay(5000)
	key := b.newKey("restricted", nil, auth.ScopeRefundsWrite)
	b.key = key.Secret
	id := b.create("refunds", `{"payment_id":"`+p1+`","amount":2000}`, `{"payment_id":"`+p1+`","amount":2000}`)
	b.key = main
	// The first refund waits for its payment, as behind a slow provider call of another refund.
	release := b.hold(`SELECT 1 FROM payments WHERE id = $1 FOR UPDATE`, p1)
	done := make(chan error, 1)
	go func() { done <- b.s.batches.Run(b.ctx, b.sc, id) }()
	b.waitLockWaiters(1)
	b.call(200, "DELETE", "/v1/admin/api_keys/"+key.ID, "")
	release()
	if err := <-done; err != nil {
		var again *jobs.RetryAfter
		if !errors.As(err, &again) {
			t.Fatal(err)
		}
	}
	b.run(id)
	if n := b.count(`SELECT count(*) FROM refunds WHERE payment_id = $1`, p1); n != 1 {
		t.Fatalf("%d refunds: the batch went on refunding after its key was revoked", n)
	}
	if o := b.batch(id, "cancelled", 1, 0, 1, 0); !strings.Contains(fmt.Sprint(o["error"]), "API key") {
		t.Fatalf("batch %v", o)
	}
}

// Review 43, defect: after the cron was down, a schedule sent the report of the first period it
// missed (that of its stale next_run_at), not the latest one as documented.
func TestReview43ReportAfterAnOutageIsOfTheLatestPeriod(t *testing.T) {
	b := newBatchTest(t)
	fin := b.member("fin@example.com", auth.RoleFinance)
	id := b.call(201, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Daily","kind":"summary","frequency":"daily","hour":7,"recipients":[%q]}`, fin))["id"].(string)
	loc := b.location()
	now := time.Now().In(loc)
	due := time.Date(now.Year(), now.Month(), now.Day()+1, 7, 0, 0, 0, loc)
	b.s.reports.Now = func() time.Time { return due.Add(time.Minute) }
	b.exec(`UPDATE report_schedules SET next_run_at = $2 WHERE id = $1`, id, due.AddDate(0, 0, -3)) // three days missed
	if err := b.s.reports.Due(b.ctx); err != nil {
		t.Fatal(err)
	}
	runs := b.call(200, "GET", "/v1/admin/report_schedules/"+id+"/runs", "")["data"].([]any)
	if len(runs) != 1 {
		t.Fatalf("%d reports after an outage", len(runs))
	}
	want := time.Date(due.Year(), due.Month(), due.Day()-1, 0, 0, 0, 0, loc)
	if got, _ := time.Parse(time.RFC3339, runs[0].(map[string]any)["period_from"].(string)); !got.Equal(want) {
		t.Fatalf("report of the day from %s, want the latest day, from %s", got.In(loc), want)
	}
	if next, _ := time.Parse(time.RFC3339, b.call(200, "GET", "/v1/admin/report_schedules/"+id, "")["next_run_at"].(string)); !next.Equal(due.AddDate(0, 0, 1)) {
		t.Errorf("next run %s", next.In(loc))
	}
}

// Review 43, defect: the limits of "send now" (10 an hour) and of schedules (20) are the account's,
// but each request counted under the lock of one schedule only, or none: requests on different
// schedules at the same time all counted below the limit and all went through.
func TestReview43AccountLimitsUnderConcurrency(t *testing.T) {
	b := newBatchTest(t)
	fin := b.member("fin@example.com", auth.RoleFinance)
	body := fmt.Sprintf(`{"name":"S","kind":"summary","frequency":"daily","recipients":[%q]}`, fin)
	var sched []string
	for range 19 {
		sched = append(sched, b.call(201, "POST", "/v1/admin/report_schedules", body)["id"].(string))
	}
	for range 9 {
		b.call(201, "POST", "/v1/admin/report_schedules/"+sched[0]+"/send", "")
	}
	// Both requests count, then queue behind the audit chain, held by another transaction.
	race := func(a, c string) []int {
		t.Helper()
		release := b.hold(`SELECT pg_advisory_xact_lock($1)`, int64(0x617564697400))
		codes := make([]int, 2)
		var wg sync.WaitGroup
		for i, target := range []string{a, c} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if strings.HasSuffix(target, "/send") {
					codes[i] = b.status("POST", target, "")
				} else {
					codes[i] = b.status("POST", target, body)
				}
			}()
		}
		b.waitLockWaiters(2)
		release()
		wg.Wait()
		return codes
	}
	if codes := race("/v1/admin/report_schedules/"+sched[1]+"/send", "/v1/admin/report_schedules/"+sched[2]+"/send"); codes[0]+codes[1] != 201+429 {
		t.Errorf("two sends with one left: %v", codes)
	}
	if n := b.count(`SELECT count(*) FROM report_runs WHERE manual`); n != 10 {
		t.Errorf("%d reports sent now, at most 10 an hour", n)
	}
	if codes := race("/v1/admin/report_schedules", "/v1/admin/report_schedules"); codes[0]+codes[1] != 201+400 {
		t.Errorf("two schedules with one left: %v", codes)
	}
	if n := b.count(`SELECT count(*) FROM report_schedules`); n != 20 {
		t.Errorf("%d schedules, at most 20", n)
	}
}

// Review 43, defect: a monthly summary compared the month with the as many days before it (for
// March, 29 January to 28 February) while saying "on the month before"; and a report whose
// schedule changed frequency while it waited was described with the new frequency.
func TestReview43SummaryComparesTheCalendarPeriodBefore(t *testing.T) {
	b := newBatchTest(t)
	fin := b.member("fin@example.com", auth.RoleFinance)
	loc := b.location()
	for _, day := range []time.Time{
		time.Date(2026, 1, 30, 12, 0, 0, 0, loc), // the month before the month before
		time.Date(2026, 2, 15, 12, 0, 0, 0, loc), // the month before
		time.Date(2026, 3, 10, 12, 0, 0, 0, loc), // the month reported
	} {
		p, _ := b.pay(100000)
		b.exec(`UPDATE payments SET created_at = $2 WHERE id = $1`, p, day)
	}
	id := b.call(201, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Monthly","kind":"summary","frequency":"monthly","month_day":1,"hour":7,"recipients":[%q]}`, fin))["id"].(string)
	due := time.Date(2026, 4, 1, 7, 0, 0, 0, loc)
	b.s.reports.Now = func() time.Time { return due.Add(time.Minute) }
	b.exec(`UPDATE report_schedules SET next_run_at = $2 WHERE id = $1`, id, due)
	if err := b.s.reports.Due(b.ctx); err != nil {
		t.Fatal(err)
	}
	// The schedule becomes daily before the report goes out: it is still the March one.
	b.call(200, "PATCH", "/v1/admin/report_schedules/"+id, `{"frequency":"daily"}`)
	mark := b.lastJob()
	b.sendRuns(id)
	text := b.mails(mark)["fin@example.com"]
	for _, want := range []string{"Monthly: Batches for March 2026", "monthly summary", "(+0% on the month before)"} {
		if !strings.Contains(text, want) {
			t.Errorf("the summary lacks %q:\n%s", want, text)
		}
	}
}

// Review 43, defect: any change of a schedule moved it on from now, so a report that was due but not
// started yet (the cron runs every minute) was skipped when only the name or recipients changed.
func TestReview43ChangeDoesNotSkipADueReport(t *testing.T) {
	b := newBatchTest(t)
	fin := b.member("fin@example.com", auth.RoleFinance)
	id := b.call(201, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Daily","kind":"summary","frequency":"daily","recipients":[%q]}`, fin))["id"].(string)
	b.exec(`UPDATE report_schedules SET next_run_at = now() - interval '1 minute' WHERE id = $1`, id)
	b.call(200, "PATCH", "/v1/admin/report_schedules/"+id, `{"name":"Daily sales"}`)
	if err := b.s.reports.Due(b.ctx); err != nil {
		t.Fatal(err)
	}
	if n := b.count(`SELECT count(*) FROM report_runs WHERE schedule_id = $1 AND NOT manual`, id); n != 1 {
		t.Fatalf("%d reports of the period that was due", n)
	}
	// Changing when it runs, or pausing it, does move it on.
	b.call(200, "PATCH", "/v1/admin/report_schedules/"+id, `{"hour":3}`)
	next, err := time.Parse(time.RFC3339, b.call(200, "GET", "/v1/admin/report_schedules/"+id, "")["next_run_at"].(string))
	if err != nil || !next.After(time.Now()) {
		t.Fatalf("next run %s %v", next, err)
	}
}

// A member whose stored e-mail address cannot be used is left out of a report; the others still
// receive it. With no usable address left, the report fails instead of being retried for hours.
func TestReview43UnusableAddressSkipsOnlyThatMember(t *testing.T) {
	b := newBatchTest(t)
	fin := b.member("fin43@example.com", auth.RoleFinance)
	aud := b.member("aud43@example.com", auth.RoleAuditor)
	id := b.call(201, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Daily","kind":"summary","frequency":"daily","recipients":[%q,%q]}`, fin, aud))["id"].(string)
	b.exec(`UPDATE users SET email = 'not an address' WHERE id = $1`, aud)
	after := b.lastJob()
	b.call(201, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.sendRuns(id)
	if m := b.mails(after); len(m) != 1 || m["fin43@example.com"] == "" {
		t.Fatalf("mails %v", m)
	}
	if n := b.count(`SELECT count(*) FROM report_runs WHERE schedule_id = $1 AND status = 'sent' AND recipients = 1`, id); n != 1 {
		t.Fatalf("%d reports sent to one member", n)
	}
	b.exec(`UPDATE users SET email = 'nor this' WHERE id = $1`, fin)
	b.call(201, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.sendRuns(id)
	if n := b.count(`SELECT count(*) FROM report_runs WHERE schedule_id = $1 AND status = 'failed'`, id); n != 1 {
		t.Fatalf("%d failed reports", n)
	}
}

// One account's batches take at most two of the four places, so other accounts' batches do not
// wait behind a long queue of one account's; the account's own third batch waits.
func TestReview43BatchesOfOneAccountLeaveRoomForOthers(t *testing.T) {
	b := newBatchTest(t)
	id := b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	var unlocks []func()
	for i := range 2 {
		unlock, ok, err := b.d.TryLock(b.ctx, fmt.Sprintf("batches:%s:%s:slot:%d", b.sc.TenantID, b.sc.Environment, i))
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		unlocks = append(unlocks, unlock)
	}
	var again *jobs.RetryAfter
	if err := b.s.batches.Run(b.ctx, b.sc, id); !errors.As(err, &again) || !strings.Contains(again.Reason, "of the account") {
		t.Fatalf("a third batch of the account ran: %v", err)
	}
	b.batch(id, "pending", 0, 0, 0, 1)
	unlocks[1]()
	b.run(id)
	b.batch(id, "completed", 1, 0, 0, 0)
	unlocks[0]()
}
