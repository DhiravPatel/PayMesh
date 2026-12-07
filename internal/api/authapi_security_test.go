package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

const authTestPassword = "correct horse battery staple"

// callTLS is it.call for a request that arrived over https.
func (it *itest) callTLS(method, target, body string, hdr ...string) resp {
	it.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	r.RemoteAddr = "198.51.100.7:5000"
	r.TLS = &tls.ConnectionState{}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Add(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	it.h.ServeHTTP(w, r)
	return resp{code: w.Code, hdr: w.Header(), body: w.Body.Bytes(), raw: w}
}

type authAuditRow struct {
	ActorType, ActorID, TenantID, ObjectID string
	Details                                map[string]any
	raw                                    string
}

func (it *itest) auditRows(action string) []authAuditRow {
	it.t.Helper()
	var out []authAuditRow
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		rows, err := tx.Query(it.ctx, `SELECT actor_type, COALESCE(actor_id, ''), COALESCE(tenant_id, ''), COALESCE(object_id, ''), details::text
			FROM audit_events WHERE action = $1 ORDER BY seq`, action)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a authAuditRow
			if err := rows.Scan(&a.ActorType, &a.ActorID, &a.TenantID, &a.ObjectID, &a.raw); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(a.raw), &a.Details); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rows.Err()
	}); err != nil {
		it.t.Fatal(err)
	}
	return out
}

func (it *itest) userID(email string) string {
	it.t.Helper()
	var id string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		return tx.QueryRow(it.ctx, `SELECT id FROM users WHERE email = $1`, email).Scan(&id)
	}); err != nil {
		it.t.Fatal(err)
	}
	return id
}

