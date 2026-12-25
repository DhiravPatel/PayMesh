package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
)

// member adds a member of the test tenant with a role and returns its user id.
func (b *batchTest) member(email, role string) string {
	b.t.Helper()
	var id string
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		u, err := auth.CreateUser(b.ctx, tx, email, "Member", "a member password 0123456789", b.sc.TenantID, role)
		if u != nil {
			id = u.ID
		}
		return err
	}); err != nil {
		b.t.Fatal(err)
	}
	return id
}

// mails returns the e-mails queued since the job id after, by recipient.
func (b *batchTest) mails(after int64) map[string]string {
	b.t.Helper()
	out := map[string]string{}
	type queued struct {
		ID      int64
		Payload []byte
	}
	var list []queued
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(b.ctx, `SELECT id, payload FROM jobs WHERE kind = $1 AND id > $2 ORDER BY id`, notify.JobKind, after)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var q queued
			if err := rows.Scan(&q.ID, &q.Payload); err != nil {
				return err
			}
			list = append(list, q)
		}
		return rows.Err()
	}); err != nil {
		b.t.Fatal(err)
	}
	for _, q := range list {
		var p struct{ ID, Kind, Sealed string }
		if err := json.Unmarshal(q.Payload, &p); err != nil {
			b.t.Fatal(err)
		}
		if p.Kind != "report" {
			continue
		}
		blob, _ := base64.StdEncoding.DecodeString(p.Sealed)
		raw, err := b.s.v.OpenGlobal(b.ctx, notify.Purpose(p.ID), blob)
		if err != nil {
			b.t.Fatal(err)
		}
		var m struct{ To, Subject, Text string }
		if err := json.Unmarshal(raw, &m); err != nil {
			b.t.Fatal(err)
		}
		out[m.To] = m.Subject + "\n" + m.Text
	}
	return out
}

func (b *batchTest) lastJob() (id int64) {
	b.t.Helper()
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		return tx.QueryRow(b.ctx, `SELECT coalesce(max(id), 0) FROM jobs`).Scan(&id)
	}); err != nil {
		b.t.Fatal(err)
	}
	return id
}

// sendRuns sends the pending reports of a schedule, building exports when they wait for one.
func (b *batchTest) sendRuns(schedule string) {
	b.t.Helper()
	for range 5 {
		var runs []struct{ ID, Export string }
		if err := b.d.System(b.ctx, func(tx db.Tx) error {
			rows, err := tx.Query(b.ctx, `SELECT id, coalesce(export_id,'') FROM report_runs WHERE schedule_id = $1 AND status = 'pending'`, schedule)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var r struct{ ID, Export string }
				if err := rows.Scan(&r.ID, &r.Export); err != nil {
					return err
				}
				runs = append(runs, r)
			}
			return rows.Err()
		}); err != nil {
			b.t.Fatal(err)
		}
		if len(runs) == 0 {
			return
		}
		for _, r := range runs {
			if r.Export != "" {
				if err := b.s.exports.Build(b.ctx, b.sc, r.Export); err != nil {
					b.t.Fatal(err)
				}
			}
			var again *jobs.RetryAfter
			if err := b.s.reports.Send(b.ctx, b.sc, r.ID); err != nil && !errors.As(err, &again) {
				b.t.Fatal(err)
			}
		}
	}
	b.t.Fatal("reports stay pending")
}

