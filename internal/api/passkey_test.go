package api

import (
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/webauthn"
	"github.com/paymesh/paymesh/internal/webauthn/webauthntest"
)

// enrolPasskey registers a software passkey (user verification, backup eligible) for the account.
func (b *browser) enrolPasskey(name string, flags byte, ext map[string]any) (*webauthntest.Authenticator, resp) {
	b.m.t.Helper()
	a, err := webauthntest.New(webauthn.AlgES256)
	if err != nil {
		b.m.t.Fatal(err)
	}
	a.Flags = flags
	opts := b.must(200, b.do("POST", "/v1/auth/webauthn/register/options", obj{"passkey": true})).json(b.m.t)["publicKey"].(obj)
	sel := opts["authenticatorSelection"].(obj)
	if sel["residentKey"] != "required" || sel["userVerification"] != "required" {
		b.m.t.Fatalf("passkey options %v", sel)
	}
	a.UserHandle = unb64(b.m.t, opts["user"].(obj)["id"].(string))
	cred, err := a.Register("localhost", mfaOrigin, unb64(b.m.t, opts["challenge"].(string)))
	if err != nil {
		b.m.t.Fatal(err)
	}
	cred.ClientExtensionResults = ext
	return a, b.do("POST", "/v1/auth/webauthn/register", obj{"name": name, "credential": cred, "passkey": true})
}

// passkeyLogin signs in with a. mutate may change the assertion before it is sent.
func (b *browser) passkeyLogin(a *webauthntest.Authenticator, mutate func(*webauthn.AssertionResponse)) resp {
	b.m.t.Helper()
	opts := b.must(200, b.do("POST", "/v1/auth/passkey/options", obj{})).json(b.m.t)["publicKey"].(obj)
	if allow, _ := opts["allowCredentials"].([]any); len(allow) != 0 || opts["userVerification"] != "required" {
		b.m.t.Fatalf("sign-in options %v", opts)
	}
	cred, err := a.Assert("localhost", mfaOrigin, unb64(b.m.t, opts["challenge"].(string)))
	if err != nil {
		b.m.t.Fatal(err)
	}
	if mutate != nil {
		mutate(cred)
	}
	r := b.do("POST", "/v1/auth/passkey/login", obj{"credential": cred})
	if r.code == 200 {
		b.csrf = r.json(b.m.t)["csrf_token"].(string)
	}
	return r
}

func TestPasskeySignInOverHTTP(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))

	// An authenticator that does not verify the user, or does not keep the credential, is no passkey.
	_, r := b.enrolPasskey("No PIN", webauthntest.FlagBE, nil)
	b.refused(r, 400, "invalid_request", "credential")
	_, r = b.enrolPasskey("Not kept", webauthntest.FlagUV, map[string]any{"credProps": map[string]any{"rk": false}})
	b.refused(r, 400, "invalid_request", "credential")
	pk, r := b.enrolPasskey("Phone", webauthntest.FlagUV|webauthntest.FlagBE|webauthntest.FlagBS, map[string]any{"credProps": map[string]any{"rk": true}})
	if k := b.must(201, r).json(t)["security_key"].(obj); k["passkey"] != true {
		t.Fatalf("registered key %v", k)
	}
	plain, _, _ := b.enrolKey("USB key") // a security key: second factor only

	// Sign-in with no address and no password: two-step verified.
	c := m.browser()
	s := c.must(200, c.passkeyLogin(pk, nil)).json(t)
	if s["mfa_verified"] != true || s["user"].(obj)["email"] != "owner@example.com" {
		t.Fatalf("session %v", s)
	}
	c.must(200, c.do("GET", "/v1/auth/session", nil))
	var method string
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		return tx.QueryRow(m.ctx, `SELECT details->>'method' FROM audit_events WHERE action = 'user.login' ORDER BY seq DESC LIMIT 1`).Scan(&method)
	}); err != nil || method != auth.MethodPasskey {
		t.Fatalf("audited method %q %v", method, err)
	}

	// Refusals answer alike.
	failed := func(name string, r resp) {
		t.Helper()
		if r.code != 401 || r.errCode() != "authentication_failed" {
			t.Fatalf("%s: %d %s", name, r.code, r.body)
		}
	}
	var replay *webauthn.AssertionResponse
	d := m.browser()
	d.must(200, d.passkeyLogin(pk, func(a *webauthn.AssertionResponse) { replay = a }))
	failed("replayed assertion", d.do("POST", "/v1/auth/passkey/login", obj{"credential": replay}))
	failed("a security key is not a passkey", m.browser().passkeyLogin(plain, nil))
	failed("another account's handle", m.browser().passkeyLogin(pk, func(a *webauthn.AssertionResponse) {
		a.Response.UserHandle = webauthntest.B64(webauthn.NewUserHandle())
	}))
	failed("no user handle", m.browser().passkeyLogin(pk, func(a *webauthn.AssertionResponse) { a.Response.UserHandle = "" }))
	pk.Flags = webauthntest.FlagBE // the user was not verified this time
	failed("no user verification", m.browser().passkeyLogin(pk, nil))
	pk.Flags = webauthntest.FlagUV | webauthntest.FlagBE | webauthntest.FlagBS

	// Others typing wrong passwords lock password sign-in, not the passkey.
	for range 12 {
		m.browser().login("owner@example.com", "wrong password 123", nil)
	}
	m.browser().refused(m.browser().login("owner@example.com", authTestPassword, nil), 401, "authentication_failed", "")
	e := m.browser()
	e.must(200, e.passkeyLogin(pk, nil))

	// An expired challenge, and a disabled account, sign nobody in.
	f := m.browser()
	failed("expired challenge", f.passkeyLogin(pk, func(*webauthn.AssertionResponse) {
		if err := m.d.System(m.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(m.ctx, `UPDATE webauthn_login_challenges SET expires_at = now() - interval '1 second'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}))
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(m.ctx, `UPDATE users SET status = 'disabled' WHERE email = 'owner@example.com'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	failed("disabled account", m.browser().passkeyLogin(pk, nil))
}
