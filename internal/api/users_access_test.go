package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Users, roles and tenant settings span both environments, so API keys of the test environment
// (handed to developers and CI) cannot change them (09 §9.4).
func TestAdminAccessTenantWideScopesNeedLiveKeys(t *testing.T) {
	req := func(p *auth.Principal) *http.Request {
		r := httptest.NewRequest("PATCH", "/v1/admin/x", nil)
		return r.WithContext(httpx.WithPrincipal(r.Context(), p))
	}
	key := func(kind, env string, scopes ...string) *auth.Principal {
		return &auth.Principal{Kind: auth.KindAPIKey, KeyKind: kind, TenantID: "t", Environment: env, Scopes: scopes}
	}
	for _, scope := range []string{auth.ScopeUsersWrite, auth.ScopeTenantWrite} {
		_, err := adminAccess(req(key("secret", "test")), scope, false, auth.RoleOwner, auth.RoleAdmin)
		if err == nil || !strings.Contains(err.Error(), "live secret key") {
			t.Errorf("test secret key with %s: %v", scope, err)
		}
		if _, err := adminAccess(req(key("secret", "live")), scope, false, auth.RoleOwner, auth.RoleAdmin); err != nil {
			t.Errorf("live secret key with %s: %v", scope, err)
		}
		if key("restricted", "test", scope).Can(scope) || !key("restricted", "live", scope).Can(scope) {
			t.Errorf("restricted keys and %s: test keys never hold it, live keys may", scope)
		}
		owner := &auth.Principal{Kind: auth.KindUser, Role: auth.RoleOwner, TenantID: "t", Environment: "test"}
		if !owner.Can(scope) {
			t.Errorf("dashboard owner in the test environment lost %s", scope)
		}
	}
	// Reads and environment-scoped scopes are unaffected.
	if _, err := adminAccess(req(key("secret", "test")), "", false, auth.RoleOwner, auth.RoleAdmin); err != nil {
		t.Errorf("test secret key, no scope: %v", err)
	}
	if !key("secret", "test").Can(auth.ScopeAPIKeysWrite) || !key("secret", "test").Can(auth.ScopePaymentsWrite) {
		t.Error("test secret key lost an environment-scoped scope")
	}
}