// A scheduled summary goes to the members who may see it, once per period, and says what happened
// in it; an export is made and linked; members who leave stop receiving it.
func TestScheduledReports(t *testing.T) {
	b := newBatchTest(t)
	fin, ro := b.member("fin@example.com", auth.RoleFinance), b.member("ro@example.com", auth.RoleReadOnly)
	b.pay(250000)
	b.pay(150000)

	// Who may receive what.
	b.call(400, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Export","kind":"export","frequency":"daily","objects":["payments"],"recipients":[%q]}`, ro))
	b.call(400, "POST", "/v1/admin/report_schedules", `{"name":"Nobody","kind":"summary","frequency":"daily","recipients":["usr_01JZZZZZZZZZZZZZZZZZZZZZZZ"]}`)
	for _, bad := range []string{`"frequency":"weekly"`, `"frequency":"monthly","month_day":30`, `"frequency":"daily","weekday":1`, `"frequency":"hourly"`} {
		b.call(400, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"x","kind":"summary",%s,"recipients":[%q]}`, bad, fin))
	}
	// A test-mode API key sees members masked: they belong to both environments.
	for kind, want := range map[string][]string{"summary": {"ad***@localhost", "fi***@example.com", "ro***@example.com"}, "export": {"ad***@localhost", "fi***@example.com"}} {
		var got []string
		for _, m := range b.call(200, "GET", "/v1/admin/report_recipients?kind="+kind, "")["data"].([]any) {
			got = append(got, m.(map[string]any)["email"].(string))
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s recipients %v, want %v", kind, got, want)
		}
	}
	b.call(400, "GET", "/v1/admin/report_recipients?kind=all", "")
	sum := b.call(201, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Daily sales","kind":"summary","frequency":"daily","hour":7,"recipients":[%q,%q,%q]}`, fin, ro, fin))
	id := sum["id"].(string)
	if fmt.Sprint(sum["recipients"]) != fmt.Sprintf("[%s %s]", fin, ro) || sum["next_run_at"] == nil {
		t.Fatalf("schedule %v", sum)
	}
	// Due tomorrow at 07:00: it covers today, with the two payments.
	t0, err := b.s.tenants.Get(b.ctx, b.sc.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation(t0.Timezone)
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	due := time.Date(now.Year(), now.Month(), now.Day()+1, 7, 0, 0, 0, loc)
	b.s.reports.Now = func() time.Time { return due.Add(time.Minute) }
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `UPDATE report_schedules SET next_run_at = $2 WHERE id = $1`, id, due)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mark := b.lastJob()
	for range 2 { // the second finds nothing due
		if err := b.s.reports.Due(b.ctx); err != nil {
			t.Fatal(err)
		}
	}
	runs := b.call(200, "GET", "/v1/admin/report_schedules/"+id+"/runs", "")["data"].([]any)
	if len(runs) != 1 {
		t.Fatalf("%d reports for one period", len(runs))
	}
	b.sendRuns(id)
	run := b.call(200, "GET", "/v1/admin/report_schedules/"+id+"/runs?limit=1", "")["data"].([]any)[0].(map[string]any)
	if run["status"] != "sent" || run["recipients"] != 2.0 || run["manual"] != false {
		t.Fatalf("run %v", run)
	}
	mails := b.mails(mark)
	text := mails["fin@example.com"]
	for _, want := range []string{"Daily sales: Batches for", "₹4,000.00", "2 of 2", "Card ", "and 2 payments without a customer", "This report is of test mode", "/dashboard/analytics?account="} {
		if !strings.Contains(text, want) {
			t.Errorf("the summary lacks %q:\n%s", want, text)
		}
	}
	if len(mails) != 2 || mails["ro@example.com"] != text {
		t.Fatalf("mails to %d members", len(mails))
	}
	if next := b.call(200, "GET", "/v1/admin/report_schedules/"+id, "")["next_run_at"].(string); !strings.HasPrefix(next, due.AddDate(0, 0, 1).UTC().Format("2006-01-02")) {
		t.Errorf("next run %s", next)
	}

	// A member who left gets nothing; with none left the report fails.
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `DELETE FROM memberships WHERE user_id = $1`, ro)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mark = b.lastJob()
	b.call(201, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.sendRuns(id)
	if m := b.mails(mark); len(m) != 1 || m["fin@example.com"] == "" {
		t.Fatalf("after a member left: %v", m)
	}
	b.call(200, "PATCH", "/v1/admin/report_schedules/"+id, `{"status":"paused","currency":""}`)
	if o := b.call(200, "GET", "/v1/admin/report_schedules/"+id, ""); o["next_run_at"] != nil {
		t.Fatalf("paused %v", o)
	}
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `UPDATE users SET status = 'disabled' WHERE id = $1`, fin)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.call(201, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.sendRuns(id)
	if run := b.call(200, "GET", "/v1/admin/report_schedules/"+id+"/runs?limit=1", "")["data"].([]any)[0].(map[string]any); run["status"] != "failed" ||
		!strings.Contains(fmt.Sprint(run["error"]), "none of its recipients") {
		t.Fatalf("a report with nobody to receive it: %v", run)
	}
	// "Send now" is limited.
	for i := 3; i <= 10; i++ { // two were sent above; ten an hour are allowed
		b.call(201, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	}
	b.call(429, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.call(200, "DELETE", "/v1/admin/report_schedules/"+id, "")
	b.call(404, "GET", "/v1/admin/report_schedules/"+id, "")
}

// An export report makes an export of the period and e-mails a link to it, not the file.
func TestScheduledExportReport(t *testing.T) {
	b := newBatchTest(t)
	fin := b.member("fin@example.com", auth.RoleFinance)
	b.pay(250000)
	exp := b.call(201, "POST", "/v1/admin/report_schedules", fmt.Sprintf(`{"name":"Weekly payments","kind":"export","frequency":"weekly","weekday":1,
		"objects":["payments","refunds"],"format":"csv","recipients":[%q]}`, fin))
	id := exp["id"].(string)
	mark := b.lastJob()
	b.call(201, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.sendRuns(id)
	run := b.call(200, "GET", "/v1/admin/report_schedules/"+id+"/runs", "")["data"].([]any)[0].(map[string]any)
	if run["status"] != "sent" || run["export_id"] == nil {
		t.Fatalf("run %v", run)
	}
	text := b.mails(mark)["fin@example.com"]
	if !strings.Contains(text, "/dashboard/reports/"+id+"?account=") || !strings.Contains(text, "can be downloaded until") || strings.Contains(text, "pay_") {
		t.Fatalf("export mail:\n%s", text)
	}
	if n := b.count(`SELECT count(*) FROM exports WHERE id = $1 AND status = 'succeeded'`, run["export_id"]); n != 1 {
		t.Fatalf("export %v", run["export_id"])
	}
	// Sending the same report again makes nothing new.
	if err := b.s.reports.Send(b.ctx, b.sc, run["id"].(string)); err != nil {
		t.Fatal(err)
	}
	if n := b.count(`SELECT count(*) FROM exports`); n != 1 {
		t.Fatalf("%d exports", n)
	}
	b.call(200, "PATCH", "/v1/admin/report_schedules/"+id, `{"frequency":"monthly","month_day":2,"objects":["invoices"],"format":"jsonl"}`)
	b.call(400, "PATCH", "/v1/admin/report_schedules/"+id, `{"currency":"INR"}`)
	weak := b.newKey("restricted", nil, auth.ScopeAnalyticsRead)
	b.key = weak.Secret
	b.call(200, "GET", "/v1/admin/report_schedules", "")
	b.call(403, "POST", "/v1/admin/report_schedules/"+id+"/send", "")
	b.call(403, "DELETE", "/v1/admin/report_schedules/"+id, "")
}
