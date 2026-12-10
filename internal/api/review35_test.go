package api

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/webauthn/webauthntest"
)

// Review 35 (passkey sign-in).

const passkeyFlags = webauthntest.FlagUV | webauthntest.FlagBE | webauthntest.FlagBS

// Defect: PasskeyOptions refused every client (429) once 100,000 sign-in challenges were open,
// whoever had opened them. At the default login limit (10 a minute per address block, challenges
// live five minutes) about 1,700 IPv6 /64s, a fraction of one /48, keep the table full, so one
// attacker could switch passkey sign-in off for every user of the server.
func TestReview35OthersChallengesDoNotBlockPasskeySignIn(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	pk, r := b.enrolPasskey("Phone", passkeyFlags, nil)
	b.must(201, r)

	// Other addresses hold 100,000 open challenges.
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(m.ctx, `INSERT INTO webauthn_login_challenges (challenge_hash, expires_at, created_at)
			SELECT sha256(int8send(i)), now() + interval '5 minutes', now() FROM generate_series(1, 100000) i`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := m.browser()
	c.must(200, c.passkeyLogin(pk, nil))
}

// One address block cannot hold more than a bounded number of open challenges, whatever the
// login limit is configured to: its oldest are dropped, its newest still signs in.
func TestReview35OpenChallengesAreBoundedPerClient(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	pk, r := b.enrolPasskey("Phone", passkeyFlags, nil)
	b.must(201, r)

	c := m.browser()
	first := c.must(200, c.do("POST", "/v1/auth/passkey/options", obj{})).json(t)["publicKey"].(obj)["challenge"].(string)
	for range 60 {
		c.must(200, c.do("POST", "/v1/auth/passkey/options", obj{}))
	}
	var n int
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		return tx.QueryRow(m.ctx, `SELECT count(*) FROM webauthn_login_challenges`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if n > 20 {
		t.Fatalf("%d open challenges for one client", n)
	}
	// The dropped first challenge signs nobody in; a new one does.
	stale, err := pk.Assert("localhost", mfaOrigin, unb64(t, first))
	if err != nil {
		t.Fatal(err)
	}
	if r := c.do("POST", "/v1/auth/passkey/login", obj{"credential": stale}); r.code != 401 {
		t.Fatalf("dropped challenge: %d %s", r.code, r.body)
	}
	c.must(200, c.passkeyLogin(pk, nil))
}

// Defect: removing a passkey left the sessions it had opened signed in, for up to the 12-hour
// session maximum. A passkey signs in on its own like the password, whose change ends the other
// sessions; an owner who removes a lost or stolen passkey expects whoever used it to be out.
func TestReview35RemovingAPasskeyEndsTheSessionsItOpened(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	pk, r := b.enrolPasskey("Phone", passkeyFlags, nil)
	id := b.must(201, r).json(t)["security_key"].(obj)["id"].(string)
	other, r := b.enrolPasskey("Laptop", passkeyFlags, nil)
	b.must(201, r)

	thief := m.browser()
	thief.must(200, thief.passkeyLogin(pk, nil))
	owner := m.browser() // the owner's own session with the same passkey removes it
	owner.must(200, owner.passkeyLogin(pk, nil))
	laptop := m.browser() // opened with another passkey
	laptop.must(200, laptop.passkeyLogin(other, nil))

	owner.must(204, owner.do("DELETE", "/v1/auth/webauthn/credentials/"+id, nil))

	thief.refused(thief.do("GET", "/v1/auth/session", nil), 401, "authentication_required", "")
	owner.must(200, owner.do("GET", "/v1/auth/session", nil))
	laptop.must(200, laptop.do("GET", "/v1/auth/session", nil))
	b.must(200, b.do("GET", "/v1/auth/session", nil))
	failed := m.browser().passkeyLogin(pk, nil)
	if failed.code != 401 {
		t.Fatalf("removed passkey signed in: %d %s", failed.code, failed.body)
	}
}

// Guard (no defect found): a challenge issued for one ceremony is not accepted by another. The
// second-factor challenge of a password sign-in and a registration challenge do not sign in with
// a passkey, and a passkey sign-in challenge is no second factor.
func TestReview35ChallengesDoNotCrossCeremonies(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	pk, r := b.enrolPasskey("Phone", passkeyFlags, nil)
	b.must(201, r)
	refused := func(name string, r resp) {
		t.Helper()
		if r.code != 401 || r.errCode() != "authentication_failed" {
			t.Fatalf("%s: %d %s", name, r.code, r.body)
		}
	}

	// The second-factor challenge of a password sign-in.
	c := m.browser()
	mfa := assertion(t, pk, c.login("owner@example.com", authTestPassword, nil))
	refused("login second-factor challenge", c.do("POST", "/v1/auth/passkey/login", obj{"credential": mfa}))

	// A registration challenge.
	opts := b.must(200, b.do("POST", "/v1/auth/webauthn/register/options", obj{"passkey": true})).json(t)["publicKey"].(obj)
	reg, err := pk.Assert("localhost", mfaOrigin, unb64(t, opts["challenge"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	refused("registration challenge", m.browser().do("POST", "/v1/auth/passkey/login", obj{"credential": reg}))

	// A passkey sign-in challenge given as the second factor of a password sign-in.
	d := m.browser()
	ch := d.must(200, d.do("POST", "/v1/auth/passkey/options", obj{})).json(t)["publicKey"].(obj)["challenge"].(string)
	as, err := pk.Assert("localhost", mfaOrigin, unb64(t, ch))
	if err != nil {
		t.Fatal(err)
	}
	refused("passkey challenge as second factor", d.login("owner@example.com", authTestPassword, obj{"webauthn": as}))
	// ... and the challenge was not spent by that attempt's failure elsewhere: it still signs in.
	d.must(200, d.do("POST", "/v1/auth/passkey/login", obj{"credential": as}))

	// A wrong RP id or origin.
	for name, mut := range map[string][2]string{"rp id": {"evil.example", mfaOrigin}, "origin": {"localhost", "https://evil.example"}} {
		e := m.browser()
		ch := e.must(200, e.do("POST", "/v1/auth/passkey/options", obj{})).json(t)["publicKey"].(obj)["challenge"].(string)
		as, err := pk.Assert(mut[0], mut[1], unb64(t, ch))
		if err != nil {
			t.Fatal(err)
		}
		refused(name, e.do("POST", "/v1/auth/passkey/login", obj{"credential": as}))
	}
}

// Guard (no defect found): a passkey sign-in skips the password lockout but none of the other
// gates, and it does not lift the lockout. The password-change gate still applies, a suspended
// tenant or a removed membership signs nobody in, and strangers stay locked out of password
// sign-in after the owner signs in with the passkey.
func TestReview35PasskeySignInKeepsTheOtherGates(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	pk, r := b.enrolPasskey("Phone", passkeyFlags, nil)
	b.must(201, r)
	exec := func(q string) {
		t.Helper()
		if err := m.d.System(m.ctx, func(tx db.Tx) error {
			_, err := tx.Exec(m.ctx, q)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	for range 12 {
		m.browser().login("owner@example.com", "wrong password 123", nil)
	}
	c := m.browser()
	c.must(200, c.passkeyLogin(pk, nil))
	m.browser().refused(m.browser().login("owner@example.com", authTestPassword, nil), 401, "authentication_failed", "")

	exec(`UPDATE users SET must_change_password = true`)
	d := m.browser()
	if s := d.must(200, d.passkeyLogin(pk, nil)).json(t); s["password_change_required"] != true {
		t.Fatalf("session %v", s)
	}
	d.refused(d.do("GET", "/v1/payments", nil), 403, "password_change_required", "")
	exec(`UPDATE users SET must_change_password = false`)

	exec(`UPDATE tenants SET status = 'suspended'`)
	if r := m.browser().passkeyLogin(pk, nil); r.code != 401 {
		t.Fatalf("suspended tenant: %d %s", r.code, r.body)
	}
	exec(`UPDATE tenants SET status = 'active'`)
	exec(`DELETE FROM memberships`)
	if r := m.browser().passkeyLogin(pk, nil); r.code != 401 {
		t.Fatalf("no membership: %d %s", r.code, r.body)
	}
}

// Guard (no defect found): the new public routes refuse cross-site browser requests, so another
// site cannot sign a visitor in to the attacker's account (login CSRF).
func TestReview35PasskeyRoutesRefuseCrossSite(t *testing.T) {
	m := newMFATest(t)
	for _, p := range []string{"/v1/auth/passkey/options", "/v1/auth/passkey/login"} {
		for _, h := range [][]string{{"Sec-Fetch-Site", "cross-site"}, {"Origin", "https://evil.example"}} {
			if r := m.call("POST", p, `{}`, h...); r.code != 403 {
				t.Fatalf("%s with %s: %d %s", p, h[0], r.code, r.body)
			}
		}
	}
}

// Guard (no defect found): without a relying party id both routes answer 503 and audit nothing.
func TestReview35PasskeyWithoutRelyingParty(t *testing.T) {
	m := newMFATest(t)
	m.srv.cfg.Users.WebAuthn = nil
	b := m.browser()
	b.refused(b.do("POST", "/v1/auth/passkey/options", obj{}), 503, "service_unavailable", "")
	b.refused(b.do("POST", "/v1/auth/passkey/login", obj{"credential": obj{"id": "x"}}), 503, "service_unavailable", "")
	var n int
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		return tx.QueryRow(m.ctx, `SELECT count(*) FROM audit_events WHERE action = 'user.login_failed'`).Scan(&n)
	}); err != nil || n != 0 {
		t.Fatalf("%d failures audited %v", n, err)
	}
}

// Guard (no defect found): one assertion sent many times at once opens one session.
func TestReview35ConcurrentUseOfOneChallenge(t *testing.T) {
	m := newMFATest(t)
	m.user("owner@example.com", auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login("owner@example.com", authTestPassword, nil))
	pk, r := b.enrolPasskey("Phone", passkeyFlags, nil)
	b.must(201, r)
	ch := b.must(200, b.do("POST", "/v1/auth/passkey/options", obj{})).json(t)["publicKey"].(obj)["challenge"].(string)
	as, err := pk.Assert("localhost", mfaOrigin, unb64(t, ch))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(obj{"credential": as})
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]int, 8)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = m.call("POST", "/v1/auth/passkey/login", string(body)).code
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("statuses %v", codes)
	}
}
