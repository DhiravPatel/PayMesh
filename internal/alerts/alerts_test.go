package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

type discard struct{}

func (discard) Send(context.Context, string, string, []byte) error { return nil }

type harness struct {
	t   *testing.T
	s   *Service
	d   *db.DB
	now time.Time
	ten string
	mux *http.ServeMux
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	kek, err := vault.NewLocalKEK([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &harness{t: t, d: d, now: time.Now().UTC().Truncate(time.Millisecond), ten: testdb.SeedTenant(t, d, "ten_alerts"), mux: http.NewServeMux()}
	h.s = &Service{DB: d, Vault: v, Log: log, BaseURL: "https://pay.example.com", Now: func() time.Time { return h.now },
		Dest: webhooks.New(webhooks.Config{DB: d, Vault: v, Log: log, AllowPrivate: true}),
		Mail: &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: discard{}, Sealer: v, BaseURL: "https://pay.example.com"}}
	h.s.Routes(h.mux)
	if err := d.System(t.Context(), func(tx db.Tx) error {
		_, err := auth.CreateUser(t.Context(), tx, "owner@example.com", "", "a-very-long-password", h.ten, auth.RoleOwner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if err := h.d.System(h.t.Context(), func(tx db.Tx) error { _, err := tx.Exec(h.t.Context(), q, args...); return err }); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) connection(id, env string) {
	h.exec(`INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies)
		VALUES ($1,$2,$3,'razorpay','Razorpay <main>','active','{}','{INR}')`, id, h.ten, env)
}

func (h *harness) evaluate() {
	h.t.Helper()
	if err := h.s.Evaluate(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) jobs(kind string) (out []*jobs.Job) {
	h.t.Helper()
	if err := h.d.System(h.t.Context(), func(tx db.Tx) error {
		rows, err := tx.Query(h.t.Context(), `SELECT id, kind, coalesce(tenant_id,''), coalesce(environment,''), payload, max_attempts FROM jobs WHERE kind = $1 ORDER BY id`, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j := &jobs.Job{Attempts: 1}
			if err := rows.Scan(&j.ID, &j.Kind, &j.TenantID, &j.Environment, &j.Payload, &j.MaxAttempts); err != nil {
				return err
			}
			out = append(out, j)
		}
		return rows.Err()
	}); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *harness) call(role, env, method, path, body string) (int, map[string]any) {
	h.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r = r.WithContext(httpx.WithPrincipal(r.Context(), &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: role, TenantID: h.ten, Environment: env}))
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		h.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w.Code, out
}

// Every rule finds its problem, and only that one.
func TestRules(t *testing.T) {
	h := newHarness(t)
	h.evaluate()
	if code, out := h.call(auth.RoleReadOnly, "live", "GET", "/v1/admin/alerts", ""); code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("a new tenant has alerts: %d %v", code, out)
	}
	for _, c := range []string{"payment_attempts", "outbox_events", "webhook_deliveries", "disputes", "reconciliation_items"} {
		h.exec(`ALTER TABLE ` + c + ` DISABLE TRIGGER USER`)
	}
	h.connection("conn_1", "live")
	h.connection("conn_2", "live")
	h.exec(`UPDATE provider_connections SET credentials_status = 'invalid' WHERE id = 'conn_1' AND tenant_id = $1`, h.ten)
	h.exec(`INSERT INTO connection_health (connection_id, tenant_id, environment, method, breaker_state, window_stats, notified_state, override, updated_at) VALUES
		('conn_1',$1,'live','upi','open','{}','open',NULL,$2), ('conn_1',$1,'live','card','open','{}','open','forced_open',$2),
		('conn_2',$1,'live','upi','open','{}','open',NULL,$3), ('conn_2',$1,'live','card','closed','{}','closed',NULL,$2)`, h.ten, h.now, h.now.Add(-time.Hour))
	rollup := func(gran string, at time.Time, method string, ok, failed int) {
		h.exec(`INSERT INTO analytics_rollups (tenant_id, environment, granularity, bucket, kind, method, currency, total, succeeded, failed)
			VALUES ($1,'live',$2,$3,'attempt',$4,'INR',$5,$6,$7)`, h.ten, gran, at, method, ok+failed, ok, failed)
	}
	yesterday := h.now.Truncate(time.Hour).Add(-24 * time.Hour)
	for m, failed := range map[string]int{"card": 60, "upi": 25, "wallet": 60} { // 80% against 60% and 89%
		base := 800
		if m == "wallet" {
			base = 80 // too little history
		}
		rollup("hour", yesterday, m, base, base/4)
		rollup("minute", h.now.Add(-5*time.Minute).Truncate(time.Minute), m, 200-failed/2, failed*2)
	}
	h.exec(`INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, api_version, status) VALUES ('whe_1',$1,'live','https://shop.example/hooks?key=secret','{*}','2026-12-01','active')`, h.ten)
	h.exec(`INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status, last_attempt_at) VALUES ($1,'live','whe_1','evt_1','dead',$2),
		($1,'live','whe_1','evt_2','dead',$2), ($1,'live','whe_1','evt_3','dead',$3), ($1,'live','whe_1','evt_4','failed',$2)`, h.ten, h.now, h.now.Add(-8*24*time.Hour))
	h.exec(`INSERT INTO disputes (id, tenant_id, environment, payment_id, attempt_id, connection_id, provider_dispute_id, amount, currency, reason, status, evidence_due_by) VALUES
		('dsp_1',$1,'live','pay_1','att_1','conn_1','d1',100,'INR','fraud','needs_response',$2), ('dsp_2',$1,'live','pay_1','att_1','conn_1','d2',100,'INR','fraud','needs_response',$3),
		('dsp_3',$1,'live','pay_1','att_1','conn_1','d3',100,'INR','fraud','won',$2)`, h.ten, h.now.Add(5*24*time.Hour), h.now.Add(9*24*time.Hour))
	h.exec(`INSERT INTO reconciliation_runs (id, tenant_id, environment, connection_id, source, period_start, period_end, status) VALUES
		('rcn_1',$1,'live','conn_1','file','2026-12-01','2026-12-01','completed'), ('rcn_2',$1,'live','conn_2','file','2026-12-01','2026-12-01','completed')`, h.ten)
	h.exec(`UPDATE tenants SET settings = '{"reconciliation_alert_threshold": 500}' WHERE id = $1`, h.ten)
	h.exec(`INSERT INTO reconciliation_items (id, tenant_id, environment, run_id, outcome, details, amount_difference, status) VALUES
		('rci_1',$1,'live','rcn_1','amount_mismatch','{}',-400,'open'), ('rci_2',$1,'live','rcn_1','amount_mismatch','{}',200,'open'),
		('rci_3',$1,'live','rcn_2','amount_mismatch','{}',500,'open'), ('rci_4',$1,'live','rcn_2','missing_in_paymesh','{}',NULL,'resolved')`, h.ten)
	h.exec(`INSERT INTO outbox_events (id, tenant_id, environment, type, object_type, object_id, sequence, payload, created_at) VALUES
		('evt_1',$1,'live','payment.capture_failed','payment','pay_1',1,'{}',$2), ('evt_2',$1,'live','payment.duplicate_detected','payment','pay_2',1,'{}',$2),
		('evt_3',$1,'live','payment.capture_failed','payment','pay_3',1,'{}',$3)`, h.ten, h.now.Add(-time.Hour), h.now.Add(-25*time.Hour))
	if err := h.d.System(t.Context(), func(tx db.Tx) error {
		for action, pay := range map[string]string{"payment.refunded_twice": "pay_4", "payment.money_held": "pay_5"} {
			if _, err := audit.Write(t.Context(), tx, audit.Event{TenantID: h.ten, Environment: "live", Action: action, ObjectType: "payment", ObjectID: pay}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.evaluate()
	_, out := h.call(auth.RoleReadOnly, "live", "GET", "/v1/admin/alerts?status=open&limit=100", "")
	var got []string
	for _, a := range out["data"].([]any) {
		o := a.(map[string]any)
		// Every link says which mode and account its object is in.
		path, ok := strings.CutSuffix(o["url"].(string), "?mode=live&account="+h.ten)
		if !ok {
			t.Errorf("url %s", o["url"])
		}
		got = append(got, fmt.Sprintf("%s: %s %s", o["kind"], o["summary"], strings.TrimPrefix(path, "https://pay.example.com/dashboard")))
	}
	slices.Sort(got)
	want := []string{
		"breaker_open: Razorpay <main> is failing for upi payments, so new payments avoid it. /providers/conn_1",
		"capture_failed: A capture of payment pay_1 failed: the money has not arrived. /payments/pay_1",
		"credentials_invalid: razorpay refuses the credentials of Razorpay <main>. Update them. /providers/conn_1",
		"dispute_deadline: Dispute dsp_1 needs your evidence by " + h.now.Add(5*24*time.Hour).Format("2 Jan 15:04 MST") + ". /disputes/dsp_1",
		"duplicate_charge: The customer was charged twice for payment pay_2. Check that the duplicate is refunded. /payments/pay_2",
		"money_held: The customer's money is still held for payment pay_5, which nobody will collect. PayMesh could not release it: void it in the provider's dashboard. /payments/pay_5",
		"reconciliation_discrepancy: 2 records of Razorpay <main> do not match PayMesh. /reconciliation/rcn_1",
		"refunded_twice: A refund of payment pay_4 that the provider did not know has gone through after all, and it was made again. The customer probably got the money twice. /payments/pay_4",
		"success_rate_drop: card payments succeed 59% of the time, usually 80% at this hour. /analytics",
		"webhook_delivery_failed: PayMesh gave up sending 2 events to shop.example. Fix the endpoint and redeliver. /webhooks/whe_1",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Without a channel the live environment's owner gets them, one e-mail per kind.
	if n := len(h.jobs(notify.JobKind)); n != len(want) {
		t.Fatalf("%d e-mails, want %d", n, len(want))
	}

	// Closer to the deadline it is sent again, more urgently.
	h.now = h.now.Add(4*24*time.Hour + time.Hour)
	before := len(h.jobs(notify.JobKind))
	h.evaluate()
	var sev string
	if err := h.d.System(t.Context(), func(tx db.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT severity FROM alerts WHERE subject = 'dsp_1' AND tenant_id = $1`, h.ten).Scan(&sev)
	}); err != nil || sev != critical || len(h.jobs(notify.JobKind)) == before {
		t.Fatalf("escalation: %s %v", sev, err)
	}
}

func TestUnknownOutcomes(t *testing.T) {
	h := newHarness(t)
	open := func() int {
		h.t.Helper()
		h.evaluate()
		_, out := h.call(auth.RoleReadOnly, "live", "GET", "/v1/admin/alerts?status=open", "")
		return len(out["data"].([]any))
	}
	attempt := func(id string, age time.Duration) {
		h.t.Helper()
		h.exec(`INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, status, capture_method, expires_at)
			VALUES ($1,$2,'live',$1,100,'INR','processing','automatic',now())`, "pay_"+id, h.ten)
		h.exec(`INSERT INTO payment_attempts (id, tenant_id, environment, payment_id, sequence, connection_id, adapter_code, adapter_version, routing_decision_id, provider_reference, status, amount, currency, method_type, created_at)
			VALUES ($1,$2,'live',$3,1,'conn_1','razorpay','1','rtd_1',$1,'unknown',100,'INR','upi',$4)`, "att_"+id, h.ten, "pay_"+id, h.now.Add(-age))
	}
	h.connection("conn_1", "live")
	attempt("a", time.Minute)
	attempt("b", time.Minute)
	if open() != 0 {
		t.Fatal("two recent unknown attempts raised an alert")
	}
	attempt("c", time.Minute)
	if open() != 1 {
		t.Fatal("three unknown of three attempts raised none")
	}
	h.exec(`DELETE FROM payment_attempts WHERE tenant_id = $1`, h.ten)
	h.now = h.now.Add(11 * time.Minute)
	if open() != 0 {
		t.Fatal("the alert did not end")
	}
	attempt("d", 2*time.Hour)
	if open() != 1 {
		t.Fatal("an attempt unknown for two hours raised none")
	}
}

// Channels: who gets what, flapping, retries, signatures and secrecy of the URL.
func TestChannels(t *testing.T) {
	h := newHarness(t)
	type received struct {
		path, body string
		head       http.Header
	}
	var got []received
	var status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, received{r.URL.Path, string(b), r.Header})
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	create := func(body string) map[string]any {
		t.Helper()
		code, out := h.call(auth.RoleDeveloper, "test", "POST", "/v1/admin/alert_channels", body)
		if code != 201 || strings.Contains(fmt.Sprint(out), "T0KEN") {
			t.Fatalf("create: %d %v", code, out)
		}
		return out
	}
	slack := create(`{"type":"slack","name":"Ops","url":"` + srv.URL + `/slack/T0KEN"}`)
	create(`{"type":"teams","name":"Ops","url":"` + srv.URL + `/teams/T0KEN","alerts":["breaker_open"]}`)
	hook := create(`{"type":"webhook","name":"Pager","url":"` + srv.URL + `/hook/T0KEN","alerts":["breaker_open"]}`)
	create(`{"type":"webhook","name":"Disputes","url":"` + srv.URL + `/other","alerts":["dispute_deadline"]}`)
	create(`{"type":"email","name":"Team","email":"ops@example.com"}`)
	for _, bad := range []string{`{"type":"slack","name":"x","url":"http://169.254.169.254/"}`, `{"type":"sms","name":"x"}`, `{"type":"email","name":"x","email":"a@b.example, c@d.example"}`,
		`{"type":"slack","name":"","url":"` + srv.URL + `"}`, `{"type":"slack","name":"x","url":"` + srv.URL + `","alerts":["nope"]}`} {
		if code, out := h.call(auth.RoleOwner, "test", "POST", "/v1/admin/alert_channels", bad); code < 400 || code >= 500 {
			t.Errorf("%s accepted: %d %v", bad, code, out)
		}
	}
	if code, _ := h.call(auth.RoleSupport, "test", "POST", "/v1/admin/alert_channels", `{}`); code != 403 {
		t.Fatalf("support may create channels: %d", code)
	}

	h.connection("conn_1", "test")
	breaker := func(state string) {
		h.exec(`INSERT INTO connection_health (connection_id, tenant_id, environment, method, breaker_state, window_stats, notified_state, updated_at) VALUES ('conn_1',$1,'test','upi',$2,'{}',$2,$3)
			ON CONFLICT (connection_id, method) DO UPDATE SET notified_state = $2, updated_at = $3`, h.ten, state, h.now)
	}
	messages := func(want int) {
		t.Helper()
		h.evaluate()
		if n := len(h.jobs(JobSend)); n != want {
			t.Fatalf("%d messages, want %d", n, want)
		}
	}
	breaker("open")
	messages(3)
	for range 3 { // a breaker that comes and goes is one alert
		h.now = h.now.Add(2 * time.Minute)
		breaker("closed")
		messages(3)
		h.now = h.now.Add(2 * time.Minute)
		breaker("open")
		messages(3)
	}
	if n := len(h.jobs(notify.JobKind)); n != 1 {
		t.Fatalf("%d e-mails, want 1", n)
	}
	for _, j := range h.jobs(JobSend) {
		if strings.Contains(string(j.Payload), "T0KEN") {
			t.Fatal("the URL is in the jobs table")
		}
		if err := h.s.handleSend(t.Context(), j); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 3 || !strings.Contains(got[0].body, "lt;main") || !strings.Contains(got[1].body, `"AdaptiveCard"`) {
		t.Fatalf("%+v", got)
	}
	m := got[2]
	if err := webhooks.Verify(m.head.Get(webhooks.HeaderSignature), m.head.Get(webhooks.HeaderTimestamp), []byte(m.body), []byte(hook["secret"].(string)), time.Hour, h.now); err != nil {
		t.Fatalf("signature: %v", err)
	}
	if !strings.Contains(m.body, `"object":"alert_notification"`) || !strings.Contains(m.body, `"change":"opened"`) {
		t.Fatal(m.body)
	}

	breaker("closed")
	h.now = h.now.Add(11 * time.Minute)
	messages(6)
	// The end is sent; a failing channel retries, then shows the error.
	j := h.jobs(JobSend)[3]
	status.Store(503)
	if err := h.s.handleSend(t.Context(), j); err == nil {
		t.Fatal("503 not retried")
	}
	status.Store(404)
	if err := h.s.handleSend(t.Context(), j); err != nil {
		t.Fatalf("404 retried: %v", err)
	}
	if !strings.Contains(got[3].body, "Ended: ") {
		t.Fatal(got[3].body)
	}
	id := slack["id"].(string)
	channel := func() map[string]any {
		_, out := h.call(auth.RoleReadOnly, "test", "GET", "/v1/admin/alert_channels", "")
		return out["data"].([]any)[0].(map[string]any)
	}
	if c := channel(); c["id"] != id || c["last_error"] != "HTTP 404" {
		t.Fatalf("%v", c)
	}
	if _, out := h.call(auth.RoleOwner, "test", "POST", "/v1/admin/alert_channels/"+id+"/test", `{}`); out["sent"] != false || out["error"] != "HTTP 404" {
		t.Fatalf("%v", out)
	}
	status.Store(200)
	if _, out := h.call(auth.RoleOwner, "test", "POST", "/v1/admin/alert_channels/"+id+"/test", `{}`); out["sent"] != true {
		t.Fatalf("%v", out)
	}
	if c := channel(); c["last_error"] != nil || c["last_sent_at"] == nil {
		t.Fatalf("%v", c)
	}
	if code, out := h.call(auth.RoleOwner, "test", "PATCH", "/v1/admin/alert_channels/"+id, `{"status":"paused"}`); code != 200 || out["status"] != "paused" {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ := h.call(auth.RoleOwner, "live", "DELETE", "/v1/admin/alert_channels/"+id, ""); code != 404 {
		t.Fatalf("deleted from the other environment: %d", code)
	}
	if code, out := h.call(auth.RoleOwner, "test", "DELETE", "/v1/admin/alert_channels/"+id, ""); code != 200 || out["deleted"] != true {
		t.Fatalf("%d %v", code, out)
	}
	if err := h.s.handleSend(t.Context(), j); err != nil {
		t.Fatalf("message for a deleted channel: %v", err)
	}
}