// A developer cannot turn test-only key management into tenant-wide admin: no secret keys, no
// restricted key beyond the role's scopes, and test keys cannot manage users or the tenant
// (A-1). Restricted keys cannot read the tenant either (A-13).
func TestTestKeysCannotManageUsersOrTenant(t *testing.T) {
	it := newITest(t)
	const pw = "correct horse battery staple"
	ck, csrf := it.secLogin("dev-keys@example.com", pw, auth.RoleDeveloper, true)
	var devID string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT id FROM users WHERE email = 'dev-keys@example.com'`).Scan(&devID)
	}); err != nil {
		t.Fatal(err)
	}
	dev := func(body, idem string) resp {
		return it.call("POST", "/v1/admin/api_keys", body, with(ck, HeaderIdempotencyKey, idem, HeaderCSRF, csrf)...)
	}
	for i, body := range []string{
		`{"name":"ci","environment":"test","kind":"secret"}`,
		`{"name":"ci","environment":"test"}`, // kind defaults to secret
		`{"name":"ci","environment":"test","kind":"restricted","scopes":["users:write"]}`,
		`{"name":"ci","environment":"test","kind":"restricted","scopes":["payments:write","tenant:write"]}`,
	} {
		if r := dev(body, "dev-deny-"+string(rune('a'+i))); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
			t.Fatalf("developer key %s: %d %s", body, r.code, r.body)
		}
	}
	r := dev(`{"name":"ci","environment":"test","kind":"restricted","scopes":["payments:write","refunds:write"]}`, "dev-rk")
	if r.code != http.StatusCreated {
		t.Fatalf("developer restricted key within the role: %d %s", r.code, r.body)
	}
	rk := bearerH(r.json(t)["secret"].(string))
	if r := dev(`{"name":"checkout","environment":"test","kind":"publishable"}`, "dev-pk"); r.code != http.StatusCreated {
		t.Fatalf("developer publishable key: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/admin/tenant", "", rk...); r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
		t.Fatalf("restricted key read the tenant: %d %s", r.code, r.body)
	}

	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	for i, c := range []struct{ method, path, body string }{
		{"POST", "/v1/admin/users", `{"email":"outsider@example.com","role":"admin"}`},
		{"PATCH", "/v1/admin/users/" + devID, `{"role":"admin"}`},
		{"DELETE", "/v1/admin/users/" + devID, ""},
		{"PATCH", "/v1/admin/tenant", `{"name":"renamed by a test key"}`},
	} {
		for name, h := range map[string][]string{"test-secret-key": sk, "developer-restricted-key": rk} {
			r := it.call(c.method, c.path, c.body, with(h, HeaderIdempotencyKey, name+"-"+string(rune('a'+i)))...)
			if r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
				t.Fatalf("%s %s with %s: %d %s", c.method, c.path, name, r.code, r.body)
			}
		}
	}
	for _, path := range []string{"/v1/admin/users", "/v1/admin/tenant"} {
		if r := it.call("GET", path, "", sk...); r.code != http.StatusOK {
			t.Fatalf("test secret key reads %s: %d %s", path, r.code, r.body)
		}
	}
	var role string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT role FROM memberships WHERE user_id = $1`, devID).Scan(&role)
	}); err != nil || role != auth.RoleDeveloper {
		t.Fatalf("developer's role: %q %v", role, err)
	}

	// Live secret keys keep managing users and settings (the contract's "unrestricted secret key").
	lk := bearerH(it.key(it.s.TenantID, "live", "secret"))
	if r := it.call("PATCH", "/v1/admin/tenant", `{"name":"Renamed live"}`, with(lk, HeaderIdempotencyKey, "lk-t")...); r.code != http.StatusOK {
		t.Fatalf("live key tenant update: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/admin/users", `{"email":"ops@example.com","role":"finance"}`, with(lk, HeaderIdempotencyKey, "lk-u")...); r.code != http.StatusCreated {
		t.Fatalf("live key invite: %d %s", r.code, r.body)
	}
}

