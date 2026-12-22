package golive

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/connections"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/payments"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type harness struct {
	t      *testing.T
	d      *db.DB
	tenant string
	conns  *connections.Service
	svc    *Service
	mux    *http.ServeMux
}

func newHarness(t *testing.T, in Instance) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	h := &harness{t: t, d: d, tenant: testdb.SeedTenant(t, d, "ten_golive")}
	testdb.SeedTenant(t, d, "ten_other")
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	v := vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sbx := all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	reg, err := registry.New(d, v, append(all.Providers(), sbx), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	reg.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"object":"list","data":[],"has_more":false}`))}, nil
	})
	h.conns = connections.New(connections.Config{DB: d, Vault: v, Registry: reg, Health: health.New(health.Config{}, nil), Log: log})
	h.svc = New(Config{DB: d, Connections: h.conns, Instance: in, Log: log})
	h.mux = http.NewServeMux()
	h.conns.Routes(h.mux)
	h.svc.Routes(h.mux)
	return h
}

func liveKey(tenant string) *auth.Principal {
	return &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_live", TenantID: tenant, Environment: "live"}
}

func (h *harness) do(p *auth.Principal, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if err := h.d.System(context.Background(), func(tx db.Tx) error {
		_, err := tx.Exec(context.Background(), q, args...)
		return err
	}); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

// report reads the report and indexes its items by id.
func (h *harness) report() (map[string]any, map[string]map[string]any) {
	h.t.Helper()
	code, out := h.do(liveKey(h.tenant), "GET", "/v1/admin/go_live", nil)
	if code != 200 {
		h.t.Fatalf("go_live: %d %v", code, out)
	}
	items := map[string]map[string]any{}
	for _, x := range out["items"].([]any) {
		it := x.(map[string]any)
		items[it["id"].(string)] = it
	}
	return out, items
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

var production = Instance{PublicBaseURL: "https://pay.example.com", EnvironmentMode: "production", EmailTransport: "smtp", Heartbeat: true}

// A new account is not ready, and the report says what is missing and where to fix it.
func TestNewAccountIsNotReady(t *testing.T) {
	h := newHarness(t, Instance{PublicBaseURL: "http://localhost:8090", EnvironmentMode: "development", EmailTransport: "off", SandboxEnabled: true})
	out, items := h.report()
	if out["ready"] != false || out["status"] != "not_ready" || out["object"] != "go_live_report" {
		t.Fatalf("report: %v", out)
	}
	want := map[string]string{"public_url": Fail, "production_mode": Fail, "email": Warn, "sandbox": Warn, "outside_monitoring": Warn,
		"live_connection": Fail, "connections_checked": Warn, "routing_policy": Pass, "webhook_endpoint": Warn,
		"alert_channel": Warn, "two_step": Warn, "live_api_key": Warn}
	for id, status := range want {
		it, ok := items[id]
		if !ok {
			t.Errorf("no %s item", id)
			continue
		}
		if it["status"] != status {
			t.Errorf("%s: %v, want %s (%v)", id, it["status"], status, it["message"])
		}
		if it["message"] == "" || it["title"] == "" {
			t.Errorf("%s has no title or message", id)
		}
	}
	if len(items) != len(want) {
		t.Errorf("%d items, want %d", len(items), len(want))
	}
	if items["live_connection"]["fix"] != "/providers" || items["two_step"]["fix"] != "/settings/security" {
		t.Errorf("fix links: %v %v", items["live_connection"]["fix"], items["two_step"]["fix"])
	}
	if out["failed"].(float64) != 3 || out["checklist_url"] != ChecklistURL {
		t.Errorf("counts: %v", out)
	}
}

// Only people who run the account read it, and a test key never sees the live environment.
func TestGoLiveAccess(t *testing.T) {
	h := newHarness(t, production)
	for name, c := range map[string]struct {
		p    *auth.Principal
		code int
	}{
		"live key":       {liveKey(h.tenant), 200},
		"test key":       {&auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", TenantID: h.tenant, Environment: "test"}, 403},
		"restricted key": {&auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", TenantID: h.tenant, Environment: "live", Scopes: []string{auth.ScopeConnectionsRead}}, 403},
		"developer":      {&auth.Principal{Kind: auth.KindUser, UserID: "usr_d", Role: auth.RoleDeveloper, TenantID: h.tenant, Environment: "test"}, 200},
		"support":        {&auth.Principal{Kind: auth.KindUser, UserID: "usr_s", Role: auth.RoleSupport, TenantID: h.tenant, Environment: "live"}, 403},
	} {
		code, out := h.do(c.p, "GET", "/v1/admin/go_live", nil)
		if code != c.code || (code == 403 && errCode(out) != "permission_denied") {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
}

// Each item follows what the account actually has, and a connection enabled without its check is
// named with the steps still open.
func TestReadinessFollowsTheAccount(t *testing.T) {
	h := newHarness(t, production)
	ctx := context.Background()
	live := liveKey(h.tenant)
	create := func(name string) string {
		t.Helper()
		code, out := h.do(live, "POST", "/v1/admin/connections", map[string]any{"provider": "stripe", "display_name": name,
			"enabled_methods": []string{"card"}, "currencies": []string{"USD"}, "status": "active", "skip_check": true,
			"skip_check_reason": "Tested by hand at Stripe",
			"credentials": map[string]any{"secret_key": "sk_live_0123456789abcdef", "publishable_key": "pk_live_0123456789abcdef",
				"webhook_secret": "whsec_0123456789abcdef"}})
		if code != 201 {
			t.Fatalf("create %s: %d %v", name, code, out)
		}
		return out["id"].(string)
	}
	first := create("Stripe main")
	out, items := h.report()
	if items["live_connection"]["status"] != Pass || items["connections_checked"]["status"] != Warn {
		t.Fatalf("one unproved connection: %v %v", items["live_connection"], items["connections_checked"])
	}
	objs := items["connections_checked"]["objects"].([]any)
	if len(objs) != 1 || objs[0].(map[string]any)["id"] != first || !strings.Contains(objs[0].(map[string]any)["detail"].(string), "payment") {
		t.Fatalf("the unproved connection is not named with its open steps: %v", objs)
	}
	if out["ready"] != true || out["status"] != "ready_with_warnings" {
		t.Fatalf("warnings alone keep the account ready: %v", out)
	}

	// Proving every step clears the warning.
	sc := db.Scope{TenantID: h.tenant, Environment: "live"}
	prove := func(id string) {
		t.Helper()
		for _, check := range []string{registry.CheckPayment, registry.CheckWebhook, registry.CheckStatusLookup, registry.CheckRefund} {
			if ok, err := h.conns.Proved(ctx, sc, payments.Proof{ConnectionID: id, Check: check, PaymentID: "pay_1", RefundID: "re_1", StartedAt: time.Now()}); err != nil || !ok {
				t.Fatalf("prove %s: %v %v", check, ok, err)
			}
		}
	}
	prove(first)
	if _, items = h.report(); items["connections_checked"]["status"] != Pass {
		t.Fatalf("proved connection: %v", items["connections_checked"])
	}

	// A second connection without a default policy routes in creation order.
	prove(create("Stripe backup"))
	if _, items = h.report(); items["routing_policy"]["status"] != Warn {
		t.Fatalf("two connections, no policy: %v", items["routing_policy"])
	}
	h.exec(`INSERT INTO routing_policies (id, tenant_id, environment, name, active_version, is_default) VALUES ('rp_live', $1, 'live', 'Main', 1, true)`, h.tenant)
	h.exec(`INSERT INTO routing_policies (id, tenant_id, environment, name, active_version, is_default) VALUES ('rp_test', $1, 'test', 'Test', 1, true)`, "ten_other")

	// Rejected keys fail the report.
	h.exec(`UPDATE provider_connections SET credentials_status='invalid' WHERE id=$1`, first)
	out, items = h.report()
	if items["connections_checked"]["status"] != Fail || out["ready"] != false {
		t.Fatalf("refused keys: %v", items["connections_checked"])
	}
	h.exec(`UPDATE provider_connections SET credentials_status='valid' WHERE id=$1`, first)

	// Webhooks: a failing endpoint fails; a test endpoint does not count.
	h.exec(`INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, api_version, status) VALUES ('we_test', $1, 'test', 'https://shop.example.com/hooks', '{*}', '2026-12-01', 'active')`, h.tenant)
	if _, items = h.report(); items["webhook_endpoint"]["status"] != Warn {
		t.Fatalf("a test endpoint counted for live: %v", items["webhook_endpoint"])
	}
	h.exec(`INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, api_version, status, failing_since) VALUES ('we_live', $1, 'live', 'https://shop.example.com/hooks', '{*}', '2026-12-01', 'active', now())`, h.tenant)
	if out, items = h.report(); items["webhook_endpoint"]["status"] != Fail || out["ready"] != false {
		t.Fatalf("failing endpoint: %v", items["webhook_endpoint"])
	}
	h.exec(`UPDATE webhook_endpoints SET failing_since=NULL WHERE id='we_live'`)

	// Alerts, two-step verification and a live key.
	h.exec(`INSERT INTO alert_channels (id, tenant_id, environment, type, name, target, alerts) VALUES ('ach_1', $1, 'live', 'slack', 'Ops', 'https://hooks.slack.com/services/x', '{*}')`, h.tenant)
	h.exec(`UPDATE tenants SET settings = settings || '{"require_mfa":"admins"}' WHERE id=$1`, h.tenant)
	h.exec(`INSERT INTO api_keys (id, lookup_id, tenant_id, environment, kind, name, display, verifier, scopes) VALUES ('key_l', 'lk1', $1, 'live', 'secret', 'Server', 'sk_live_…abcd', '\x00', '{}')`, h.tenant)
	h.exec(`INSERT INTO api_keys (id, lookup_id, tenant_id, environment, kind, name, display, verifier, scopes, revoked_at) VALUES ('key_r', 'lk2', $1, 'live', 'secret', 'Old', 'sk_live_…efgh', '\x00', '{}', now())`, h.tenant)

	out, items = h.report()
	for id, it := range items {
		if it["status"] != Pass {
			t.Errorf("%s: %v (%v)", id, it["status"], it["message"])
		}
	}
	if out["status"] != "ready" || out["warnings"].(float64) != 0 {
		t.Fatalf("everything set up: %v", out)
	}

	// An alert channel whose latest message failed is a warning.
	h.exec(`UPDATE alert_channels SET last_error='403 from Slack', last_error_at=now() WHERE id='ach_1'`)
	if _, items = h.report(); items["alert_channel"]["status"] != Warn {
		t.Fatalf("broken channel: %v", items["alert_channel"])
	}
}

func TestLocalHosts(t *testing.T) {
	for h, want := range map[string]bool{"localhost": true, "app.localhost": true, "127.0.0.1": true, "10.0.0.4": true,
		"192.168.1.9": true, "::1": true, "paymesh.local": true, "pay.example.com": false, "34.120.1.2": false} {
		if localHost(h) != want {
			t.Errorf("%s: %v", h, !want)
		}
	}
}
