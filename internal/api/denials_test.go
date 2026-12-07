package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// testDenialLog is a denialLog whose background writer does not run.
func testDenialLog() *denialLog {
	return &denialLog{log: slog.New(slog.DiscardHandler), keys: map[denialKey]*denial{}, byActor: map[string]int{}, wake: make(chan struct{}, 1)}
}

// A client in a loop gets one event at once, then ever fewer, and no refusal goes uncounted.
func TestDenialLoopIsAggregated(t *testing.T) {
	l := testDenialLog()
	k := denialKey{actor: "key_1", route: "POST /v1/refunds", code: "permission_denied"}
	start := time.Now()
	sent, counted, events := 0, 0, 0
	for sec := range 6 * 3600 {
		now := start.Add(time.Duration(sec) * time.Second)
		l.record(k, "", audit.Event{}, now)
		sent++
		for _, d := range l.due(now, false) {
			counted += d.count
			events++
		}
		if sec == 0 && events != 1 {
			t.Fatal("the first refusal is not written at once")
		}
		if sec == 59 && events != 1 {
			t.Fatalf("%d events in the first minute", events)
		}
	}
	// 1 + doubling windows 1, 2, 4, 8, 16, 32 and then 60 minutes.
	if events < 8 || events > 13 {
		t.Fatalf("%d events in 6 hours", events)
	}
	for _, d := range l.due(start.Add(6*time.Hour), true) {
		counted += d.count
	}
	if counted != sent {
		t.Fatalf("%d of %d refusals counted", counted, sent)
	}
	// After a quiet hour the key is forgotten.
	l.due(start.Add(8*time.Hour), false)
	if len(l.keys) != 0 {
		t.Fatalf("%d idle keys kept", len(l.keys))
	}
	// A page polling every 90 seconds is held back as well.
	events = 0
	for sec := 0; sec < 24*3600; sec += 5 {
		now := start.Add(10*time.Hour + time.Duration(sec)*time.Second)
		if sec%90 == 0 {
			l.record(k, "", audit.Event{}, now)
		}
		events += len(l.due(now, false))
	}
	if events > 32 {
		t.Fatalf("%d events a day for a polling client", events)
	}
}

func TestDenialBudgets(t *testing.T) {
	l := testDenialLog()
	now := time.Now()
	for a := range 20 {
		for r := range 30 {
			l.record(denialKey{actor: fmt.Sprint("key_", a), route: fmt.Sprint(r)}, "", audit.Event{}, now)
		}
	}
	out := l.due(now, true)
	by := map[string]int{}
	for _, d := range out {
		by[d.key.actor]++
	}
	if len(out) != denialsPerMinute {
		t.Fatalf("%d events in a minute", len(out))
	}
	for a, n := range by {
		if n > denialsPerActor {
			t.Fatalf("%s: %d events in a minute", a, n)
		}
	}
	if again := l.due(now.Add(59*time.Second), true); len(again) != 0 {
		t.Fatalf("%d more events in the same minute", len(again))
	}
	// A failed write is counted in the key's next event.
	l.restore(out[:1])
	if d := l.keys[out[0].key]; d.count != 1 {
		t.Fatalf("restored count %d", d.count)
	}
	for i := range 2 * denialMaxKeys {
		l.record(denialKey{actor: "key_x", route: fmt.Sprint("x", i)}, "", audit.Event{}, now)
	}
	if len(l.keys) > denialMaxKeys {
		t.Fatalf("%d keys held", len(l.keys))
	}
}