// Over https the session cookie is __Host-paymesh_session (Secure, Path=/, no Domain), and only
// that name is read: an unprefixed cookie planted by a sibling subdomain or over http is ignored.
func TestSecureSessionCookieUsesHostPrefix(t *testing.T) {
	it := newITest(t)
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := auth.CreateUser(it.ctx, tx, "https-cookie@example.com", "", authTestPassword, it.s.TenantID, auth.RoleOwner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := it.callTLS("POST", "/v1/auth/login", `{"email":"https-cookie@example.com","password":"`+authTestPassword+`"}`)
	if r.code != http.StatusOK {
		t.Fatalf("login: %d %s", r.code, r.body)
	}
	var session *http.Cookie
	var clearedLegacy bool
	for _, c := range r.raw.Result().Cookies() {
		switch c.Name {
		case auth.SecureCookieName:
			session = c
		case auth.CookieName:
			clearedLegacy = c.MaxAge < 0
		}
	}
	if session == nil || !session.Secure || !session.HttpOnly || session.Path != "/" || session.Domain != "" || session.Value == "" {
		t.Fatalf("session cookie %+v", session)
	}
	if !clearedLegacy {
		t.Error("the unprefixed cookie of earlier releases is not cleared over https")
	}
	if g := it.callTLS("GET", "/v1/auth/session", "", "Cookie", auth.SecureCookieName+"="+session.Value); g.code != http.StatusOK {
		t.Fatalf("prefixed cookie over https: %d %s", g.code, g.body)
	}
	if g := it.callTLS("GET", "/v1/auth/session", "", "Cookie", auth.CookieName+"="+session.Value); g.code != http.StatusUnauthorized {
		t.Fatalf("unprefixed cookie over https must be ignored: %d %s", g.code, g.body)
	}
}

// GET /v1/auth/sessions lists the caller's own sessions; DELETE /v1/auth/sessions/{id} revokes one
// of them (CSRF-protected), and another user's session id is 404.
func TestDashboardSessionsListAndRevoke(t *testing.T) {
	it := newITest(t)
	ck1, csrf1 := it.secLogin("sessions@example.com", authTestPassword, auth.RoleAdmin, true)
	ck2, _ := it.secLogin("sessions@example.com", authTestPassword, "", false)
	ckO, _ := it.secLogin("sessions-other@example.com", authTestPassword, auth.RoleAdmin, true)

	list := func(ck []string) []map[string]any {
		t.Helper()
		r := it.call("GET", "/v1/auth/sessions", "", ck...)
		if r.code != http.StatusOK || r.hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("list: %d %v %s", r.code, r.hdr, r.body)
		}
		var out []map[string]any
		for _, x := range r.json(t)["data"].([]any) {
			out = append(out, x.(map[string]any))
		}
		return out
	}
	mine := list(ck1)
	if len(mine) != 2 {
		t.Fatalf("own sessions: %v", mine)
	}
	var currentID, otherID string
	for _, s := range mine {
		id, _ := s["id"].(string)
		if !ids.Valid(id, ids.Session) || s["object"] != "dashboard_session" || s["ip"] != "198.51.100.7" ||
			s["created_at"] == nil || s["last_seen_at"] == nil || s["expires_at"] == nil {
			t.Fatalf("entry %v", s)
		}
		if s["current"] == true {
			currentID = id
		} else {
			otherID = id
		}
	}
	if currentID == "" || otherID == "" {
		t.Fatalf("exactly one session must be current: %v", mine)
	}
	theirs := list(ckO)
	if len(theirs) != 1 {
		t.Fatalf("other user's sessions: %v", theirs)
	}

	del := func(id string, hdr ...string) resp { return it.call("DELETE", "/v1/auth/sessions/"+id, "", hdr...) }
	if r := del(theirs[0]["id"].(string), with(ck1, HeaderCSRF, csrf1)...); r.code != http.StatusNotFound {
		t.Fatalf("revoking another user's session: %d %s", r.code, r.body)
	}
	if r := del("ses_not-a-session", with(ck1, HeaderCSRF, csrf1)...); r.code != http.StatusNotFound {
		t.Fatalf("malformed id: %d %s", r.code, r.body)
	}
	if r := del(otherID, ck1...); r.code != http.StatusForbidden {
		t.Fatalf("revoke without CSRF token: %d %s", r.code, r.body)
	}
	// Ending another session needs a recent re-authentication (ASVS V3.3.4).
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(it.ctx, `UPDATE user_sessions SET reauth_at = now() - interval '2 hours' WHERE user_id = $1`, it.userID("sessions@example.com"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := del(otherID, with(ck1, HeaderCSRF, csrf1)...); r.code != http.StatusForbidden || !strings.Contains(string(r.body), "reauthentication_required") {
		t.Fatalf("revoke without recent re-authentication: %d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/auth/reauth", `{"password":"`+authTestPassword+`"}`, with(ck1, HeaderCSRF, csrf1)...); r.code != http.StatusOK {
		t.Fatalf("reauth: %d %s", r.code, r.body)
	}
	if r := del(otherID, with(ck1, HeaderCSRF, csrf1)...); r.code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", r.code, r.body)
	}
	if r := it.call("GET", "/v1/auth/session", "", ck2...); r.code != http.StatusUnauthorized {
		t.Fatalf("revoked session still works: %d", r.code)
	}
	if got := list(ck1); len(got) != 1 || got[0]["id"] != currentID {
		t.Fatalf("after revoke: %v", got)
	}
	if rows := it.auditRows("user.session_revoked"); len(rows) != 1 || rows[0].Details["session_id"] != otherID {
		t.Fatalf("audit: %+v", rows)
	}
	// Ending the current session is a logout: no re-authentication needed.
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(it.ctx, `UPDATE user_sessions SET reauth_at = now() - interval '2 hours' WHERE user_id = $1`, it.userID("sessions@example.com"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := del(currentID, with(ck1, HeaderCSRF, csrf1)...)
	if r.code != http.StatusNoContent {
		t.Fatalf("revoke current: %d %s", r.code, r.body)
	}
	cleared := false
	for _, c := range r.raw.Result().Cookies() {
		cleared = cleared || (c.Name == auth.CookieName && c.MaxAge < 0)
	}
	if !cleared {
		t.Error("revoking the current session must clear its cookie")
	}
	if r := it.call("GET", "/v1/auth/session", "", ck1...); r.code != http.StatusUnauthorized {
		t.Fatalf("revoked current session: %d", r.code)
	}
	if r := it.call("GET", "/v1/auth/session", "", ckO...); r.code != http.StatusOK {
		t.Fatalf("other user's session must be untouched: %d", r.code)
	}
}

// A suspended tenant ends its dashboard sessions and refuses sign-in with the generic error.
func TestSuspendedTenantEndsDashboardSessions(t *testing.T) {
	it := newITest(t)
	ck, _ := it.secLogin("suspended-owner@example.com", authTestPassword, auth.RoleOwner, true)
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(it.ctx, `UPDATE tenants SET status = 'suspended' WHERE id = $1`, it.s.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := it.call("GET", "/v1/payments", "", ck...); r.code != http.StatusUnauthorized {
		t.Fatalf("session on suspended tenant: %d %s", r.code, r.body)
	}
	r := it.call("POST", "/v1/auth/login", `{"email":"suspended-owner@example.com","password":"`+authTestPassword+`"}`)
	if r.code != http.StatusUnauthorized || !strings.Contains(string(r.body), "invalid email or password") {
		t.Fatalf("sign-in without an active tenant: %d %s", r.code, r.body)
	}
	rows := it.auditRows("user.login_failed")
	if len(rows) != 1 || rows[0].Details["reason"] != auth.FailTenantInactive || rows[0].ActorID != it.userID("suspended-owner@example.com") {
		t.Fatalf("audit: %+v", rows)
	}
}

// Failed sign-ins, re-authentications and MFA confirmations are audited with a reason, lockouts
// as user.locked; an unknown address only as a keyed hash, never the address or the password.
func TestAuthenticationFailuresAreAudited(t *testing.T) {
	it := newITest(t)
	it.srv.cfg.Users.EncryptMFA = func(_ context.Context, _ db.Tx, _ string, s []byte) ([]byte, error) {
		return append([]byte("enc:"), s...), nil
	}
	it.srv.cfg.Users.DecryptMFA = func(_ context.Context, _ db.Tx, _ string, b []byte) ([]byte, error) { return b[4:], nil }

	if r := it.call("POST", "/v1/auth/login", `{"email":"Nobody@Example.com","password":"guessed-password-1"}`); r.code != http.StatusUnauthorized {
		t.Fatalf("unknown address: %d", r.code)
	}
	rows := it.auditRows("user.login_failed")
	if len(rows) != 1 {
		t.Fatalf("login_failed rows: %+v", rows)
	}
	unknown := rows[0]
	hmacHex, _ := unknown.Details["identifier_hmac"].(string)
	if unknown.ActorID != "" || unknown.TenantID != "" || unknown.Details["reason"] != auth.FailBadCredentials ||
		len(hmacHex) != 32 || strings.Contains(strings.ToLower(unknown.raw), "nobody") ||
		strings.Contains(unknown.raw, "guessed-password") {
		t.Fatalf("unknown address row: %+v", unknown)
	}

	ck, csrf := it.secLogin("audited@example.com", authTestPassword, auth.RoleOwner, true)
	uid := it.userID("audited@example.com")
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(it.ctx, `UPDATE users SET failed_logins = 9 WHERE id = $1`, uid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := it.call("POST", "/v1/auth/login", `{"email":"audited@example.com","password":"guessed-password-2"}`); r.code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", r.code)
	}
	rows = it.auditRows("user.login_failed")
	if len(rows) != 2 || rows[1].ActorType != "user" || rows[1].ActorID != uid || rows[1].TenantID != it.s.TenantID ||
		rows[1].Details["reason"] != auth.FailBadCredentials || rows[1].Details["identifier_hmac"] != nil {
		t.Fatalf("known user row: %+v", rows)
	}
	if locked := it.auditRows("user.locked"); len(locked) != 1 || locked[0].ObjectID != uid || locked[0].Details["trigger"] != "user.login_failed" {
		t.Fatalf("user.locked: %+v", locked)
	}
	if r := it.call("POST", "/v1/auth/login", `{"email":"audited@example.com","password":"`+authTestPassword+`"}`); r.code != http.StatusUnauthorized ||
		!strings.Contains(string(r.body), "invalid email or password") {
		t.Fatalf("locked account must answer like a wrong password: %d %s", r.code, r.body)
	}
	if rows = it.auditRows("user.login_failed"); len(rows) != 3 || rows[2].Details["reason"] != auth.FailLocked {
		t.Fatalf("locked row: %+v", rows)
	}
	// The existing session still works but cannot re-authenticate while locked.
	if r := it.call("POST", "/v1/auth/reauth", `{"password":"`+authTestPassword+`"}`, with(ck, HeaderCSRF, csrf)...); r.code != http.StatusTooManyRequests ||
		!strings.Contains(string(r.body), "too many failed attempts") {
		t.Fatalf("reauth while locked: %d %s", r.code, r.body)
	}

	ck2, csrf2 := it.secLogin("audited-2@example.com", authTestPassword, auth.RoleAdmin, true)
	uid2 := it.userID("audited-2@example.com")
	if r := it.call("POST", "/v1/auth/reauth", `{"password":"guessed-password-3"}`, with(ck2, HeaderCSRF, csrf2)...); r.code != http.StatusUnauthorized {
		t.Fatalf("wrong reauth password: %d", r.code)
	}
	r := it.call("POST", "/v1/auth/password", `{"current_password":"guessed-password-4","new_password":"a-new-long-password"}`, with(ck2, HeaderCSRF, csrf2)...)
	if r.code != http.StatusBadRequest {
		t.Fatalf("wrong current password: %d %s", r.code, r.body)
	}
	reauth := it.auditRows("user.reauth_failed")
	if len(reauth) != 3 || reauth[1].ActorID != uid2 || reauth[1].Details["reason"] != auth.FailBadCredentials ||
		reauth[2].Details["via"] != "password_change" || reauth[0].Details["reason"] != auth.FailLocked {
		t.Fatalf("reauth_failed: %+v", reauth)
	}
	setup := it.call("POST", "/v1/auth/mfa/setup", `{}`, with(ck2, HeaderCSRF, csrf2)...)
	if setup.code != http.StatusOK {
		t.Fatalf("mfa setup: %d %s", setup.code, setup.body)
	}
	secret, _ := setup.json(t)["secret"].(string)
	wrong := "000000"
	for off := -2; off <= 2 && wrong == "000000"; off++ {
		if auth.TOTPCode(secret, time.Now().Add(time.Duration(off)*30*time.Second)) == wrong {
			wrong = "000001"
		}
	}
	if r := it.call("POST", "/v1/auth/mfa/enable", `{"totp_code":"`+wrong+`"}`, with(ck2, HeaderCSRF, csrf2)...); r.code != http.StatusBadRequest {
		t.Fatalf("wrong enable code: %d %s", r.code, r.body)
	}
	if mfa := it.auditRows("user.mfa_failed"); len(mfa) != 1 || mfa[0].ActorID != uid2 || mfa[0].Details["reason"] != auth.FailMFA ||
		mfa[0].Details["via"] != "mfa_enable" {
		t.Fatalf("mfa_failed: %+v", mfa)
	}

	// Password limits (ASVS V2.1.2): more than 128 characters is invalid_request.
	r = it.call("POST", "/v1/auth/password", `{"current_password":"`+authTestPassword+`","new_password":"`+strings.Repeat("p", 129)+`"}`,
		with(ck2, HeaderCSRF, csrf2)...)
	if r.code != http.StatusBadRequest || !strings.Contains(string(r.body), "invalid_request") || !strings.Contains(string(r.body), "128") {
		t.Fatalf("129-character password: %d %s", r.code, r.body)
	}
}

// ASVS V2.1.7: a refused new password is invalid_request on the field that carried it, with
// the policy's message; a refused invitation names the token with one message for every cause.
func TestPasswordPolicyErrorsInAPI(t *testing.T) {
	it := newITest(t)
	const email = "policy.owner@example.com"
	ck, csrf := it.secLogin(email, authTestPassword, auth.RoleOwner, true)
	errOf := func(r resp) (code, param, msg string) {
		e, _ := r.json(it.t)["error"].(map[string]any)
		code, _ = e["code"].(string)
		param, _ = e["param"].(string)
		msg, _ = e["message"].(string)
		return code, param, msg
	}
	for pw, want := range map[string]string{"Password2025!": "too common", "PolicyOwner1990!": "e-mail", "aaaaaaaaaaaaaaaa": "repeated"} {
		r := it.call("POST", "/v1/auth/password", `{"current_password":"`+authTestPassword+`","new_password":"`+pw+`"}`, with(ck, HeaderCSRF, csrf)...)
		if code, param, msg := errOf(r); r.code != http.StatusBadRequest || code != "invalid_request" || param != "new_password" || !strings.Contains(msg, want) {
			t.Fatalf("%q: %d %s", pw, r.code, r.body)
		}
	}

	var tok string
	if err := it.d.System(it.ctx, func(tx db.Tx) error {
		inv, err := auth.InviteByEmail(it.ctx, tx, auth.InviteRequest{Email: "new.member@example.com", TenantID: it.s.TenantID,
			Role: auth.RoleDeveloper, CreatedBy: "usr_test", TTL: time.Hour})
		if inv != nil {
			tok = inv.Token
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	accept := func(token, pw string) resp {
		return it.call("POST", "/v1/auth/invitations/accept", `{"token":"`+token+`","password":"`+pw+`"}`)
	}
	if r := accept(tok, "qwertyuiop2024"); r.code != http.StatusBadRequest {
		t.Fatalf("common password: %d %s", r.code, r.body)
	} else if code, param, msg := errOf(r); code != "invalid_request" || param != "password" || !strings.Contains(msg, "too common") {
		t.Fatalf("common password: %s", r.body)
	}
	if r := accept("not-a-real-token", "a perfectly fine passphrase"); r.code != http.StatusBadRequest {
		t.Fatalf("unknown token: %d %s", r.code, r.body)
	} else if _, param, msg := errOf(r); param != "token" ||
		msg != "this invitation is invalid or has expired, or the password does not match your existing account" {
		t.Fatalf("unknown token: %s", r.body)
	}
	if r := accept(tok, "a perfectly fine passphrase"); r.code != http.StatusNoContent {
		t.Fatalf("accept: %d %s", r.code, r.body)
	}
}