// Inviting an address answers alike whether or not it has an account, and never shows or joins
// another tenant's user without that user's consent (D-2).
func TestInviteExistingAccountRevealsNothingAndWaitsForConsent(t *testing.T) {
	it := newITest(t)
	tenantB := testdb.SeedTenant(t, it.d, "ten_inv_other")
	const cfoPW = "correct-horse-battery-1"
	var cfoID string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		// An account created two days ago: its id dates it.
		h, err := auth.HashPassword(cfoPW)
		if err != nil {
			return err
		}
		cfoID = ids.User + ids.ULIDAt(time.Now().Add(-48*time.Hour))
		if _, err := tx.Exec(it.ctx, `INSERT INTO users (id, email, name, password_hash, status, mfa_enabled, last_login_at)
			VALUES ($1, 'cfo@other.example.com', 'Other CFO', $2, 'active', false, now() - interval '3 minutes')`, cfoID, h); err != nil {
			return err
		}
		_, err = tx.Exec(it.ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1, $2, 'owner')`, cfoID, tenantB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sk := bearerH(it.key(it.s.TenantID, "live", "secret"))
	invite := func(email, idem string) map[string]any {
		r := it.call("POST", "/v1/admin/users", `{"email":"`+email+`","role":"read_only"}`, with(sk, HeaderIdempotencyKey, idem)...)
		if r.code != http.StatusCreated {
			t.Fatalf("invite %s: %d %s", email, r.code, r.body)
		}
		return r.json(t)
	}
	existing, unknown := invite("cfo@other.example.com", "inv-1"), invite("nobody@other.example.com", "inv-2")
	if !slices.Equal(slices.Sorted(maps.Keys(existing)), slices.Sorted(maps.Keys(unknown))) {
		t.Fatalf("answers differ in shape:\n%v\n%v", existing, unknown)
	}
	for k, want := range map[string]any{"status": "invited", "mfa_enabled": false, "refund_limit": nil, "role": "read_only"} {
		if existing[k] != want || unknown[k] != want {
			t.Errorf("%s: existing %v, unknown %v", k, existing[k], unknown[k])
		}
	}
	handle := existing["id"].(string)
	if handle == cfoID || existing["name"] != nil || existing["last_login_at"] != nil ||
		!strings.Contains(existing["invite_url"].(string), "#token=") {
		t.Fatalf("existing account revealed: %v", existing)
	}
	// An existing account's own id would date it (ULID): both ids are minted now.
	for _, id := range []string{handle, unknown["id"].(string)} {
		if ts, err := ids.Time(id); err != nil || time.Since(ts) > time.Minute {
			t.Fatalf("id %s is not fresh: %v %v", id, ts, err)
		}
	}
	memberships := func() int {
		var n int
		_ = it.d.System(it.ctx, func(tx db.Tx) error {
			return tx.QueryRow(it.ctx, `SELECT count(*) FROM memberships WHERE user_id = $1`, cfoID).Scan(&n)
		})
		return n
	}
	if n := memberships(); n != 1 {
		t.Fatalf("membership added without consent: %d", n)
	}
	// The audit log (readable by the tenant) does not tell the two apart either.
	var details []string
	_ = it.d.System(it.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(it.ctx, `SELECT details::text FROM audit_events WHERE action = 'user.invited' AND tenant_id = $1 ORDER BY object_id`, it.s.TenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			details = append(details, s)
		}
		return rows.Err()
	})
	if len(details) != 2 || details[0] != details[1] {
		t.Fatalf("user.invited audit details: %v", details)
	}

	// The pending invitation is listed and managed like an invited member.
	r := it.call("GET", "/v1/admin/users", "", sk...)
	if r.code != 200 || !strings.Contains(string(r.body), handle) || strings.Contains(string(r.body), cfoID) || strings.Contains(string(r.body), "Other CFO") {
		t.Fatalf("list: %d %s", r.code, r.body)
	}
	if r := it.call("PATCH", "/v1/admin/users/"+handle, `{"role":"finance","refund_limit":500}`, with(sk, HeaderIdempotencyKey, "p-1")...); r.code != 200 ||
		r.json(t)["role"] != "finance" || r.json(t)["refund_limit"] != float64(500) || r.json(t)["id"] != handle {
		t.Fatalf("change pending invitation: %d %s", r.code, r.body)
	}
	if r := it.call("PATCH", "/v1/admin/users/"+handle, `{"status":"disabled"}`, with(sk, HeaderIdempotencyKey, "p-2")...); r.code != http.StatusConflict {
		t.Fatalf("disable pending invitation: %d %s", r.code, r.body)
	}

	// The account's owner accepts with the current password; only then does it join.
	inviteURL, _ := url.Parse(existing["invite_url"].(string))
	tok := strings.TrimPrefix(inviteURL.Fragment, "token=")
	accept := func(pw string) resp {
		b, _ := json.Marshal(map[string]string{"token": tok, "password": pw})
		return it.call("POST", "/v1/auth/invitations/accept", string(b))
	}
	if r := accept("a password of my choosing"); r.code != http.StatusBadRequest {
		t.Fatalf("accept with a new password: %d %s", r.code, r.body)
	}
	if r := accept(cfoPW); r.code != http.StatusNoContent {
		t.Fatalf("accept with the current password: %d %s", r.code, r.body)
	}
	if n := memberships(); n != 2 {
		t.Fatalf("memberships after acceptance: %d", n)
	}
	r = it.call("GET", "/v1/admin/users/"+handle, "", sk...)
	if r.code != 200 || r.json(t)["id"] != cfoID || r.json(t)["role"] != "finance" || r.json(t)["refund_limit"] != float64(500) {
		t.Fatalf("member after acceptance: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/auth/login", `{"email":"cfo@other.example.com","password":"`+cfoPW+`"}`); r.code != http.StatusOK {
		t.Fatalf("own password after acceptance: %d %s", r.code, r.body)
	}
}

// One tenant's invitation of an address another tenant invited cannot choose the account's
// password (A-2, D-1), and only owners manage owners (A-5).
func TestInvitationTakeoverAndOwnerRules(t *testing.T) {
	it := newITest(t)
	const pw = "correct horse battery staple"
	ckA, csrfA := it.secLogin("owner-inv@example.com", pw, auth.RoleOwner, true)
	mutA := func(method, path, body, idem string) resp {
		return it.call(method, path, body, with(ckA, HeaderIdempotencyKey, idem, HeaderCSRF, csrfA)...)
	}
	r := mutA("POST", "/v1/admin/users", `{"email":"victim@example.com","role":"admin"}`, "a-1")
	if r.code != http.StatusCreated {
		t.Fatalf("invite into A: %d %s", r.code, r.body)
	}
	tokenOf := func(r resp) string {
		u, _ := url.Parse(r.json(t)["invite_url"].(string))
		return strings.TrimPrefix(u.Fragment, "token=")
	}
	tokA := tokenOf(r)
	tenantB := testdb.SeedTenant(t, it.d, "ten_inv_attacker")
	r = it.call("POST", "/v1/admin/users", `{"email":"victim@example.com","role":"read_only"}`,
		with(bearerH(it.key(tenantB, "live", "secret")), HeaderIdempotencyKey, "b-1")...)
	if r.code != http.StatusCreated {
		t.Fatalf("invite into B: %d %s", r.code, r.body)
	}
	accept := func(tok, pw string) int {
		return it.call("POST", "/v1/auth/invitations/accept", `{"token":"`+tok+`","password":"`+pw+`"}`).code
	}
	if c := accept(tokenOf(r), "chosen by tenant B!"); c != http.StatusBadRequest {
		t.Fatalf("B's token chose the password: %d", c)
	}
	if r := it.call("POST", "/v1/auth/login", `{"email":"victim@example.com","password":"chosen by tenant B!"}`); r.code == http.StatusOK {
		t.Fatal("tenant B signs in as tenant A's invited admin")
	}
	if c := accept(tokA, "the victim's own password"); c != http.StatusNoContent {
		t.Fatalf("A's token: %d", c)
	}

	// A-5: an admin (or a secret key) cannot disable an owner or change its refund limit.
	it.secLogin("owner2-inv@example.com", pw, auth.RoleOwner, true)
	ckAdm, csrfAdm := it.secLogin("admin-inv@example.com", pw, auth.RoleAdmin, true)
	var o2 string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT id FROM users WHERE email = 'owner2-inv@example.com'`).Scan(&o2)
	}); err != nil {
		t.Fatal(err)
	}
	lk := bearerH(it.key(it.s.TenantID, "live", "secret"))
	for i, body := range []string{`{"status":"disabled"}`, `{"refund_limit":100}`} {
		if r := it.call("PATCH", "/v1/admin/users/"+o2, body, with(ckAdm, HeaderIdempotencyKey, "adm-"+string(rune('a'+i)), HeaderCSRF, csrfAdm)...); r.code != http.StatusForbidden {
			t.Fatalf("admin %s on an owner: %d %s", body, r.code, r.body)
		}
		if r := it.call("PATCH", "/v1/admin/users/"+o2, body, with(lk, HeaderIdempotencyKey, "lk-"+string(rune('a'+i)))...); r.code != http.StatusForbidden {
			t.Fatalf("secret key %s on an owner: %d %s", body, r.code, r.body)
		}
	}
	if r := mutA("PATCH", "/v1/admin/users/"+o2, `{"status":"disabled"}`, "own-1"); r.code != http.StatusOK || r.json(t)["status"] != "disabled" {
		t.Fatalf("owner disables an owner: %d %s", r.code, r.body)
	}
	// The last-owner rule counts active owners only: with one active owner left, a pending
	// owner invitation can still be changed.
	r = mutA("POST", "/v1/admin/users", `{"email":"next-owner@example.com","role":"owner"}`, "own-2")
	if r.code != http.StatusCreated {
		t.Fatalf("invite an owner: %d %s", r.code, r.body)
	}
	if r := mutA("PATCH", "/v1/admin/users/"+r.json(t)["id"].(string), `{"role":"admin"}`, "own-3"); r.code != http.StatusOK {
		t.Fatalf("change a pending owner invitation: %d %s", r.code, r.body)
	}
}
