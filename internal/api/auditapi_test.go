package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

// A-4: API keys read the audit log of their own environment (plus the tenant-level events that
// belong to none), like every other resource: a test key must not read live key creations,
// refunds or settings changes. Dashboard sessions see every environment and may filter with
// ?environment=.
func TestAuditEventsEnvironmentScope(t *testing.T) {
	it := newITest(t)
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		for _, e := range []audit.Event{
			{Environment: "test", Action: "api_key.created", ObjectID: "key_test_evt"},
			{Environment: "live", Action: "refund.created", ObjectID: "rfd_live_evt", Details: map[string]any{"amount": 123456}},
			{Action: "user.invited", ObjectID: "usr_tenant_evt"},
		} {
			e.TenantID = it.s.TenantID
			if _, err := audit.Write(it.ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check := func(name string, r resp, have, lack []string) {
		t.Helper()
		if r.code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, r.code, r.body)
		}
		for _, id := range have {
			if !strings.Contains(string(r.body), `"`+id+`"`) {
				t.Errorf("%s: %s missing", name, id)
			}
		}
		for _, id := range lack {
			if strings.Contains(string(r.body), `"`+id+`"`) {
				t.Errorf("%s: %s listed", name, id)
			}
		}
	}
	skTest := bearerH(it.key(it.s.TenantID, "test", "secret"))
	skLive := bearerH(it.key(it.s.TenantID, "live", "secret"))
	check("sk_test", it.call("GET", "/v1/admin/audit_events?limit=100", "", skTest...),
		[]string{"key_test_evt", "usr_tenant_evt"}, []string{"rfd_live_evt"})
	check("sk_live", it.call("GET", "/v1/admin/audit_events?limit=100", "", skLive...),
		[]string{"rfd_live_evt", "usr_tenant_evt"}, []string{"key_test_evt"})
	if r := it.call("GET", "/v1/admin/audit_events?environment=live", "", skTest...); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("sk_test asking for live events: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/admin/audit_events?environment=prod", "", skTest...); r.code != http.StatusBadRequest || r.errCode() != "invalid_request" {
		t.Fatalf("bad environment: %d %s", r.code, r.body)
	}

	const email, pw = "auditor-env@example.com", "correct horse battery staple"
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := auth.CreateUser(it.ctx, tx, email, "Auditor", pw, it.s.TenantID, auth.RoleAuditor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := it.call("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+pw+`"}`)
	if r.code != http.StatusOK {
		t.Fatalf("login: %d %s", r.code, r.body)
	}
	var ck []string
	res := r.raw.Result()
	_ = res.Body.Close()
	for _, c := range res.Cookies() {
		if c.Name == auth.CookieName {
			ck = []string{"Cookie", auth.CookieName + "=" + c.Value}
		}
	}
	if ck == nil {
		t.Fatal("no session cookie")
	}
	check("session", it.call("GET", "/v1/admin/audit_events?limit=100", "", ck...),
		[]string{"key_test_evt", "rfd_live_evt", "usr_tenant_evt"}, nil)
	check("session ?environment=live", it.call("GET", "/v1/admin/audit_events?limit=100&environment=live", "", ck...),
		[]string{"rfd_live_evt", "usr_tenant_evt"}, []string{"key_test_evt"})
}

// POST /v1/admin/audit/verify reports how the caller's rows are authenticated (09 §9.4).
// This process has no KEK, so its rows are unsigned (legacy) rows, which verify.
func TestAuditVerifyReportsMACCounts(t *testing.T) {
	it := newITest(t)
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := audit.Write(it.ctx, tx, audit.Event{TenantID: it.s.TenantID, Environment: "test", Action: "api_key.created"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := it.call("POST", "/v1/admin/audit/verify", `{}`, with(bearerH(it.key(it.s.TenantID, "test", "secret")), HeaderIdempotencyKey, "verify-1")...)
	if r.code != http.StatusOK {
		t.Fatalf("verify: %d %s", r.code, r.body)
	}
	m := r.json(t)
	gaps, ok := m["gaps"].([]any)
	if m["valid"] != true || m["mac_checked"] != float64(0) || m["mac_unchecked"] != float64(0) || m["unsigned_rows"] != float64(0) ||
		m["legacy_rows"] == nil || m["legacy_rows"].(float64) < 1 || !ok || len(gaps) != 0 {
		t.Fatalf("verify response %s", r.body)
	}
}
