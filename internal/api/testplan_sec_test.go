package api

import (
	"net/http"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

// Dashboard security (spec 12 §12.5.6).

// secLogin creates a user (once) with role in the harness tenant, logs in and returns the
// session cookie header pair and CSRF token.
func (it *itest) secLogin(email, pw, role string, create bool) ([]string, string) {
	it.t.Helper()
	if create {
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			_, err := auth.CreateUser(it.ctx, tx, email, "User", pw, it.s.TenantID, role)
			return err
		}); err != nil {
			it.t.Fatal(err)
		}
	}
	r := it.call("POST", "/v1/auth/login", `{"email":"`+email+`","password":"`+pw+`"}`)
	if r.code != 200 {
		it.t.Fatalf("login: %d %s", r.code, r.body)
	}
	res := r.raw.Result()
	_ = res.Body.Close()
	for _, c := range res.Cookies() {
		if c.Name == auth.CookieName {
			csrf, _ := r.json(it.t)["csrf_token"].(string)
			return []string{"Cookie", auth.CookieName + "=" + c.Value}, csrf
		}
	}
	it.t.Fatal("no session cookie")
	return nil, ""
}

// TST-SEC-006: dashboard CSRF — a state-changing request on a cookie session without a valid
// X-CSRF-Token is refused with 403 and changes nothing.
func TestDashboardCSRF(t *testing.T) {
	it := newITest(t)
	const pw = "correct horse battery staple"
	ck, csrf := it.secLogin("csrf-owner@example.com", pw, auth.RoleOwner, true)
	ck2, csrf2 := it.secLogin("csrf-owner@example.com", pw, auth.RoleOwner, false) // a second session of the same user
	if csrf == "" || csrf == csrf2 {
		t.Fatalf("csrf tokens %q %q", csrf, csrf2)
	}

	countCustomers := func() int {
		var n int
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			return tx.QueryRow(it.ctx, `SELECT count(*) FROM customers WHERE tenant_id = $1`, it.s.TenantID).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	mutations := []struct{ method, path, body string }{
		{"POST", "/v1/customers", `{"name":"A"}`},
		{"POST", "/v1/payments", `{"amount":1000,"currency":"INR","order_id":"csrf_1","payment_method":"upi","confirm":false}`},
		{"PATCH", "/v1/admin/tenant", `{"timezone":"Europe/Berlin"}`},
		{"POST", "/v1/admin/api_keys", `{"name":"x","environment":"test"}`},
		{"POST", "/v1/admin/users", `{"email":"dev@example.com","role":"developer"}`},
		{"DELETE", "/v1/admin/api_keys/key_doesnotexist", ""},
	}
	for i, m := range mutations {
		idem := []string{HeaderIdempotencyKey, "csrf-" + m.path + string(rune('a'+i))}
		for name, h := range map[string][]string{
			"no token":            with(ck, idem...),
			"wrong token":         with(ck, append(idem, HeaderCSRF, "not-the-token")...),
			"other session token": with(ck, append(idem, HeaderCSRF, csrf2)...),
		} {
			r := it.call(m.method, m.path, m.body, h...)
			if r.code != http.StatusForbidden || r.errCode() != "csrf_token_invalid" {
				t.Fatalf("%s %s with %s: %d %s", m.method, m.path, name, r.code, r.body)
			}
		}
	}
	if n := countCustomers(); n != 0 {
		t.Fatalf("a refused request created %d customers", n)
	}
	// Logout without a valid token only clears the caller's cookie (authapi.go: by design it
	// always answers 204); the server-side session is not revoked.
	for _, h := range [][]string{ck, with(ck, HeaderCSRF, csrf2)} {
		if r := it.call("POST", "/v1/auth/logout", "", h...); r.code != http.StatusNoContent {
			t.Fatalf("logout: %d %s", r.code, r.body)
		}
	}
	// The session survived; reads need no token.
	if r := it.call("GET", "/v1/payments", "", ck...); r.code != 200 {
		t.Fatalf("session read after forged logout: %d %s", r.code, r.body)
	}
	// Controls: the right token works on its own session; API keys never need one.
	if r := it.call("POST", "/v1/customers", `{"name":"A"}`, with(ck, HeaderIdempotencyKey, "ok-1", HeaderCSRF, csrf)...); r.code != 201 {
		t.Fatalf("with csrf: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/customers", `{"name":"B"}`, with(ck2, HeaderIdempotencyKey, "ok-2", HeaderCSRF, csrf2)...); r.code != 201 {
		t.Fatalf("second session with its csrf: %d %s", r.code, r.body)
	}
	sk := bearerH(it.key(it.s.TenantID, "test", "secret"))
	if r := it.call("POST", "/v1/customers", `{"name":"C"}`, with(sk, HeaderIdempotencyKey, "ok-3")...); r.code != 201 {
		t.Fatalf("api key: %d %s", r.code, r.body)
	}
	if n := countCustomers(); n != 3 {
		t.Fatalf("customers: %d", n)
	}
}

// TST-SEC-007: a sensitive action without recent re-authentication → 403
// reauthentication_required; after POST /v1/auth/reauth it succeeds.
func TestSensitiveActionNeedsReauth(t *testing.T) {
	it := newITest(t)
	const email, pw = "reauth-owner@example.com", "correct horse battery staple"
	ck, csrf := it.secLogin(email, pw, auth.RoleOwner, true)
	mut := func(method, path, body, idem string) resp {
		return it.call(method, path, body, with(ck, HeaderIdempotencyKey, idem, HeaderCSRF, csrf)...)
	}
	// Login counts as re-authentication; age it past the window.
	age := func() {
		if err := it.d.System(it.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(it.ctx, `UPDATE user_sessions SET reauth_at = now() - interval '2 hours' WHERE user_id = (SELECT id FROM users WHERE email = $1)`, email)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	age()
	sensitive := []struct{ method, path, body string }{
		{"POST", "/v1/admin/api_keys", `{"name":"server","environment":"live"}`},
		{"POST", "/v1/admin/users", `{"email":"dev@example.com","role":"developer"}`},
		{"POST", "/v1/admin/tenants", `{"name":"Child","country":"IN","default_currency":"INR","timezone":"Asia/Kolkata"}`},
	}
	for i, s := range sensitive {
		r := mut(s.method, s.path, s.body, "stale-"+string(rune('a'+i)))
		if r.code != http.StatusForbidden || r.errCode() != "reauthentication_required" {
			t.Fatalf("%s %s without recent reauth: %d %s", s.method, s.path, r.code, r.body)
		}
	}
	var keys int
	_ = it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT count(*) FROM api_keys WHERE tenant_id = $1 AND environment = 'live'`, it.s.TenantID).Scan(&keys)
	})
	if keys != 0 {
		t.Fatalf("live key created without reauth: %d", keys)
	}
	// A wrong password does not re-authenticate.
	if r := mut("POST", "/v1/auth/reauth", `{"password":"wrong password!!"}`, "re-bad"); r.code != 401 {
		t.Fatalf("reauth with wrong password: %d %s", r.code, r.body)
	}
	if r := mut("POST", "/v1/admin/api_keys", sensitive[0].body, "stale-after-bad"); r.code != 403 {
		t.Fatalf("after failed reauth: %d %s", r.code, r.body)
	}
	if r := mut("POST", "/v1/auth/reauth", `{"password":"`+pw+`"}`, "re-ok"); r.code != 200 || r.json(t)["reauthenticated_at"] == nil {
		t.Fatalf("reauth: %d %s", r.code, r.body)
	}
	for i, s := range sensitive {
		if r := mut(s.method, s.path, s.body, "fresh-"+string(rune('a'+i))); r.code != 201 {
			t.Fatalf("%s %s after reauth: %d %s", s.method, s.path, r.code, r.body)
		}
	}
	// Non-sensitive mutations never need it.
	age()
	if r := mut("POST", "/v1/customers", `{"name":"A"}`, "cus-stale"); r.code != 201 {
		t.Fatalf("ordinary mutation with stale reauth: %d %s", r.code, r.body)
	}
}
