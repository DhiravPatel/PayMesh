package messages

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
	"github.com/paymesh/paymesh/internal/webhooks"
)

// relay is the merchant's message endpoint: it records what it receives and answers with status.
type relay struct {
	mu     sync.Mutex
	got    [][]byte
	sig    []string
	ts     []string
	status int
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, b)
	r.sig = append(r.sig, req.Header.Get(webhooks.HeaderSignature))
	r.ts = append(r.ts, req.Header.Get(webhooks.HeaderTimestamp))
	w.WriteHeader(r.status)
}

type harness struct {
	t     *testing.T
	s     *Service
	d     *db.DB
	sc    db.Scope
	mux   *http.ServeMux
	relay *relay
	url   string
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
	h := &harness{t: t, d: d, sc: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_msg"), Environment: "test"}, mux: http.NewServeMux(),
		relay: &relay{status: 200}}
	srv := httptest.NewServer(h.relay)
	t.Cleanup(srv.Close)
	h.url = srv.URL + "/sms"
	h.s = &Service{DB: d, Vault: v, Log: log, Dest: webhooks.New(webhooks.Config{DB: d, Vault: v, Log: log, AllowPrivate: true})}
	h.s.Routes(h.mux)
	return h
}

func (h *harness) call(role, method, path, body string) (int, map[string]any) {
	h.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r = r.WithContext(httpx.WithPrincipal(r.Context(), &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: role,
		TenantID: h.sc.TenantID, Environment: h.sc.Environment}))
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (h *harness) send(m Message) int {
	h.t.Helper()
	var n int
	if err := h.d.Tenant(h.t.Context(), h.sc, func(tx db.Tx) error {
		var err error
		n, err = h.s.Send(h.t.Context(), tx, h.sc, m)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// run delivers every queued message once, as attempt attempt of maxAttempts.
func (h *harness) run(attempt int) {
	h.t.Helper()
	var list []*jobs.Job
	if err := h.d.System(h.t.Context(), func(tx db.Tx) error {
		rows, err := tx.Query(h.t.Context(), `SELECT id, kind, coalesce(tenant_id,''), coalesce(environment,''), payload, max_attempts FROM jobs WHERE kind = $1 ORDER BY id`, JobSend)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j := &jobs.Job{Attempts: attempt}
			if err := rows.Scan(&j.ID, &j.Kind, &j.TenantID, &j.Environment, &j.Payload, &j.MaxAttempts); err != nil {
				return err
			}
			list = append(list, j)
		}
		return rows.Err()
	}); err != nil {
		h.t.Fatal(err)
	}
	for _, j := range list {
		_ = h.s.handleSend(h.t.Context(), j)
	}
}

func (h *harness) messages() []map[string]any {
	h.t.Helper()
	code, out := h.call(auth.RoleOwner, "GET", "/v1/admin/customer_messages", "")
	if code != 200 {
		h.t.Fatalf("list: %d %v", code, out)
	}
	var list []map[string]any
	for _, m := range out["data"].([]any) {
		list = append(list, m.(map[string]any))
	}
	return list
}

// An endpoint receives each message it asked for, signed, with SMS text, the template and its
// variables; the record keeps no phone number in full and no content once delivered.
func TestMessageDelivery(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.call(auth.RoleReadOnly, "POST", "/v1/admin/message_endpoints", `{"url":"`+h.url+`","channel":"sms","kinds":["payment_link"]}`); code != 403 {
		t.Fatalf("read-only created an endpoint: %d", code)
	}
	for body, param := range map[string]string{
		`{"url":"` + h.url + `","channel":"pigeon","kinds":["payment_link"]}`: "channel",
		`{"url":"` + h.url + `","channel":"sms","kinds":["spam"]}`:            "kinds",
		`{"url":"` + h.url + `","channel":"sms","kinds":[]}`:                  "kinds",
	} {
		if code, out := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints", body); code != 400 || out["error"].(map[string]any)["param"] != param {
			t.Errorf("%s: %d %v", body, code, out)
		}
	}
	code, ep := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints", `{"url":"`+h.url+`","channel":"sms","kinds":["payment_link","receipt"]}`)
	secret, _ := ep["secret"].(string)
	if code != 201 || !strings.HasPrefix(secret, "whsec_") || ep["target"] == "" || strings.Contains(ep["target"].(string), "/sms") {
		t.Fatalf("create: %d %v", code, ep)
	}
	if code, _ := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints", `{"url":"`+h.url+`","channel":"sms","kinds":["receipt"]}`); code != 400 {
		t.Fatalf("a second sms endpoint: %d", code)
	}
	if code, out := h.call(auth.RoleOwner, "GET", "/v1/admin/message_endpoints", ""); code != 200 || len(out["data"].([]any)) != 1 ||
		out["data"].([]any)[0].(map[string]any)["secret"] != nil {
		t.Fatalf("list: %d %v", code, out)
	}

	msg := Message{Kind: KindPaymentLink, To: "+91 98000 00001", ObjectType: "payment_link", ObjectID: "plink_x", Text: "Shop asks you to pay INR 500.00",
		Variables: map[string]string{"merchant": "Shop", "url": "https://pay.example/pay/x"}}
	if n := h.send(msg); n != 1 {
		t.Fatalf("queued %d", n)
	}
	for name, m := range map[string]Message{
		"a kind the endpoint does not want": {Kind: KindSubscriptionFailed, To: "+919800000001", ObjectID: "sub_x"},
		"a number without its country":      {Kind: KindPaymentLink, To: "98000 00001", ObjectID: "plink_y"},
	} {
		if n := h.send(m); n != 0 {
			t.Errorf("%s: queued %d", name, n)
		}
	}
	h.run(1)
	if len(h.relay.got) != 1 {
		t.Fatalf("relay received %d", len(h.relay.got))
	}
	var p Payload
	if err := json.Unmarshal(h.relay.got[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.To != "+919800000001" || p.Channel != ChannelSMS || p.Template != KindPaymentLink || p.Text != msg.Text || p.Variables["url"] == "" ||
		p.ObjectID != "plink_x" || p.Livemode {
		t.Fatalf("payload %+v", p)
	}
	if err := webhooks.Verify(h.relay.sig[0], h.relay.ts[0], h.relay.got[0], []byte(secret), webhooks.SignatureTolerance, time.Now()); err != nil {
		t.Fatalf("signature: %v", err)
	}
	list := h.messages()
	if len(list) != 1 || list[0]["status"] != "sent" || list[0]["to"] == "+919800000001" || !strings.HasSuffix(list[0]["to"].(string), "0001") {
		t.Fatalf("record %v", list)
	}
	var left int
	if err := h.d.System(t.Context(), func(tx db.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM customer_messages WHERE payload_enc IS NOT NULL`).Scan(&left)
	}); err != nil || left != 0 {
		t.Fatalf("content kept after delivery: %d %v", left, err)
	}

	// A failing endpoint: 5xx is tried again, a refusal is final; either way the content goes.
	h.relay.status = 503
	h.send(Message{Kind: KindReceipt, To: "+919800000002", ObjectType: "payment", ObjectID: "pay_a", Text: "Receipt"})
	h.run(1)
	if m := h.messages()[0]; m["status"] != "queued" || m["last_error"] != "HTTP 503" {
		t.Fatalf("after a 503: %v", m)
	}
	h.run(maxAttempts)
	if m := h.messages()[0]; m["status"] != "failed" {
		t.Fatalf("after the last try: %v", m)
	}
	h.relay.status = 400
	h.send(Message{Kind: KindReceipt, To: "+919800000003", ObjectType: "payment", ObjectID: "pay_b", Text: "Receipt"})
	h.run(1)
	if m := h.messages()[0]; m["status"] != "failed" || m["last_error"] != "HTTP 400" {
		t.Fatalf("after a 400: %v", m)
	}

	// Test, pause, delete.
	h.relay.status = 200
	id := ep["id"].(string)
	if code, out := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints/"+id+"/test", `{"to":"+919800000004"}`); code != 200 || out["delivered"] != true {
		t.Fatalf("test: %d %v", code, out)
	}
	if code, _ := h.call(auth.RoleOwner, "PATCH", "/v1/admin/message_endpoints/"+id, `{"status":"paused"}`); code != 200 {
		t.Fatalf("pause: %d", code)
	}
	if n := h.send(msg); n != 0 {
		t.Fatalf("a paused endpoint got a message: %d", n)
	}
	if code, out := h.call(auth.RoleOwner, "DELETE", "/v1/admin/message_endpoints/"+id, ""); code != 200 || out["deleted"] != true {
		t.Fatalf("delete: %d %v", code, out)
	}
}

// One environment sends at most maxPerHour messages.
func TestMessageHourlyLimit(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.call(auth.RoleOwner, "POST", "/v1/admin/message_endpoints", `{"url":"`+h.url+`","channel":"whatsapp","kinds":["receipt"]}`); code != 201 {
		t.Fatal(code)
	}
	if err := h.d.System(t.Context(), func(tx db.Tx) error {
		_, err := tx.Exec(t.Context(), `INSERT INTO customer_messages (id, tenant_id, environment, endpoint_id, channel, kind, object_type, object_id, to_masked, status)
			SELECT 'msg_bulk' || i, $1, 'test', 'mep_x', 'whatsapp', 'receipt', 'payment', 'pay_x', '****', 'sent' FROM generate_series(1, $2::int) i`,
			h.sc.TenantID, maxPerHour)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := h.send(Message{Kind: KindReceipt, To: "+919800000005", ObjectID: "pay_y", Text: "Receipt"}); n != 0 {
		t.Fatalf("over the limit: queued %d", n)
	}
}

// Changing a message endpoint takes customers:read_pii and mandates:write besides webhooks:write
// (the endpoint receives full phone numbers and subscription manage links), and in live recent
// re-authentication, as for webhook endpoints.
func TestMessageEndpointManageScopes(t *testing.T) {
	h := newHarness(t)
	id := h.endpoint(h.url, "sms", `"receipt"`)
	errCode := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		c, _ := e["code"].(string)
		return c
	}
	for _, role := range []string{auth.RoleDeveloper, auth.RoleSupport, auth.RoleFinance} {
		if code, out := h.call(role, "POST", "/v1/admin/message_endpoints", `{"url":"`+h.url+`","channel":"whatsapp","kinds":["receipt"]}`); code != 403 || errCode(out) != "permission_denied" {
			t.Fatalf("%s create: %d %v", role, code, out)
		}
		if code, out := h.call(role, "PATCH", "/v1/admin/message_endpoints/"+id, `{"status":"paused"}`); code != 403 || errCode(out) != "permission_denied" {
			t.Fatalf("%s update: %d %v", role, code, out)
		}
		if code, out := h.call(role, "DELETE", "/v1/admin/message_endpoints/"+id, ``); code != 403 || errCode(out) != "permission_denied" {
			t.Fatalf("%s delete: %d %v", role, code, out)
		}
	}
	// The developer can still see the endpoints.
	if code, out := h.call(auth.RoleDeveloper, "GET", "/v1/admin/message_endpoints", ``); code != 200 {
		t.Fatalf("developer list: %d %v", code, out)
	}
	if code, out := h.call(auth.RoleAdmin, "PATCH", "/v1/admin/message_endpoints/"+id, `{"status":"paused"}`); code != 200 {
		t.Fatalf("admin update: %d %v", code, out)
	}

	// Live: a dashboard user who has not re-authenticated recently is refused.
	h.sc.Environment = "live"
	for _, c := range [][3]string{
		{"POST", "/v1/admin/message_endpoints", `{"url":"https://sms.example.com/x","channel":"sms","kinds":["receipt"]}`},
		{"PATCH", "/v1/admin/message_endpoints/" + id, `{"status":"active"}`},
		{"DELETE", "/v1/admin/message_endpoints/" + id, ``},
	} {
		if code, out := h.call(auth.RoleOwner, c[0], c[1], c[2]); code != 403 || errCode(out) != "reauthentication_required" {
			t.Fatalf("live %s without re-authentication: %d %v", c[0], code, out)
		}
	}
}
