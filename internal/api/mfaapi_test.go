package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/webauthn"
	"github.com/paymesh/paymesh/internal/webauthn/webauthntest"
)

const (
	mfaOrigin = "http://localhost:8080"
	newPass   = "another long sentence for tests"
)

// outbox is a notify.Transport keeping what would have been sent.
type outbox struct {
	mu   sync.Mutex
	msgs []sentMail
}

type sentMail struct{ to, body string }

func (o *outbox) Send(_ context.Context, _, to string, msg []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.msgs = append(o.msgs, sentMail{to, string(msg)})
	return nil
}

// take returns and forgets the messages delivered so far.
func (o *outbox) take() []sentMail {
	o.mu.Lock()
	defer o.mu.Unlock()
	m := o.msgs
	o.msgs = nil
	return m
}

// mfaTest is an itest whose accounts have e-mail, TOTP encryption and security keys.
type mfaTest struct {
	*itest
	box *outbox
}

func newMFATest(t *testing.T) *mfaTest {
	it := newITest(t)
	m := &mfaTest{itest: it, box: &outbox{}}
	it.srv.cfg.RateLimits.Login = RateLimit{Rate: 100, Burst: 100} // these tests sign in often
	u := it.srv.cfg.Users
	u.EncryptMFA = func(ctx context.Context, _ db.Tx, id string, b []byte) ([]byte, error) {
		return it.v.SealGlobal(ctx, "mfa:"+id, b)
	}
	u.DecryptMFA = func(ctx context.Context, _ db.Tx, id string, b []byte) ([]byte, error) {
		return it.v.OpenGlobal(ctx, "mfa:"+id, b)
	}
	u.Mail = &notify.Mailer{From: "PayMesh <no-reply@paymesh.test>", Transport: m.box, Sealer: it.v, BaseURL: mfaOrigin, Log: quietLogger()}
	u.WebAuthn = &webauthn.RelyingParty{ID: "localhost", Name: "PayMesh", Origins: []string{mfaOrigin}}
	return m
}

// runJobs delivers every queued reset request and e-mail, then returns the mail.
func (m *mfaTest) runJobs() []sentMail {
	m.t.Helper()
	ctx, cancel := context.WithCancel(m.ctx)
	r := jobs.NewRunner(m.d, 2, quietLogger())
	m.srv.cfg.Users.Register(r)
	m.srv.cfg.Users.Mail.Register(r)
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var n int
		if err := m.d.System(m.ctx, func(tx db.Tx) error {
			return tx.QueryRow(m.ctx, `SELECT count(*) FROM jobs WHERE kind IN ('notify.email','auth.password_reset') AND failed_at IS NULL`).Scan(&n)
		}); err != nil {
			m.t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			m.t.Fatalf("%d jobs still queued", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	return m.box.take()
}

func (m *mfaTest) user(email, role string) {
	m.t.Helper()
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		_, err := auth.CreateUser(m.ctx, tx, email, "", authTestPassword, m.s.TenantID, role)
		return err
	}); err != nil {
		m.t.Fatal(err)
	}
}

// browser is a client with a cookie jar and the session's CSRF token.
type browser struct {
	m       *mfaTest
	cookies map[string]string
	csrf    string
}

func (m *mfaTest) browser() *browser { return &browser{m: m, cookies: map[string]string{}} }

func (b *browser) do(method, target string, body any) resp {
	b.m.t.Helper()
	raw := ""
	if body != nil {
		j, err := json.Marshal(body)
		if err != nil {
			b.m.t.Fatal(err)
		}
		raw = string(j)
	}
	var h []string
	for k, v := range b.cookies {
		h = append(h, "Cookie", k+"="+v)
	}
	if b.csrf != "" {
		h = append(h, HeaderCSRF, b.csrf)
	}
	r := b.m.call(method, target, raw, h...)
	for _, c := range r.raw.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return r
}

type obj = map[string]any

func (b *browser) must(code int, r resp) resp {
	b.m.t.Helper()
	if r.code != code {
		b.m.t.Fatalf("status %d, want %d: %s", r.code, code, r.body)
	}
	return r
}

func (b *browser) refused(r resp, status int, code, param string) {
	b.m.t.Helper()
	var e envelope
	_ = json.Unmarshal(r.body, &e)
	if r.code != status || e.Error.Code != code || (param != "" && e.Error.Param != param) {
		b.m.t.Fatalf("got %d %s, want %d %s (param %q)", r.code, r.body, status, code, param)
	}
}

