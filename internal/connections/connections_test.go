package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/adapters/all"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/contract"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

type harness struct {
	t   *testing.T
	d   *db.DB
	v   *vault.Vault
	reg *registry.Registry
	mon *health.Monitor
	mux *http.ServeMux
	svc *Service
	s   db.Scope
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	d := testdb.New(t)
	contract.Events(t, d)
	h := &harness{t: t, d: d, s: db.Scope{TenantID: testdb.SeedTenant(t, d, "ten_conn"), Environment: "test"}}
	testdb.SeedTenant(t, d, "ten_other")
	key, err := vault.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	kek, err := vault.NewLocalKEK(key)
	if err != nil {
		t.Fatal(err)
	}
	h.v = vault.New(d, kek)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sbx := all.NewSandbox(all.SandboxConfig{Pool: d.Pool, BaseURL: "http://localhost:8080"})
	h.reg, err = registry.New(d, h.v, append(all.Providers(), sbx), "http://localhost:8080", true, log)
	if err != nil {
		t.Fatal(err)
	}
	h.mon = health.New(health.Config{}, nil)
	h.mux = http.NewServeMux()
	h.svc = New(Config{DB: d, Vault: h.v, Registry: h.reg, Health: h.mon, Log: log})
	h.svc.Routes(h.mux)
	return h
}

// secretRe matches the generated sandbox secret and the rotated test secret.
var secretRe = regexp.MustCompile(`whsec_[A-Za-z0-9]{32}|whsec_new_`)

func keyPrincipal(tenant, env string) *auth.Principal {
	return &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "secret", KeyID: "key_test", TenantID: tenant, Environment: env}
}

