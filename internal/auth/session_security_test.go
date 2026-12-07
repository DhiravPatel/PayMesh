package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/testdb"
)

var testIP = netip.MustParseAddr("203.0.113.20")

func mfaUsers(d *db.DB) *Users {
	return &Users{DB: d,
		EncryptMFA: func(_ context.Context, _ db.Tx, _ string, s []byte) ([]byte, error) {
			return append([]byte("enc:"), s...), nil
		},
		DecryptMFA: func(_ context.Context, _ db.Tx, _ string, b []byte) ([]byte, error) { return b[4:], nil }}
}

func mustCreateUser(t *testing.T, d *db.DB, email, pw, tenantID string) string {
	t.Helper()
	var id string
	if err := d.System(context.Background(), func(tx db.Tx) error {
		u, err := CreateUser(context.Background(), tx, email, "", pw, tenantID, RoleOwner)
		if u != nil {
			id = u.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func mustSignIn(t *testing.T, u *Users, email, pw string) (*LoginResult, *Principal) {
	t.Helper()
	lr, err := u.Login(context.Background(), email, pw, "", testIP, "test-agent")
	if err != nil {
		t.Fatalf("login %s: %v", email, err)
	}
	p, err := u.Authenticate(context.Background(), lr.Session.Token, "", false)
	if err != nil {
		t.Fatalf("authenticate %s: %v", email, err)
	}
	return lr, p
}

func mustExec(t *testing.T, d *db.DB, sql string, args ...any) {
	t.Helper()
	if err := d.System(context.Background(), func(tx db.Tx) error {
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// wrongCodes returns n six-digit codes that are not valid for secret around now.
func wrongCodes(secret string, now time.Time, n int) []string {
	valid := map[string]bool{}
	for off := -2; off <= 2; off++ {
		valid[TOTPCode(secret, now.Add(time.Duration(off)*30*time.Second))] = true
	}
	var out []string
	for i := 0; len(out) < n; i++ {
		if c := fmt.Sprintf("%06d", 100000+i); !valid[c] {
			out = append(out, c)
		}
	}
	return out
}

// REQ-SEC-004: passwords are hashed with Argon2id, memory ≥ 64 MiB, iterations ≥ 3, with a
// random 16-byte salt and a 32-byte key, encoded in PHC format.
func TestArgon2idParametersMeetREQSEC004(t *testing.T) {
	if argonMemory < 64*1024 || argonTime < 3 || argonThreads < 1 || argonKeyLen < 32 {
		t.Fatalf("parameters m=%d t=%d p=%d len=%d", argonMemory, argonTime, argonThreads, argonKeyLen)
	}
	h1, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h1, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		t.Fatalf("not a PHC argon2id v=19 hash: %s", h1)
	}
	var m, it, p int
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &it, &p); err != nil || m < 64*1024 || it < 3 || p < 1 {
		t.Fatalf("stored parameters %q (%v)", parts[3], err)
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	key, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(salt) != 16 || len(key) != 32 {
		t.Fatalf("salt %d bytes, key %d bytes", len(salt), len(key))
	}
	if h2, _ := HashPassword("correct horse battery"); h2 == h1 {
		t.Fatal("two hashes of one password are equal: salt is not random")
	}
}

// ASVS V2.1.1/V2.1.2: at least 12 and at most 128 characters (characters, not bytes).
func TestPasswordLengthLimits(t *testing.T) {
	if MaxPasswordLength != 128 || MinPasswordLength != 12 {
		t.Fatalf("limits %d–%d", MinPasswordLength, MaxPasswordLength)
	}
	for _, tc := range []struct {
		pw string
		ok bool
	}{
		{strings.Repeat("a", 11), false},
		{strings.Repeat("a", 12), true},
		{strings.Repeat("é", 128), true}, // 256 bytes, 128 characters
		{strings.Repeat("a", 129), false},
	} {
		_, err := HashPassword(tc.pw)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrWeakPassword)) {
			t.Errorf("%d characters: %v", len([]rune(tc.pw)), err)
		}
	}
	if !strings.Contains(ErrWeakPassword.Error(), "12–128") {
		t.Errorf("message %q", ErrWeakPassword)
	}
}

// A correct password with wrong TOTP codes locks the account like wrong passwords do: after
// maxFailedLogins failures even the right code is refused until the lockout ends.
func TestSecondFactorFailuresLockAccount(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_tfa")
	u := mfaUsers(d)
	const email, pw = "mfa-lock@example.com", "a-very-long-password"
	uid := mustCreateUser(t, d, email, pw, "ten_tfa")
	_, p := mustSignIn(t, u, email, pw)
	secret, _, err := u.SetupMFA(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := u.EnableMFA(ctx, p, TOTPCode(secret, now)); err != nil {
		t.Fatal(err)
	}
	for i, c := range wrongCodes(secret, now, maxFailedLogins) {
		_, err := u.Login(ctx, email, pw, c, testIP, "t")
		var f *AuthFailure
		if !errors.Is(err, ErrBadMFA) || !errors.As(err, &f) || f.Reason != FailMFA || f.UserID != uid || f.TenantID != "ten_tfa" {
			t.Fatalf("wrong code %d: %v %+v", i+1, err, f)
		}
		if f.LockedNow != (i == maxFailedLogins-1) {
			t.Fatalf("wrong code %d: LockedNow=%v", i+1, f.LockedNow)
		}
	}
	var locked *time.Time
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT locked_until FROM users WHERE id = $1`, uid).Scan(&locked)
	}); err != nil || locked == nil || !locked.After(time.Now()) {
		t.Fatalf("locked_until %v (%v)", locked, err)
	}
	_, err = u.Login(ctx, email, pw, TOTPCode(secret, time.Now().Add(30*time.Second)), testIP, "t")
	var f *AuthFailure
	if !errors.Is(err, ErrLocked) || !errors.As(err, &f) || f.Reason != FailLocked {
		t.Fatalf("correct code during lockout: %v", err)
	}
}

// Wrong passwords at re-authentication and password change, and wrong codes when confirming
// MFA, count towards the same lockout; a locked account can do none of them. A complete
// re-authentication resets the counter.
func TestReauthAndMFAFailuresCountTowardsLockout(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_rfa")
	u := mfaUsers(d)
	const pw = "a-very-long-password"
	mustCreateUser(t, d, "reauth-lock@example.com", pw, "ten_rfa")
	_, p := mustSignIn(t, u, "reauth-lock@example.com", pw)

	for i := 0; i < maxFailedLogins-1; i++ {
		if err := u.Reauthenticate(ctx, p, "not-the-password", ""); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("reauth %d: %v", i, err)
		}
	}
	if err := u.Reauthenticate(ctx, p, pw, ""); err != nil {
		t.Fatalf("correct reauth: %v", err)
	}
	// The counter restarted: nine more failures do not lock, the tenth does.
	for i := 0; i < maxFailedLogins; i++ {
		var err error
		if i%2 == 0 {
			err = u.Reauthenticate(ctx, p, "not-the-password", "")
		} else {
			err = u.ChangePassword(ctx, p, "not-the-password", "another-long-password")
		}
		var f *AuthFailure
		if !errors.Is(err, ErrBadCredentials) || !errors.As(err, &f) || f.LockedNow != (i == maxFailedLogins-1) {
			t.Fatalf("failure %d: %v %+v", i, err, f)
		}
	}
	if err := u.Reauthenticate(ctx, p, pw, ""); !errors.Is(err, ErrLocked) {
		t.Fatalf("reauth while locked: %v", err)
	}
	if err := u.ChangePassword(ctx, p, pw, "another-long-password"); !errors.Is(err, ErrLocked) {
		t.Fatalf("password change while locked: %v", err)
	}
	if _, err := u.Login(ctx, "reauth-lock@example.com", pw, "", testIP, "t"); !errors.Is(err, ErrLocked) {
		t.Fatalf("login while locked: %v", err)
	}

	mustCreateUser(t, d, "enable-lock@example.com", pw, "ten_rfa")
	_, p2 := mustSignIn(t, u, "enable-lock@example.com", pw)
	secret, _, err := u.SetupMFA(ctx, p2)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range wrongCodes(secret, time.Now(), maxFailedLogins) {
		err := u.EnableMFA(ctx, p2, c)
		var f *AuthFailure
		if !errors.Is(err, ErrBadMFA) || !errors.As(err, &f) || f.Reason != FailMFA || f.LockedNow != (i == maxFailedLogins-1) {
			t.Fatalf("enable code %d: %v %+v", i, err, f)
		}
	}
	if err := u.EnableMFA(ctx, p2, TOTPCode(secret, time.Now())); !errors.Is(err, ErrLocked) {
		t.Fatalf("enable while locked: %v", err)
	}
}

// Failed sign-ins take one Argon2id verification whatever the account state, so timing does not
// tell an unknown address from a locked, invited or disabled account.
func TestLoginFailuresTakeComparableTime(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_tim")
	u := &Users{DB: d}
	mustCreateUser(t, d, "invited-timing@example.com", "", "ten_tim")
	mustCreateUser(t, d, "locked-timing@example.com", "a-very-long-password", "ten_tim")
	mustCreateUser(t, d, "disabled-timing@example.com", "a-very-long-password", "ten_tim")
	mustExec(t, d, `UPDATE users SET locked_until = now() + interval '1 hour' WHERE email = 'locked-timing@example.com'`)
	mustExec(t, d, `UPDATE users SET status = 'disabled' WHERE email = 'disabled-timing@example.com'`)
	fastest := func(email string) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			start := time.Now()
			if _, err := u.Login(ctx, email, "wrong-password-guess", "", testIP, "t"); err == nil {
				t.Fatalf("%s: login succeeded", email)
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	unknown := fastest("nobody-timing@example.com")
	for _, email := range []string{"invited-timing@example.com", "locked-timing@example.com", "disabled-timing@example.com"} {
		if got := fastest(email); got < unknown/3 {
			t.Errorf("%s: failure took %s, unknown address %s: the Argon2id verification was skipped", email, got, unknown)
		}
	}
}

// Sessions open in the user's oldest active tenant, end when that tenant is suspended or the
// membership is removed, and a user with no active tenant cannot sign in (same error as a wrong
// password).
func TestSessionRequiresActiveTenantMembership(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_act_a")
	testdb.SeedTenant(t, d, "ten_act_b")
	u := &Users{DB: d}
	const email, pw = "tenants@example.com", "a-very-long-password"
	uid := mustCreateUser(t, d, email, pw, "ten_act_a")
	mustExec(t, d, `INSERT INTO memberships (user_id, tenant_id, role, created_at) VALUES ($1, 'ten_act_b', 'admin', now() + interval '1 second')`, uid)

	lr, p := mustSignIn(t, u, email, pw)
	if lr.Session.TenantID != "ten_act_a" || p.TenantID != "ten_act_a" || p.Role != RoleOwner {
		t.Fatalf("first session: %+v", p)
	}
	mustExec(t, d, `UPDATE tenants SET status = 'suspended' WHERE id = 'ten_act_a'`)
	if _, err := u.Authenticate(ctx, lr.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session on suspended tenant: %v", err)
	}
	if err := u.SwitchContext(ctx, p, "ten_act_a", "test"); err == nil {
		t.Fatal("switching to a suspended tenant must fail")
	}
	lr2, p2 := mustSignIn(t, u, email, pw)
	if lr2.Session.TenantID != "ten_act_b" || p2.Role != RoleAdmin {
		t.Fatalf("login must pick the active tenant: %+v", p2)
	}
	mustExec(t, d, `UPDATE tenants SET status = 'closed' WHERE id = 'ten_act_b'`)
	_, err := u.Login(ctx, email, pw, "", testIP, "t")
	var f *AuthFailure
	if !errors.Is(err, ErrBadCredentials) || !errors.As(err, &f) || f.Reason != FailTenantInactive || f.UserID != uid || f.TenantID == "" {
		t.Fatalf("no active tenant: %v %+v", err, f)
	}
	mustExec(t, d, `UPDATE tenants SET status = 'active' WHERE id = 'ten_act_b'`)
	lr3, _ := mustSignIn(t, u, email, pw)
	mustExec(t, d, `DELETE FROM memberships WHERE user_id = $1 AND tenant_id = 'ten_act_b'`, uid)
	if _, err := u.Authenticate(ctx, lr3.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session after membership removal: %v", err)
	}
}

// Sessions end after IdleTimeout without use and MaxAge after sign-in, however active.
func TestSessionIdleTimeoutAndMaxAge(t *testing.T) {
	if (&Users{}).idle() != 30*time.Minute || (&Users{}).maxAge() != 12*time.Hour {
		t.Fatal("defaults must be 30m idle and 12h absolute")
	}
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_ttl")
	clock := time.Now()
	u := &Users{DB: d, Now: func() time.Time { return clock }, IdleTimeout: 30 * time.Minute, MaxAge: 2 * time.Hour}
	const email, pw = "ttl@example.com", "a-very-long-password"
	mustCreateUser(t, d, email, pw, "ten_ttl")
	start := clock
	lr, _ := mustSignIn(t, u, email, pw)
	if !lr.Session.ExpiresAt.Equal(start.Add(2 * time.Hour)) {
		t.Fatalf("expires_at %s, want sign-in + 2h", lr.Session.ExpiresAt)
	}
	for clock.Sub(start) < 2*time.Hour-29*time.Minute {
		clock = clock.Add(29 * time.Minute)
		if _, err := u.Authenticate(ctx, lr.Session.Token, "", false); err != nil {
			t.Fatalf("active session at +%s: %v", clock.Sub(start), err)
		}
	}
	clock = start.Add(2*time.Hour + time.Minute)
	if _, err := u.Authenticate(ctx, lr.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session past max age: %v", err)
	}

	idle, _ := mustSignIn(t, u, email, pw)
	clock = clock.Add(31 * time.Minute)
	if _, err := u.Authenticate(ctx, idle.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("idle session: %v", err)
	}

	// Lowering the maximum applies to sessions issued before the change.
	long := &Users{DB: d, Now: func() time.Time { return clock }, MaxAge: 12 * time.Hour}
	old, _ := mustSignIn(t, long, email, pw)
	clock = clock.Add(20 * time.Minute)
	short := &Users{DB: d, Now: func() time.Time { return clock }, IdleTimeout: 10 * time.Minute, MaxAge: 15 * time.Minute}
	if _, err := short.Authenticate(ctx, old.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session older than the new maximum: %v", err)
	}
}

// ListSessions shows only the caller's own live sessions; RevokeSession cannot reach another
// user's session.
func TestListAndRevokeOwnSessions(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_ls")
	u := &Users{DB: d}
	const pw = "a-very-long-password"
	mustCreateUser(t, d, "list-a@example.com", pw, "ten_ls")
	mustCreateUser(t, d, "list-b@example.com", pw, "ten_ls")
	_, a1 := mustSignIn(t, u, "list-a@example.com", pw)
	a2lr, _ := mustSignIn(t, u, "list-a@example.com", pw)
	_, b := mustSignIn(t, u, "list-b@example.com", pw)

	list, err := u.ListSessions(ctx, a1)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %+v", err, list)
	}
	var other string
	for _, s := range list {
		if !ids.Valid(s.ID, ids.Session) || s.IP != testIP.String() || s.UserAgent != "test-agent" {
			t.Fatalf("entry %+v", s)
		}
		if !s.Current {
			other = s.ID
		}
	}
	if other == "" || other == SessionID(a1.SessionHash) || list[0].Current == list[1].Current {
		t.Fatalf("exactly one entry must be current: %+v", list)
	}
	bList, _ := u.ListSessions(ctx, b)
	if len(bList) != 1 {
		t.Fatalf("b sees %d sessions", len(bList))
	}
	if _, err := u.RevokeSession(ctx, a1, bList[0].ID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("revoking another user's session: %v", err)
	}
	current, err := u.RevokeSession(ctx, a1, other)
	if err != nil || current {
		t.Fatalf("revoke: %v current=%v", err, current)
	}
	if _, err := u.Authenticate(ctx, a2lr.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("revoked session still works: %v", err)
	}
	if _, err := u.RevokeSession(ctx, a1, other); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("second revoke: %v", err)
	}
	if list, _ := u.ListSessions(ctx, a1); len(list) != 1 || !list[0].Current {
		t.Fatalf("after revoke: %+v", list)
	}
}