func (b *browser) login(email, password string, factor obj) resp {
	b.m.t.Helper()
	body := obj{"email": email, "password": password}
	for k, v := range factor {
		body[k] = v
	}
	r := b.do("POST", "/v1/auth/login", body)
	if r.code == 200 {
		b.csrf = r.json(b.m.t)["csrf_token"].(string)
	}
	return r
}

func (b *browser) reauth(factor obj) resp {
	body := obj{"password": authTestPassword}
	for k, v := range factor {
		body[k] = v
	}
	return b.do("POST", "/v1/auth/reauth", body)
}

func codesOf(t *testing.T, r resp) []string {
	t.Helper()
	list, _ := r.json(t)["recovery_codes"].([]any)
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, c.(string))
	}
	return out
}

// enrolTOTP sets up the authenticator app; the session must be re-authenticated.
func (b *browser) enrolTOTP() (secret string, codes []string) {
	b.m.t.Helper()
	setup := b.must(200, b.do("POST", "/v1/auth/mfa/setup", obj{})).json(b.m.t)
	secret = setup["secret"].(string)
	r := b.must(200, b.do("POST", "/v1/auth/mfa/enable", obj{"totp_code": auth.TOTPCode(secret, time.Now())}))
	return secret, codesOf(b.m.t, r)
}