func (h *harness) do(p *auth.Principal, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(httpx.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	contract.Handler(h.t, h.mux).ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if secretRe.MatchString(rec.Body.String()) {
		h.t.Fatalf("%s %s leaked a credential value: %s", method, path, rec.Body.String())
	}
	return rec.Code, out
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestConnectionLifecycle(t *testing.T) {
	h := newHarness(t)
	p := keyPrincipal(h.s.TenantID, "test")

	// Adapters list: sandbox present, its generated webhook secret optional.
	code, out := h.do(p, "GET", "/v1/admin/adapters", nil)
	if code != 200 || out["object"] != "list" {
		t.Fatalf("adapters: %d %v", code, out)
	}
	var sandbox map[string]any
	for _, a := range out["data"].([]any) {
		if m := a.(map[string]any); m["code"] == "sandbox" {
			sandbox = m
		}
	}
	if sandbox == nil || sandbox["live_allowed"] != false || len(sandbox["methods"].([]any)) == 0 {
		t.Fatalf("sandbox adapter entry: %v", sandbox)
	}
	if c := sandbox["credentials"].([]any)[0].(map[string]any); c["optional"] != true || c["webhook"] != true {
		t.Fatalf("sandbox credential: %v", c)
	}

	// Validation failures.
	for _, tc := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"provider": "nope"}, "invalid_request"},
		{map[string]any{"provider": "sandbox", "credentials": map[string]any{"api_key": "x"}}, "invalid_request"},
		{map[string]any{"provider": "sandbox", "enabled_methods": []string{"emi"}}, "invalid_request"},
		{map[string]any{"provider": "sandbox", "settings": map[string]any{"bogus": 1}}, "invalid_request"},
		{map[string]any{"provider": "sandbox", "environment": "live"}, "invalid_request"},
		{map[string]any{"provider": "sandbox", "currencies": []string{"JPY"}}, "invalid_request"},
		{map[string]any{"provider": "sandbox", "unknown": true}, "unknown_field"},
		{map[string]any{"provider": "sandbox", "settings": map[string]any{"sandbox_profile": map[string]any{"idempotency": "maybe"}}}, "invalid_request"},
	} {
		if code, out := h.do(p, "POST", "/v1/admin/connections", tc.body); code >= 300 == false || errCode(out) != tc.code {
			t.Errorf("create %v: %d %v", tc.body, code, out)
		}
	}
	// The sandbox can never back a live connection (REQ-SBX-002).
	live := keyPrincipal(h.s.TenantID, "live")
	if code, out := h.do(live, "POST", "/v1/admin/connections", map[string]any{"provider": "sandbox"}); code != 400 {
		t.Fatalf("live sandbox: %d %v", code, out)
	}

	// Create: webhook secret generated, methods/currencies default to the capabilities.
	code, conn := h.do(p, "POST", "/v1/admin/connections", map[string]any{
		"provider": "sandbox", "display_name": "Primary sandbox", "currencies": []string{"inr"},
		"enabled_methods": map[string]any{"upi": []string{"intent", "qr"}, "card": []string{}},
		"limits":          map[string]any{"upi": map[string]any{"max_amount": 10000000}},
		"fees":            []any{map[string]any{"method": "upi", "percent_bps": 0, "fixed": 0, "currency": "INR"}},
		"settings":        map[string]any{"sandbox_profile": map[string]any{"idempotency": "weak"}},
	})
	if code != 201 {
		t.Fatalf("create: %d %v", code, conn)
	}
	id := conn["id"].(string)
	if conn["object"] != "provider_connection" || conn["status"] != "active" || conn["credentials_status"] != "valid" ||
		conn["webhook_url"] != "http://localhost:8080/hooks/sandbox/"+id || conn["livemode"] != false {
		t.Fatalf("connection: %v", conn)
	}
	if f := conn["credential_fields"].([]any); len(f) != 1 || f[0] != "webhook_secret" {
		t.Fatalf("credential_fields: %v", f)
	}
	if m := conn["enabled_methods"].([]any); len(m) != 2 || conn["enabled_flows"].(map[string]any)["upi"] == nil {
		t.Fatalf("methods: %v %v", m, conn["enabled_flows"])
	}
	if cur := conn["currencies"].([]any); cur[0] != "INR" {
		t.Fatalf("currencies: %v", cur)
	}

	// Other tenants cannot see it.
	if code, _ := h.do(keyPrincipal("ten_other", "test"), "GET", "/v1/admin/connections/"+id, nil); code != 404 {
		t.Fatalf("cross-tenant read: %d", code)
	}
	code, out = h.do(p, "GET", "/v1/admin/connections?limit=1", nil)
	if code != 200 || len(out["data"].([]any)) != 1 || out["has_more"] != false {
		t.Fatalf("list: %d %v", code, out)
	}

	// PATCH bumps config_version and revalidates against capabilities.
	code, upd := h.do(p, "PATCH", "/v1/admin/connections/"+id, map[string]any{"display_name": "Renamed",
		"settings": map[string]any{"wallets": []string{"paytm"}}})
	if code != 200 || upd["display_name"] != "Renamed" || upd["config_version"].(float64) != 2 {
		t.Fatalf("patch: %d %v", code, upd)
	}
	if s := upd["settings"].(map[string]any); s["sandbox_profile"] == nil || s["wallets"] == nil {
		t.Fatalf("settings not merged: %v", s)
	}
	if code, out := h.do(p, "PATCH", "/v1/admin/connections/"+id, map[string]any{"enabled_methods": []string{"bnpl"}}); code != 400 {
		t.Fatalf("patch unsupported method: %d %v", code, out)
	}
	if code, out := h.do(p, "PATCH", "/v1/admin/connections/"+id, map[string]any{"credentials": map[string]any{}}); code != 400 {
		t.Fatalf("patch credentials must be rejected: %d %v", code, out)
	}

	// Validate.
	code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/validate", nil)
	if code != 200 || out["valid"] != true {
		t.Fatalf("validate: %d %v", code, out)
	}

	// Rotation: dashboard users must have re-authenticated recently.
	user := &auth.Principal{Kind: auth.KindUser, UserID: "usr_1", Role: auth.RoleOwner, TenantID: h.s.TenantID, Environment: "test"}
	if code, out := h.do(user, "POST", "/v1/admin/connections/"+id+"/rotate_credentials",
		map[string]any{"credentials": map[string]any{"webhook_secret": "whsec_new_0123456789abcdef"}}); code != 403 || errCode(out) != "reauthentication_required" {
		t.Fatalf("rotate without reauth: %d %v", code, out)
	}
	now := time.Now()
	user.ReauthAt = &now
	if code, out := h.do(user, "POST", "/v1/admin/connections/"+id+"/rotate_credentials",
		map[string]any{"credentials": map[string]any{"webhook_secret": "whsec_new_0123456789abcdef"}, "overlap_hours": 169}); code != 400 {
		t.Fatalf("overlap above max: %d %v", code, out)
	}
	code, out = h.do(user, "POST", "/v1/admin/connections/"+id+"/rotate_credentials",
		map[string]any{"credentials": map[string]any{"webhook_secret": "whsec_new_0123456789abcdef"}, "overlap_hours": 2})
	if code != 200 || out["config_version"].(float64) != 3 {
		t.Fatalf("rotate: %d %v", code, out)
	}
	c, err := h.reg.Get(context.Background(), h.s, id)
	if err != nil {
		t.Fatal(err)
	}
	err = h.d.TenantRead(context.Background(), h.s, func(tx db.Tx) error {
		vs, err := h.v.GetSecretVersions(context.Background(), tx, registry.SecretRef(c), "webhook_secret")
		if err != nil {
			return err
		}
		defer func() {
			for _, s := range vs {
				s.Close()
			}
		}()
		if len(vs) != 2 || vs[0].Reveal() != "whsec_new_0123456789abcdef" || !strings.HasPrefix(vs[1].Reveal(), "whsec_") {
			t.Fatalf("expected new + previous webhook secret during overlap, got %d versions", len(vs))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Disable defaults to disabled_for_new_payments; enable restores.
	code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/disable", nil)
	if code != 200 || out["status"] != "disabled_for_new_payments" || out["disabled_at"] == nil {
		t.Fatalf("disable: %d %v", code, out)
	}
	if code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/disable", map[string]any{"status": "disabled"}); code != 200 || out["status"] != "disabled" {
		t.Fatalf("disable fully: %d %v", code, out)
	}
	if code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/enable", nil); code != 200 || out["status"] != "active" || out["disabled_at"] != nil {
		t.Fatalf("enable: %d %v", code, out)
	}

	// Health and overrides.
	code, out = h.do(p, "GET", "/v1/admin/connections/"+id+"/health", nil)
	if code != 200 || len(out["methods"].([]any)) != 2 {
		t.Fatalf("health: %d %v", code, out)
	}
	code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/health/override", map[string]any{"method": "upi", "state": "forced_open"})
	if code != 200 {
		t.Fatalf("override: %d %v", code, out)
	}
	if st := methodState(out, "upi"); st != "forced_open" {
		t.Fatalf("override state %q: %v", st, out)
	}
	var stored string
	_ = h.d.TenantRead(context.Background(), h.s, func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT coalesce(override,'') FROM connection_health WHERE connection_id=$1 AND tenant_id=$2 AND method='upi'`,
			id, h.s.TenantID).Scan(&stored)
	})
	if stored != "forced_open" {
		t.Fatalf("override not persisted: %q", stored)
	}
	if code, out = h.do(p, "POST", "/v1/admin/connections/"+id+"/health/override", map[string]any{"method": "upi", "state": "auto"}); code != 200 ||
		methodState(out, "upi") != "closed" {
		t.Fatalf("override auto: %d %v", code, out)
	}
	if code, _ = h.do(p, "POST", "/v1/admin/connections/"+id+"/health/override", map[string]any{"method": "upi", "state": "open"}); code != 400 {
		t.Fatalf("bad override state: %d", code)
	}

	// Capabilities.
	code, out = h.do(p, "GET", "/v1/admin/connections/"+id+"/capabilities", nil)
	if code != 200 || out["connection_id"] != id || out["sandbox"] != true {
		t.Fatalf("capabilities: %d %v", code, out)
	}

	// Every mutation is audited.
	var n int
	_ = h.d.System(context.Background(), func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE object_id=$1`, id).Scan(&n)
	})
	if n < 9 {
		t.Fatalf("audit events: %d", n)
	}

	// Read-only keys cannot mutate.
	ro := &auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", Scopes: []string{auth.ScopeConnectionsRead}, TenantID: h.s.TenantID, Environment: "test"}
	if code, out := h.do(ro, "POST", "/v1/admin/connections/"+id+"/disable", nil); code != 403 || errCode(out) != "permission_denied" {
		t.Fatalf("restricted key disable: %d %v", code, out)
	}
	if code, _ := h.do(ro, "GET", "/v1/admin/connections/"+id, nil); code != 200 {
		t.Fatalf("restricted key read: %d", code)
	}
}

func methodState(health map[string]any, method string) string {
	for _, m := range health["methods"].([]any) {
		mm := m.(map[string]any)
		if mm["method"] == method {
			return mm["state"].(string)
		}
	}
	return ""
}

func TestCreateRejectsInvalidCredentials(t *testing.T) {
	h := newHarness(t)
	p := keyPrincipal(h.s.TenantID, "test")
	// The sandbox validates its profile in ValidateCredentials: an unparseable duration is a
	// configuration the adapter rejects, so nothing is stored.
	code, out := h.do(p, "POST", "/v1/admin/connections", map[string]any{"provider": "sandbox",
		"settings": map[string]any{"sandbox_profile": map[string]any{"visibility_delay": "soon"}}})
	if code != 422 || errCode(out) != "credentials_invalid" {
		t.Fatalf("expected credentials_invalid, got %d %v", code, out)
	}
	var n int
	_ = h.d.System(context.Background(), func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM provider_connections) + (SELECT count(*) FROM secrets)`).Scan(&n)
	})
	if n != 0 {
		t.Fatalf("rejected connection left %d rows", n)
	}
}
