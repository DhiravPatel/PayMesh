package api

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
)

// Found by the code review of accounts and API keys, December 2026.

func (it *itest) from(addr, method, target, body string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = addr
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Add(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	it.srv.Handler().ServeHTTP(w, r)
	return w
}

func (it *itest) query(dst any, q string, args ...any) {
	it.t.Helper()
	if err := it.d.System(it.ctx, func(tx db.Tx) error { return tx.QueryRow(it.ctx, q, args...).Scan(dst) }); err != nil {
		it.t.Fatal(err)
	}
}

func (it *itest) sql(q string, args ...any) {
	it.t.Helper()
	if err := it.d.System(it.ctx, func(tx db.Tx) error { _, err := tx.Exec(it.ctx, q, args...); return err }); err != nil {
		it.t.Fatal(err)
	}
}

// Nobody gets a key, by creating or rolling, that can do more than they can.
func TestKeysDoNotEscalate(t *testing.T) {
	it := newITest(t)
	n := 0
	want := func(what string, code int, hdr []string, method, path, body string) resp {
		t.Helper()
		n++
		r := it.call(method, path, body, with(hdr, HeaderIdempotencyKey, fmt.Sprintf("escalate-%d", n))...)
		if r.code != code {
			t.Errorf("%s: %d %s, want %d", what, r.code, r.body, code)
		}
		return r
	}
	const keys = "/v1/admin/api_keys"
	restricted := func(env, scopes string) string {
		return `{"name":"x","environment":"` + env + `","kind":"restricted","scopes":[` + scopes + `]}`
	}
	var plain, own, platform string
	sk := bearerH(it.key("ten_api", "live", "secret"))
	it.query(&plain, `SELECT id FROM api_keys WHERE environment = 'live' ORDER BY created_at DESC LIMIT 1`)
	want("platform:act_as", 403, sk, "POST", keys, restricted("live", `"platform:act_as"`))
	want("platform:*", 400, sk, "POST", keys, restricted("live", `"platform:*","payments:read"`))
	want("payments:*", 201, sk, "POST", keys, restricted("live", `"payments:*"`))
	if (&auth.Principal{Kind: auth.KindAPIKey, KeyKind: "restricted", Environment: "live", Scopes: []string{"tenant:*", "platform:*"}}).Can(auth.ScopeTenantDangerous) {
		t.Error("tenant:* grants tenant:dangerous")
	}

	limited := bearerH(it.key("ten_api", "live", "secret"))
	it.query(&own, `UPDATE api_keys SET daily_refund_limit = 0 WHERE id = (SELECT id FROM api_keys WHERE environment = 'live' AND kind = 'secret' ORDER BY created_at DESC LIMIT 1) RETURNING id`)
	want("limited key creates a key", 403, limited, "POST", keys, `{"name":"x","environment":"live"}`)
	want("limited key rolls another", 403, limited, "POST", keys+"/"+plain+"/roll", `{}`)
	want("limited key invites an admin", 403, limited, "POST", "/v1/admin/users", `{"email":"new@example.com","role":"admin"}`)
	if r := want("limited key rolls itself", 200, limited, "POST", keys+"/"+own+"/roll", `{}`); r.json(t)["daily_refund_limit"] != float64(0) {
		t.Errorf("the rolled key lost its limit: %s", r.body)
	}

	it.key("ten_api", "test", "restricted", "platform:act_as", "payments:read")
	it.query(&platform, `SELECT id FROM api_keys WHERE environment = 'test' AND kind = 'restricted' ORDER BY created_at DESC LIMIT 1`)
	ck, csrf := it.secLogin("dev@example.com", authTestPassword, auth.RoleDeveloper, true)
	want("developer rolls a platform key", 403, with(ck, HeaderCSRF, csrf), "POST", keys+"/"+platform+"/roll", `{}`)
}

// Strangers can neither keep a known browser out nor get past the limit with many IPv6 addresses.
func TestLoginLimitsPerBrowserAndBlock(t *testing.T) {
	it := newITest(t)
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := auth.CreateUser(it.ctx, tx, "victim@example.com", "", authTestPassword, "ten_api", "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const login, wrong = "/v1/auth/login", `{"email":"victim@example.com","password":"wrong wrong wrong"}`
	good := `{"email":"victim@example.com","password":"` + authTestPassword + `"}`
	device := ""
	for _, c := range it.from("203.0.113.5:1", "POST", login, good).Result().Cookies() {
		if c.Name == auth.DeviceCookieName {
			device = c.Name + "=" + c.Value
		}
	}
	for range 12 {
		it.from("192.0.2.9:1", "POST", login, wrong)
	}
	if w := it.from("203.0.113.6:1", "POST", login, good); w.Code != 429 {
		t.Errorf("unknown browser after 12 guesses: %d", w.Code)
	}
	// The header is Latin-1, as old browsers send it.
	if w := it.from("203.0.113.5:1", "POST", login, good, "Cookie", device, "User-Agent", "K\xf6ln"); w.Code != 200 {
		t.Errorf("known browser: %d %s", w.Code, w.Body)
	}
	limited := 0
	for i := range 20 {
		if it.from(fmt.Sprintf("[2001:db8::%x]:1", i+1), "POST", login, fmt.Sprintf(`{"email":"u%d@example.com","password":"wrong wrong wrong"}`, i)).Code == 429 {
			limited++
		}
	}
	if limited == 0 {
		t.Error("20 sign-ins from one /64 were not limited")
	}
}

// A flood of sign-ins leaves the database to payments, and cannot guess past the lockout.
func TestSignInFlood(t *testing.T) {
	it := newITest(t)
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := auth.CreateUser(it.ctx, tx, "victim@example.com", "", authTestPassword, "ten_api", "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	u := it.srv.cfg.Users
	var wg sync.WaitGroup
	var mu sync.Mutex
	locked, judged, busy := 0, 0, 0
	for range 60 {
		wg.Go(func() {
			_, err := u.SignIn(it.ctx, auth.SignIn{Email: "victim@example.com", Password: "wrong wrong wrong"})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
			case strings.Contains(err.Error(), auth.ErrLocked.Error()):
				locked++
			case errors.Is(err, auth.ErrBusy):
				busy++ // shed before any password was checked: not a guess (a loaded machine)
			default:
				judged++
			}
		})
	}
	var slowest time.Duration
	for range 20 {
		start, one := time.Now(), 0
		it.query(&one, `SELECT 1`)
		slowest = max(slowest, time.Since(start))
		time.Sleep(5 * time.Millisecond)
	}
	wg.Wait()
	// Exactly the 10 guesses the lockout allows were judged; the others met the lockout, or were
	// turned away unchecked while too many passwords were being hashed.
	if judged != 10 || locked+busy != 50 {
		t.Errorf("of 60 guesses sent at once %d were judged (want 10), %d met the lockout and %d were turned away busy", judged, locked, busy)
	}
	if slowest > 3*time.Second { // other test packages share the machine; before the fix it was about 5 s
		t.Errorf("a query waited %v", slowest)
	}
}

func TestRemovedUserCanReturn(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	m.user("leaver@example.com", auth.RoleSupport)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	n := 0
	do := func(method, path, body string) resp {
		n++
		h := []string{HeaderCSRF, b.csrf, HeaderIdempotencyKey, fmt.Sprintf("leaver-%d", n)}
		for k, v := range b.cookies {
			h = append(h, "Cookie", k+"="+v)
		}
		r := m.call(method, path, body, h...)
		if r.code/100 != 2 {
			t.Fatalf("%s %s: %d %s", method, path, r.code, r.body)
		}
		return r
	}
	id := m.userID("leaver@example.com")
	do("PATCH", "/v1/admin/users/"+id, `{"status":"disabled"}`)
	do("DELETE", "/v1/admin/users/"+id, "")
	if r := m.browser().login("leaver@example.com", authTestPassword, nil); r.code != 401 {
		t.Fatalf("sign-in after removal: %d", r.code)
	}
	m.runJobs() // earlier mail
	do("POST", "/v1/admin/users", `{"email":"leaver@example.com","role":"support"}`)
	// The server e-mails the link (the response carries none): take it from the mail.
	var token string
	for _, mail := range m.runJobs() {
		if mail.to == "leaver@example.com" {
			if _, rest, ok := strings.Cut(mail.body, "accept-invite#token="); ok {
				token, _, _ = strings.Cut(strings.Fields(rest)[0], `"`)
			}
		}
	}
	if token == "" {
		t.Fatal("no invitation mail")
	}
	if r := m.call("POST", "/v1/auth/invitations/accept", `{"token":"`+token+`","password":"`+authTestPassword+`"}`); r.code != 204 {
		t.Fatalf("accept: %d %s", r.code, r.body)
	}
}

// A new phone: the app is replaced even where a second factor is required and there is no other.
func TestReplaceAuthenticator(t *testing.T) {
	m := newMFATest(t)
	m.srv.cfg.Users.WebAuthn = nil
	m.user("u@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("u@example.com", authTestPassword, nil))
	old, codes := b.enrolTOTP()
	m.sql(`UPDATE tenants SET settings = '{"require_mfa":"all"}'`)
	n := m.browser()
	n.must(200, n.login("u@example.com", authTestPassword, obj{"recovery_code": codes[0]}))
	r := n.do("POST", "/v1/auth/mfa/setup", obj{})
	n.must(200, r)
	secret := r.json(t)["secret"].(string)
	n.must(400, n.do("POST", "/v1/auth/mfa/enable", obj{"totp_code": "000000"}))
	if r = n.do("POST", "/v1/auth/mfa/enable", obj{"totp_code": auth.TOTPCode(secret, time.Now())}); r.code != 200 || r.json(t)["recovery_codes"] != nil {
		t.Fatalf("enable: %d %s", r.code, r.body)
	}
	for s, want := range map[string]int{old: 401, secret: 200} {
		if r := m.browser().login("u@example.com", authTestPassword, obj{"totp_code": auth.TOTPCode(s, time.Now().Add(30*time.Second))}); r.code != want {
			t.Errorf("sign-in: %d, want %d", r.code, want)
		}
	}
}

func TestFactorRemovedAndSamePassword(t *testing.T) {
	m := newMFATest(t)
	m.user("u@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("u@example.com", authTestPassword, nil))
	b.must(400, b.do("POST", "/v1/auth/password", obj{"current_password": authTestPassword, "new_password": authTestPassword}))
	b.enrolTOTP()
	b.must(204, b.do("POST", "/v1/auth/mfa/disable", obj{}))
	m.sql(`UPDATE tenants SET settings = '{"require_mfa":"all"}'`)
	b.must(403, b.do("GET", "/v1/payments", nil))
}

// A stranger who asks for reset links does not end the owner's or the operator's.
func TestResetLinksSurviveStrangers(t *testing.T) {
	m := newMFATest(t)
	m.user("v@example.com", auth.RoleOwner)
	u, off := m.srv.cfg.Users, time.Duration(0)
	u.Now = func() time.Time { return time.Now().Add(off) }
	link := func() string {
		if r := m.call("POST", "/v1/auth/password/forgot", `{"email":"v@example.com"}`); r.code != 202 {
			t.Fatal(r.code)
		}
		for _, x := range m.runJobs() {
			if i := strings.Index(x.body, "token="); i > 0 {
				return strings.Fields(x.body[i+6:])[0]
			}
		}
		t.Fatal("no link")
		return ""
	}
	usable := func(token string) (n int) {
		m.query(&n, `SELECT count(*) FROM password_resets WHERE token_hash = sha256(convert_to($1, 'UTF8')) AND used_at IS NULL`, token)
		return n
	}
	var operator string
	if err := m.d.System(m.ctx, func(tx db.Tx) (err error) {
		operator, _, _, _, err = u.PasswordResetLink(m.ctx, tx, "v@example.com", "cli")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	first := link()
	off = 3 * time.Minute
	second := link()
	if usable(operator)+usable(first)+usable(second) != 3 {
		t.Fatalf("operator %d, first %d, second %d", usable(operator), usable(first), usable(second))
	}
	if r := m.call("POST", "/v1/auth/password/reset", `{"token":"`+first+`","password":"a fresh passphrase here 81"}`); r.code/100 != 2 {
		t.Fatalf("first link: %d %s", r.code, r.body)
	}
	if usable(operator)+usable(second) != 0 {
		t.Fatal("links work after a reset")
	}
}

// An invitation that ran out in one tenant does not keep the address from joining another.
func TestExpiredInvitationElsewhere(t *testing.T) {
	m := newMFATest(t)
	m.sql(`INSERT INTO tenants (id, organization_id, name, country, default_currency, api_version)
		SELECT 'ten_b', organization_id, 'B', country, default_currency, api_version FROM tenants WHERE id = 'ten_api'`)
	invite := func(ten string) (token string) {
		if err := m.d.System(m.ctx, func(tx db.Tx) error {
			i, err := auth.InviteByEmail(m.ctx, tx, auth.InviteRequest{Email: "new@example.com", TenantID: ten, Role: "admin", TTL: time.Hour})
			if err == nil {
				token = i.Token
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return token
	}
	accept := func(token string) int {
		return m.call("POST", "/v1/auth/invitations/accept", `{"token":"`+token+`","password":"a fresh passphrase here 81"}`).code
	}
	invite("ten_api")
	b := invite("ten_b")
	if c := accept(b); c != 400 {
		t.Fatalf("B before A's invitation ended: %d", c)
	}
	m.sql(`UPDATE user_invitations SET expires_at = now() - interval '1 day' WHERE tenant_id = 'ten_api'`)
	if c := accept(b); c != 204 {
		t.Fatalf("B afterwards: %d", c)
	}
	var tenants string
	m.query(&tenants, `SELECT string_agg(m.tenant_id, ' ') FROM memberships m JOIN users u ON u.id = m.user_id WHERE u.email = 'new@example.com'`)
	if tenants != "ten_b" {
		t.Fatalf("member of %s", tenants)
	}
}