// enrolKey registers a software security key.
func (b *browser) enrolKey(name string) (*webauthntest.Authenticator, string, []string) {
	b.m.t.Helper()
	a, err := webauthntest.New(webauthn.AlgES256)
	if err != nil {
		b.m.t.Fatal(err)
	}
	opts := b.must(200, b.do("POST", "/v1/auth/webauthn/register/options", obj{})).json(b.m.t)["publicKey"].(obj)
	cred, err := a.Register("localhost", mfaOrigin, unb64(b.m.t, opts["challenge"].(string)))
	if err != nil {
		b.m.t.Fatal(err)
	}
	r := b.must(201, b.do("POST", "/v1/auth/webauthn/register", obj{"name": name, "credential": cred}))
	return a, r.json(b.m.t)["security_key"].(obj)["id"].(string), codesOf(b.m.t, r)
}

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// assertion answers the challenge of a 401 mfa_required response.
func assertion(t *testing.T, a *webauthntest.Authenticator, r resp) *webauthn.AssertionResponse {
	t.Helper()
	if r.code != 401 || r.errCode() != "mfa_required" {
		t.Fatalf("want mfa_required, got %d %s", r.code, r.body)
	}
	d := r.json(t)["error"].(obj)["details"].(obj)
	w, ok := d["webauthn"].(obj)
	if !ok {
		t.Fatalf("no webauthn challenge: %s", r.body)
	}
	out, err := a.Assert("localhost", mfaOrigin, unb64(t, w["challenge"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func hasMail(list []sentMail, to, text string) bool {
	for _, m := range list {
		if m.to == to && strings.Contains(m.body, text) {
			return true
		}
	}
	return false
}

func TestSecondFactorsOverHTTP(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))

	// Every change of a factor needs a recent re-authentication.
	for _, c := range [][2]string{{"POST", "/v1/auth/mfa/setup"}, {"POST", "/v1/auth/mfa/disable"}, {"POST", "/v1/auth/mfa/recovery-codes"},
		{"POST", "/v1/auth/webauthn/register/options"}, {"DELETE", "/v1/auth/webauthn/credentials/wac_0123456789abcdefghjkmnpqrs"}} {
		if err := m.d.System(m.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(m.ctx, `UPDATE user_sessions SET reauth_at = now() - interval '2 hours'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var body any = obj{}
		if c[0] == "DELETE" {
			body = nil
		}
		b.refused(b.do(c[0], c[1], body), 403, "reauthentication_required", "")
	}
	b.must(200, b.reauth(nil))
	b.refused(b.do("POST", "/v1/auth/mfa/recovery-codes", obj{}), 409, "state_transition_invalid", "")

	// A second session, opened before the account had a factor.
	old := m.browser()
	old.must(200, old.login("owner@example.com", authTestPassword, nil))
	old.must(200, old.reauth(nil))

	_, codes := b.enrolTOTP()
	if len(codes) != 10 {
		t.Fatalf("recovery codes %v", codes)
	}
	// It proved only the password, so it may not remove the new factor.
	if r := old.do("POST", "/v1/auth/mfa/disable", obj{}); r.code != 401 && r.errCode() != "reauthentication_required" {
		t.Fatalf("old session disabled a factor: %d %s", r.code, r.body)
	}

	b.must(200, b.reauth(obj{"recovery_code": codes[0]}))
	key, keyID, more := b.enrolKey("Blue key")
	if len(more) != 0 {
		t.Fatal("a second factor must not replace the recovery codes")
	}
	st := b.must(200, b.do("GET", "/v1/auth/mfa", nil)).json(t)
	if st["totp_enabled"] != true || st["recovery_codes_remaining"] != float64(9) || len(st["security_keys"].([]any)) != 1 {
		t.Fatalf("status %v", st)
	}

	// Sign in with the key; the challenge works once.
	b2 := m.browser()
	first := b2.login("owner@example.com", authTestPassword, nil)
	as := assertion(t, key, first)
	s := b2.must(200, b2.login("owner@example.com", authTestPassword, obj{"webauthn": as})).json(t)
	if s["mfa_verified"] != true || s["user"].(obj)["totp_enabled"] != true {
		t.Fatalf("session %v", s)
	}
	b3 := m.browser()
	b3.refused(b3.login("owner@example.com", authTestPassword, obj{"webauthn": as}), 401, "authentication_failed", "webauthn")
	// A refused assertion spends its challenge too.
	bad := assertion(t, key, b3.login("owner@example.com", authTestPassword, nil))
	good := bad.Response.Signature
	bad.Response.Signature = base64.RawURLEncoding.EncodeToString([]byte("forged"))
	b3.refused(b3.login("owner@example.com", authTestPassword, obj{"webauthn": bad}), 401, "authentication_failed", "webauthn")
	bad.Response.Signature = good
	b3.refused(b3.login("owner@example.com", authTestPassword, obj{"webauthn": bad}), 401, "authentication_failed", "webauthn")

	// A recovery code works once, whatever its case and separators.
	b3.must(200, b3.login("owner@example.com", authTestPassword, obj{"recovery_code": strings.ToLower(strings.ReplaceAll(codes[1], "-", " "))}))
	b4 := m.browser()
	b4.refused(b4.login("owner@example.com", authTestPassword, obj{"recovery_code": codes[1]}), 401, "authentication_failed", "recovery_code")
	b4.refused(b4.login("owner@example.com", authTestPassword, obj{"recovery_code": codes[2], "totp_code": "000000"}), 400, "invalid_request", "")

	// Another user's key is not found.
	m.user("other@example.com", auth.RoleAdmin)
	o := m.browser()
	o.must(200, o.login("other@example.com", authTestPassword, nil))
	o.must(200, o.reauth(nil))
	o.refused(o.do("DELETE", "/v1/auth/webauthn/credentials/"+keyID, nil), 404, "resource_missing", "")

	// Turning everything off.
	b.must(200, b.reauth(obj{"recovery_code": codes[3]}))
	b.must(204, b.do("POST", "/v1/auth/mfa/disable", obj{}))
	b.must(204, b.do("DELETE", "/v1/auth/webauthn/credentials/"+keyID, nil))
	b4.must(200, b4.login("owner@example.com", authTestPassword, nil))

	for _, a := range []string{"user.mfa_enabled", "user.recovery_codes_generated", "user.recovery_code_used", "user.security_key_added",
		"user.security_key_removed", "user.mfa_disabled"} {
		if len(m.auditRows(a)) == 0 {
			t.Errorf("no %s audit event", a)
		}
	}
	var methods []string
	for _, e := range m.auditRows("user.login") {
		v, _ := e.Details["method"].(string)
		methods = append(methods, v)
	}
	if got := strings.Join(methods, ","); !strings.Contains(got, "webauthn") || !strings.Contains(got, "recovery_code") {
		t.Errorf("login methods %s", got)
	}
	for _, c := range codes {
		for _, a := range []string{"user.recovery_code_used", "user.login"} {
			for _, e := range m.auditRows(a) {
				if strings.Contains(e.raw, c) {
					t.Fatal("a recovery code is in the audit log")
				}
			}
		}
	}
	if mails := m.runJobs(); len(mails) < 5 || !hasMail(mails, "owner@example.com", "Blue key") {
		t.Fatalf("security notices: %d", len(mails))
	}
}

func TestPasswordResetOverHTTP(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	b.must(200, b.reauth(nil))
	key, _, codes := b.enrolKey("Key")
	if len(codes) != 10 {
		t.Fatalf("first factor returned %d codes", len(codes))
	}
	m.runJobs()

	x := m.browser()
	known := x.must(202, x.do("POST", "/v1/auth/password/forgot", obj{"email": "Owner@example.com"}))
	unknown := x.must(202, x.do("POST", "/v1/auth/password/forgot", obj{"email": "nobody@example.com"}))
	if string(known.body) != string(unknown.body) {
		t.Fatal("the answer tells whether the account exists")
	}
	x.refused(x.do("POST", "/v1/auth/password/forgot", obj{"email": "nope"}), 400, "invalid_request", "email")
	if r := m.call("POST", "/v1/auth/password/forgot", `{"email":"owner@example.com"}`, "Origin", "https://attacker.example"); r.code != 403 {
		t.Fatalf("cross-site reset request: %d", r.code)
	}
	mails := m.runJobs()
	if len(mails) != 1 || mails[0].to != "owner@example.com" {
		t.Fatalf("mails %+v", mails)
	}
	match := regexp.MustCompile(`/dashboard/reset-password#token=(\S+)`).FindStringSubmatch(mails[0].body)
	if match == nil {
		t.Fatalf("no link: %s", mails[0].body)
	}
	token, err := url.QueryUnescape(match[1])
	if err != nil {
		t.Fatal(err)
	}

	reset := func(tok, pw string, factor obj) resp {
		body := obj{"token": tok, "password": pw}
		for k, v := range factor {
			body[k] = v
		}
		return x.do("POST", "/v1/auth/password/reset", body)
	}
	x.refused(reset("unknown", newPass, nil), 400, "invalid_request", "token")
	x.refused(reset(token, "short", nil), 400, "invalid_request", "password")
	// The mailbox alone is not enough when the account has a second factor.
	challenge := reset(token, newPass, nil)
	as := assertion(t, key, challenge)
	x.refused(reset(token, newPass, obj{"recovery_code": "0000-0000-0000-0000"}), 400, "invalid_request", "recovery_code")
	x.must(204, reset(token, newPass, obj{"webauthn": as}))
	x.refused(reset(token, newPass, obj{"recovery_code": codes[0]}), 400, "invalid_request", "token")

	if r := b.do("GET", "/v1/auth/session", nil); r.code != 401 {
		t.Fatalf("a session survived the reset: %d", r.code)
	}
	x.refused(x.login("owner@example.com", authTestPassword, nil), 401, "authentication_failed", "")
	x.must(200, x.login("owner@example.com", newPass, obj{"recovery_code": codes[0]}))
	if rows := m.auditRows("user.password_reset"); len(rows) != 1 || rows[0].Details["method"] != "webauthn" || strings.Contains(rows[0].raw, token) {
		t.Fatalf("audit %+v", rows)
	}

	m.srv.cfg.Users.Mail = nil
	x.refused(x.do("POST", "/v1/auth/password/forgot", obj{"email": "owner@example.com"}), 503, "service_unavailable", "")
}

func TestPasswordChangeGate(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(m.ctx, `UPDATE users SET must_change_password = true`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b := m.browser()
	if s := b.must(200, b.login("owner@example.com", authTestPassword, nil)).json(t); s["password_change_required"] != true {
		t.Fatalf("session %v", s)
	}
	for _, p := range []string{"/v1/admin/tenant", "/v1/payments", "/v1/auth/mfa"} {
		b.refused(b.do("GET", p, nil), 403, "password_change_required", "")
	}
	b.must(200, b.do("GET", "/v1/auth/session", nil))
	b.must(204, b.do("POST", "/v1/auth/password", obj{"current_password": authTestPassword, "new_password": newPass}))
	if r := b.do("GET", "/v1/admin/tenant", nil); r.code == 403 {
		t.Fatalf("still gated: %s", r.body)
	}
}

func TestTenantRequiresMFA(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	m.user("admin@example.com", auth.RoleAdmin)
	m.user("viewer@example.com", auth.RoleAuditor)
	owner, admin, viewer := m.browser(), m.browser(), m.browser()
	owner.must(200, owner.login("owner@example.com", authTestPassword, nil))
	admin.must(200, admin.login("admin@example.com", authTestPassword, nil))
	viewer.must(200, viewer.login("viewer@example.com", authTestPassword, nil))
	set := func(b *browser, v string) resp {
		return b.do("PATCH", "/v1/admin/tenant", obj{"settings": obj{"require_mfa": v}})
	}
	owner.must(200, owner.reauth(nil))
	admin.must(200, admin.reauth(nil))
	owner.refused(set(owner, "admins"), 409, "state_transition_invalid", "")
	if r := set(admin, "all"); r.code != 403 {
		t.Fatalf("an admin changed require_mfa: %d %s", r.code, r.body)
	}
	_, codes := owner.enrolTOTP()
	owner.must(200, owner.reauth(obj{"recovery_code": codes[0]}))
	if r := set(owner, "everyone"); r.code != 400 {
		t.Fatalf("bad value: %d", r.code)
	}
	owner.must(200, set(owner, "admins"))

	// The admin's open session is gated until it verifies a factor; the viewer's is not.
	admin.refused(admin.do("GET", "/v1/admin/tenant", nil), 403, "mfa_enrollment_required", "")
	if s := admin.must(200, admin.do("GET", "/v1/auth/session", nil)).json(t); s["mfa_enrollment_required"] != true || s["tenant_require_mfa"] != "admins" {
		t.Fatalf("session %v", s)
	}
	if r := viewer.do("GET", "/v1/payments", nil); r.code != http.StatusOK {
		t.Fatalf("viewer: %d %s", r.code, r.body)
	}
	// API keys are not people.
	if r := m.call("GET", "/v1/payments", "", bearerH(m.key(m.s.TenantID, "test", "secret"))...); r.code != 200 {
		t.Fatalf("api key: %d %s", r.code, r.body)
	}
	_, keyID, _ := admin.enrolKey("Key")
	if r := admin.do("GET", "/v1/admin/tenant", nil); r.code == 403 {
		t.Fatalf("still gated after enrolment: %s", r.body)
	}
	// The last factor cannot be removed while the tenant requires one.
	admin.refused(admin.do("DELETE", "/v1/auth/webauthn/credentials/"+keyID, nil), 409, "state_transition_invalid", "")
	owner.refused(owner.do("POST", "/v1/auth/mfa/disable", obj{}), 409, "state_transition_invalid", "")
}

// The tenant chosen with PayMesh-Tenant brings its own requirement.
func TestMFARequirementFollowsTheSelectedTenant(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		for _, q := range []string{
			`INSERT INTO tenants (id, organization_id, name, country, default_currency, api_version, settings)
				SELECT 'ten_strict', organization_id, 'Strict', country, default_currency, api_version, '{"require_mfa":"all"}' FROM tenants WHERE id = 'ten_api'`,
			`INSERT INTO memberships (user_id, tenant_id, role, created_at) SELECT id, 'ten_strict', 'auditor', now() + interval '1 hour' FROM users`,
		} {
			if _, err := tx.Exec(m.ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	b.must(200, b.do("GET", "/v1/payments", nil))
	h := []string{HeaderCSRF, b.csrf, HeaderTenant, "ten_strict"}
	for k, v := range b.cookies {
		h = append(h, "Cookie", k+"="+v)
	}
	b.refused(m.call("GET", "/v1/payments", "", h...), 403, "mfa_enrollment_required", "")
}

func TestInvitationEmail(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	b.must(200, b.reauth(nil))
	m.runJobs()
	r := m.call("POST", "/v1/admin/users", `{"email":"new@example.com","role":"auditor"}`,
		with(bearerCookies(b), HeaderCSRF, b.csrf, HeaderIdempotencyKey, "inv-mail-1")...)
	b.must(201, r)
	// The e-mailed link goes to the invited address only: the inviter does not get it, or they
	// could set the password of an account for an address they do not own.
	if r.json(t)["invite_emailed"] != true || r.json(t)["invite_url"] != nil || strings.Contains(string(r.body), "token=") {
		t.Fatalf("invitation %s", r.body)
	}
	if mails := m.runJobs(); len(mails) != 1 || !hasMail(mails, "new@example.com", "/dashboard/accept-invite#token=") {
		t.Fatalf("mails %+v", mails)
	}
}

func bearerCookies(b *browser) []string {
	var h []string
	for k, v := range b.cookies {
		h = append(h, "Cookie", k+"="+v)
	}
	return h
}
