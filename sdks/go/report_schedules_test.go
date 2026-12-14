package paymesh

import (
	"context"
	"testing"
)

const reportScheduleJSON = `{"id":"rps_1","object":"report_schedule","kind":"summary","name":"Weekly sales","frequency":"weekly","weekday":1,"hour":9,"currency":"INR","recipients":["usr_1"],"status":"active","next_run_at":"2026-12-21T03:30:00Z","livemode":false,"created_at":"2026-12-14T00:00:00Z","updated_at":"2026-12-14T00:00:00Z"}`

const pausedScheduleJSON = `{"id":"rps_1","object":"report_schedule","kind":"export","name":"Month end","frequency":"monthly","month_day":1,"hour":0,"objects":["payments","refunds"],"format":"jsonl","recipients":["usr_1"],"status":"paused","next_run_at":null,"livemode":false,"created_at":"2026-12-14T00:00:00Z","updated_at":"2026-12-14T01:00:00Z"}`

func TestReportSchedules(t *testing.T) {
	run := func(id, extra string) string {
		return `{"id":"` + id + `","object":"report_run","schedule_id":"rps_1","period_from":"2026-12-07T00:00:00Z","period_to":"2026-12-14T00:00:00Z","manual":false,"status":"sent","recipients":1,"created_at":"2026-12-14T03:30:00Z","sent_at":"2026-12-14T03:30:05Z"` + extra + `}`
	}
	f := newFake(t,
		fakeResponse{status: 201, body: reportScheduleJSON},
		fakeResponse{status: 201, body: pausedScheduleJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + reportScheduleJSON + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: reportScheduleJSON},
		fakeResponse{status: 200, body: pausedScheduleJSON},
		fakeResponse{status: 200, body: reportScheduleJSON},
		fakeResponse{status: 200, body: reportScheduleJSON},
		fakeResponse{status: 201, body: `{"id":"rpr_3","object":"report_run","schedule_id":"rps_1","period_from":"2026-12-07T00:00:00Z","period_to":"2026-12-14T00:00:00Z","manual":true,"status":"pending","export_id":"exp_1","recipients":0,"created_at":"2026-12-14T05:00:00Z","sent_at":null}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + run("rpr_2", "") + `],"has_more":true,"next_cursor":"rpr_2"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + run("rpr_1", `,"status":"failed","error":"no recipient may see it"`) + `],"has_more":false,"next_cursor":"rpr_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"id":"rps_1","object":"report_schedule","deleted":true}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()

	s, err := c.Admin.ReportSchedules.Create(ctx, &ReportScheduleCreateParams{Kind: ReportSummary, Name: "Weekly sales",
		Frequency: ReportWeekly, Weekday: 1, Hour: Int(8), Currency: "INR", Recipients: []string{"usr_1", "usr_2"}}, WithIdempotencyKey("rps-1"))
	if err != nil || s.ID != "rps_1" || s.Kind != ReportSummary || s.Frequency != ReportWeekly || s.Weekday != 1 || s.Hour != 9 ||
		s.Status != ReportScheduleActive || s.NextRunAt == nil || len(s.Recipients) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	e, err := c.Admin.ReportSchedules.Create(ctx, &ReportScheduleCreateParams{Kind: ReportExport, Name: "Month end", Frequency: ReportMonthly,
		MonthDay: 1, Hour: Int(0), Objects: []string{ExportPayments, ExportRefunds}, Format: ExportFormatJSONL, Recipients: []string{"usr_1"}})
	if err != nil || e.MonthDay != 1 || e.Hour != 0 || len(e.Objects) != 2 || e.Format != "jsonl" || e.Status != ReportSchedulePaused || e.NextRunAt != nil {
		t.Fatalf("%+v %v", e, err)
	}
	page, err := c.Admin.ReportSchedules.List(ctx, &ListParams{Limit: 20})
	if err != nil || len(page.Data) != 1 || page.HasMore {
		t.Fatalf("%+v %v", page, err)
	}
	if _, err := c.Admin.ReportSchedules.Retrieve(ctx, "rps_1"); err != nil {
		t.Fatal(err)
	}
	p, err := c.Admin.ReportSchedules.Update(ctx, "rps_1", &ReportScheduleUpdateParams{Status: ReportSchedulePaused})
	if err != nil || p.Status != ReportSchedulePaused || p.NextRunAt != nil {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := c.Admin.ReportSchedules.Update(ctx, "rps_1", &ReportScheduleUpdateParams{Name: "Daily", Frequency: ReportDaily, Weekday: 3, MonthDay: 15,
		Hour: Int(0), Currency: String("USD"), Objects: []string{ExportInvoices}, Format: ExportFormatCSV, Recipients: []string{"usr_3"}, Status: ReportScheduleActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Admin.ReportSchedules.Update(ctx, "rps_1", &ReportScheduleUpdateParams{Currency: String("")}); err != nil {
		t.Fatal(err)
	}
	r, err := c.Admin.ReportSchedules.Send(ctx, "rps_1", WithIdempotencyKey("send-1"))
	if err != nil || r.ID != "rpr_3" || !r.Manual || r.Status != ReportRunPending || r.ExportID != "exp_1" || r.SentAt != nil || r.ScheduleID != "rps_1" {
		t.Fatalf("%+v %v", r, err)
	}
	runs, err := c.Admin.ReportSchedules.IterRuns(ctx, "rps_1", &ListParams{Limit: 1}).All()
	if err != nil || len(runs) != 2 || runs[0].ID != "rpr_2" || runs[0].SentAt == nil || runs[1].Status != ReportRunFailed ||
		runs[1].Error != "no recipient may see it" || runs[1].Recipients != 1 {
		t.Fatalf("%+v %v", runs, err)
	}
	if _, err := c.Admin.ReportSchedules.ListRuns(ctx, "rps_1", &ListParams{StartingAfter: "rpr_9"}); err != nil {
		t.Fatal(err)
	}
	d, err := c.Admin.ReportSchedules.Delete(ctx, "rps_1")
	if err != nil || d.ID != "rps_1" || d.Object != "report_schedule" || !d.Deleted {
		t.Fatalf("%+v %v", d, err)
	}

	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/admin/report_schedules", "", `{"kind":"summary","name":"Weekly sales","frequency":"weekly","weekday":1,"hour":8,"currency":"INR","recipients":["usr_1","usr_2"]}`},
		{"POST", "/v1/admin/report_schedules", "", `{"kind":"export","name":"Month end","frequency":"monthly","month_day":1,"hour":0,"objects":["payments","refunds"],"format":"jsonl","recipients":["usr_1"]}`},
		{"GET", "/v1/admin/report_schedules", "limit=20", ""},
		{"GET", "/v1/admin/report_schedules/rps_1", "", ""},
		{"PATCH", "/v1/admin/report_schedules/rps_1", "", `{"status":"paused"}`},
		{"PATCH", "/v1/admin/report_schedules/rps_1", "", `{"name":"Daily","frequency":"daily","weekday":3,"month_day":15,"hour":0,"currency":"USD","objects":["invoices"],"format":"csv","recipients":["usr_3"],"status":"active"}`},
		{"PATCH", "/v1/admin/report_schedules/rps_1", "", `{"currency":""}`},
		{"POST", "/v1/admin/report_schedules/rps_1/send", "", `{}`},
		{"GET", "/v1/admin/report_schedules/rps_1/runs", "limit=1", ""},
		{"GET", "/v1/admin/report_schedules/rps_1/runs", "limit=1&starting_after=rpr_2", ""},
		{"GET", "/v1/admin/report_schedules/rps_1/runs", "starting_after=rpr_9", ""},
		{"DELETE", "/v1/admin/report_schedules/rps_1", "", ""},
	})
	reqs := f.reqs()
	if key := reqs[0].Header.Get("Idempotency-Key"); key != "rps-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}
	if key := reqs[7].Header.Get("Idempotency-Key"); key != "send-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}
	for i, r := range reqs {
		if r.Header.Get("Authorization") != "Bearer sk_test_123" {
			t.Fatalf("request %d: no Authorization", i)
		}
		if ct := r.Header.Get("Content-Type"); (ct == "application/json") != (r.Body != "") {
			t.Fatalf("request %d: Content-Type %q with body %q", i, ct, r.Body)
		}
	}
}

func TestReportRecipients(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"usr_1","object":"report_recipient","name":"Asha","email":"asha@example.com","role":"owner"},{"id":"usr_2","object":"report_recipient","email":"ravi@example.com","role":"finance"}],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	l, err := c.Admin.ReportSchedules.ListRecipients(context.Background(), &ReportRecipientListParams{Kind: ReportExport})
	if err != nil || len(l.Data) != 2 || l.Data[0].ID != "usr_1" || l.Data[0].Name != "Asha" || l.Data[0].Email != "asha@example.com" ||
		l.Data[1].Name != "" || l.Data[1].Role != "finance" || l.HasMore {
		t.Fatalf("%+v %v", l, err)
	}
	checkRequests(t, f, []wantRequest{{"GET", "/v1/admin/report_recipients", "kind=export", ""}})
}