// waitAudit waits for the asynchronous access.denied events.
func (it *itest) waitAudit(n int) []authAuditRow {
	it.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		rows := it.auditRows("access.denied")
		if len(rows) >= n {
			return rows
		}
		if time.Now().After(deadline) {
			it.t.Fatalf("%d access.denied events, want %d: %+v", len(rows), n, rows)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ASVS V7.2.2: refused access of an authenticated caller is in the audit log of the caller's own
// tenant, with the actor and the route pattern but nothing of the request.
func TestAccessDenialsAreAudited(t *testing.T) {
	it := newITest(t)
	other := testdb.SeedTenant(t, it.d, "ten_other")
	restricted := it.key(it.s.TenantID, "test", "restricted", "payments:read")
	secret := it.key(it.s.TenantID, "test", "secret")
	publishable := it.key(it.s.TenantID, "test", "publishable")
	var fenced *auth.APIKey
	if err := it.d.Tenant(it.ctx, it.s, func(tx db.Tx) (err error) {
		fenced, err = it.srv.cfg.Keys.Create(it.ctx, tx, auth.NewKeySpec{TenantID: it.s.TenantID, Environment: "test", Kind: "secret", Name: "fenced"})
		if err == nil {
			_, err = tx.Exec(it.ctx, `UPDATE api_keys SET ip_allowlist = '{192.0.2.0/24}' WHERE id = $1 AND tenant_id = $2 AND environment = $3`, fenced.ID, it.s.TenantID, it.s.Environment)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cookies, _ := it.secLogin("viewer@example.com", authTestPassword, auth.RoleSupport, true)
	denied := func(r resp) {
		t.Helper()
		if r.code != http.StatusForbidden || r.errCode() != "permission_denied" {
			t.Fatalf("%d %s", r.code, r.body)
		}
	}
	last := func(n int, reason string) authAuditRow {
		t.Helper()
		rows := it.waitAudit(n)
		row := rows[len(rows)-1]
		got, _ := row.Details["reason"].(string)
		if len(rows) != n || got != reason || row.TenantID != it.s.TenantID || row.Details["code"] != "permission_denied" || row.Details["count"] != 1.0 {
			t.Fatalf("event %d (%s): %+v", n, reason, row)
		}
		return row
	}

	for range 5 {
		denied(it.call("GET", "/v1/customers/cus_SECRETID?email=private@example.com", "", "Authorization", "Bearer "+restricted))
	}
	row := last(1, "")
	if row.ActorType != "api_key" || !strings.HasPrefix(row.ActorID, "key_") || row.Details["route"] != "GET /v1/customers/{id}" ||
		strings.Contains(row.raw, "SECRETID") || strings.Contains(row.raw, "private") {
		t.Fatalf("restricted key: %+v", row)
	}
	denied(it.call("GET", "/v1/payments", "", "Authorization", "Bearer "+secret, HeaderTenant, other))
	if row = last(2, denyTenant); strings.Contains(row.raw, other) {
		t.Fatalf("the other tenant is named: %s", row.raw)
	}
	denied(it.call("GET", "/v1/payments", "", "Authorization", "Bearer "+publishable))
	last(3, denyPublishable)
	denied(it.call("GET", "/v1/payments", "", "Authorization", "Bearer "+fenced.Secret))
	if row = last(4, denyIP); row.ActorID != fenced.ID {
		t.Fatalf("key outside its allowlist: %+v", row)
	}
	denied(it.call("GET", "/v1/payments", "", append([]string{HeaderTenant, other}, cookies...)...))
	if row = last(5, denyTenant); row.ActorType != "user" || row.ActorID != it.userID("viewer@example.com") {
		t.Fatalf("session: %+v", row)
	}

	// Normal flow and unauthenticated refusals are only counted.
	if r := it.call("POST", "/v1/auth/reauth", `{"password":"x"}`, cookies...); r.errCode() != "csrf_token_invalid" {
		t.Fatalf("%d %s", r.code, r.body)
	}
	if r := it.call("POST", "/v1/auth/login", `{}`, "Sec-Fetch-Site", "cross-site"); r.errCode() != "permission_denied" {
		t.Fatalf("%d %s", r.code, r.body)
	}
	// Invalid credentials and methods.
	it.call("GET", "/v1/payments", "", "Authorization", "Bearer sk_test_nonsense")
	for _, m := range []string{"DELETE", "MADEUP1", "MADEUP2"} {
		if r := it.call(m, "/v1/payments", ""); r.code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: %d", m, r.code)
		}
	}
	sec := it.srv.sec
	for name, v := range map[string]struct{ got, want float64 }{
		"permission_denied": {sec.denied.With("permission_denied").Value(), 10},
		"csrf":              {sec.denied.With("csrf_token_invalid").Value(), 1},
		"invalid_key":       {sec.failures.With("api_key", "invalid_key").Value(), 1},
		"ip_not_allowed":    {sec.failures.With("api_key", "ip_not_allowed").Value(), 1},
		"405 DELETE":        {sec.methods.With("DELETE").Value(), 1},
		"405 other":         {sec.methods.With("other").Value(), 2},
	} {
		if v.got != v.want {
			t.Errorf("%s counted %v times, want %v", name, v.got, v.want)
		}
	}

	// The four repeated refusals are written at shutdown, and the chain stays valid.
	it.srv.Close(it.ctx)
	if rows := it.auditRows("access.denied"); len(rows) != 6 || rows[5].Details["count"] != 4.0 || rows[5].Details["since"] == nil {
		t.Fatalf("after Close: %+v", rows)
	}
	if res, err := audit.Verify(context.Background(), it.d); err != nil || !res.OK {
		t.Fatalf("audit chain: %+v %v", res, err)
	}
}

// ASVS V2.8.5: a TOTP code used again is refused, recorded under its own reason, counted and
// e-mailed to the owner, at sign-in, re-authentication and invitations.
func TestReusedTOTPCodeIsReported(t *testing.T) {
	m := newMFATest(t)
	const email = "totp@example.com"
	m.user(email, auth.RoleOwner)
	b := m.browser()
	b.must(200, b.login(email, authTestPassword, nil))
	secret := b.must(200, b.do("POST", "/v1/auth/mfa/setup", obj{})).json(t)["secret"].(string)
	// The newest acceptable code: it stays in the accepted range for the whole test.
	code := auth.TOTPCode(secret, time.Now().Add(30*time.Second))
	b.must(200, b.do("POST", "/v1/auth/mfa/enable", obj{"totp_code": code}))
	m.runJobs()

	b.refused(b.do("POST", "/v1/auth/reauth", obj{"password": authTestPassword, "totp_code": code}), 401, "authentication_failed", "totp_code")
	b.refused(m.browser().login(email, authTestPassword, obj{"totp_code": code}), 401, "authentication_failed", "totp_code")
	for action, kind := range map[string]string{"user.reauth_failed": "reauth", "user.login_failed": "login"} {
		rows := m.auditRows(action)
		if len(rows) != 1 || rows[0].Details["reason"] != auth.FailTOTPReused {
			t.Errorf("%s: %+v", action, rows)
		}
		if n := m.srv.sec.failures.With(kind, auth.FailTOTPReused).Value(); n != 1 {
			t.Errorf("%s reuse counted %v times", kind, n)
		}
	}
	if mails := m.runJobs(); len(mails) != 2 || !hasMail(mails, email, "used twice") {
		t.Fatalf("notices: %+v", mails)
	}

	// Accepting an invitation to another tenant with the same code.
	other := testdb.SeedTenant(t, m.d, "ten_inviting")
	var token string
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		inv, err := auth.InviteByEmail(m.ctx, tx, auth.InviteRequest{Email: email, TenantID: other, Role: auth.RoleSupport, TTL: time.Hour})
		if err == nil {
			token = inv.Token
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.refused(m.browser().do("POST", "/v1/auth/invitations/accept", obj{"token": token, "password": authTestPassword, "totp_code": code}), 400, "invalid_request", "totp_code")
	if rows := m.auditRows("user.mfa_failed"); len(rows) != 1 || rows[0].Details["reason"] != auth.FailTOTPReused || rows[0].Details["via"] != "invitation" ||
		rows[0].TenantID == other || rows[0].ActorID != m.userID(email) { // the account's own tenant, not the inviting one
		t.Fatalf("invitation: %+v", rows)
	}

	// A wrong password there counts, locks and is audited like one at sign-in.
	if err := m.d.System(m.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(m.ctx, `UPDATE users SET failed_logins = 9 WHERE email = $1`, email)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	accept := func(token string) {
		t.Helper()
		b.refused(m.browser().do("POST", "/v1/auth/invitations/accept", obj{"token": token, "password": "not the password at all"}), 400, "invalid_request", "token")
	}
	accept(token)
	accept(token) // locked now
	accept("no-such-token")
	failed, locked := m.auditRows("user.login_failed"), m.auditRows("user.locked")
	if n := len(failed); n != 3 || failed[1].Details["reason"] != auth.FailBadCredentials || failed[2].Details["reason"] != auth.FailLocked ||
		failed[1].Details["via"] != "invitation" || failed[1].TenantID == other {
		t.Errorf("failed acceptances: %+v", failed)
	}
	if len(locked) != 1 || locked[0].Details["via"] != "invitation" || locked[0].ActorID != m.userID(email) || locked[0].TenantID == other {
		t.Errorf("lockout: %+v", locked)
	}
	if n := m.srv.sec.lockouts.With("invitation").Value(); n != 1 {
		t.Errorf("lockout counted %v times", n)
	}
	for _, reason := range []string{auth.FailBadCredentials, auth.FailLocked, "invalid_token"} {
		if n := m.srv.sec.failures.With("invitation", reason).Value(); n != 1 {
			t.Errorf("invitation %s counted %v times", reason, n)
		}
	}
}
