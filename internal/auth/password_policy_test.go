package auth

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

var (
	testPepper  = []byte("password-test-pepper-0123456789abcdef")
	otherPepper = []byte("another-pepper-entirely-0123456789ab")
)

const policyTestPassword = "violet anchor drifting slowly"

// ASVS V2.4.5: with a pepper, new hashes are Argon2id (REQ-SEC-004 parameters) keyed with an
// HMAC under a pepper-derived key, in a versioned encoding; they verify only with that pepper.
func TestPepperedPasswordHash(t *testing.T) {
	u := &Users{Pepper: testPepper}
	h, err := u.HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id-hmac1$v=19$m=65536,t=3,p=2$") || strings.Count(h, "$") != 5 {
		t.Fatalf("peppered hash encoding: %s", h)
	}
	if ok, up := u.verifyPassword(h, policyTestPassword); !ok || up != "" {
		t.Fatalf("own pepper: ok=%v upgrade=%q", ok, up)
	}
	if ok, _ := u.verifyPassword(h, policyTestPassword+"x"); ok {
		t.Fatal("wrong password verified")
	}
	if ok, _ := (&Users{Pepper: otherPepper}).verifyPassword(h, policyTestPassword); ok {
		t.Fatal("verified with a different pepper")
	}
	if ok, _ := (&Users{}).verifyPassword(h, policyTestPassword); ok || VerifyPassword(h, policyTestPassword) {
		t.Fatal("verified without the pepper")
	}
	if h2, _ := u.HashPassword(policyTestPassword); h2 == h {
		t.Fatal("two peppered hashes of one password are equal")
	}
	// Without a pepper the format stays the legacy one.
	if h, _ := (&Users{}).HashPassword(policyTestPassword); !strings.HasPrefix(h, "$argon2id$v=19$") {
		t.Fatalf("hash without pepper: %s", h)
	}
}

// A legacy hash verifies with or without a pepper; with one, verification also returns the
// same hash in the peppered format, which then verifies (only) with that pepper.
func TestLegacyPasswordHashUpgrade(t *testing.T) {
	legacy, err := HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if ok, up := (&Users{}).verifyPassword(legacy, policyTestPassword); !ok || up != "" {
		t.Fatalf("legacy without pepper: ok=%v upgrade=%q", ok, up)
	}
	u := &Users{Pepper: testPepper}
	ok, up := u.verifyPassword(legacy, policyTestPassword)
	if !ok || !strings.HasPrefix(up, "$"+pepperedID+"$") {
		t.Fatalf("legacy with pepper: ok=%v upgrade=%q", ok, up)
	}
	if strings.Split(up, "$")[4] != strings.Split(legacy, "$")[4] {
		t.Fatal("the upgrade changed the salt")
	}
	if ok, again := u.verifyPassword(up, policyTestPassword); !ok || again != "" {
		t.Fatalf("upgraded hash: ok=%v upgrade=%q", ok, again)
	}
	if ok, _ := (&Users{Pepper: otherPepper}).verifyPassword(up, policyTestPassword); ok {
		t.Fatal("upgraded hash verified with a different pepper")
	}
	if ok, up := u.verifyPassword(legacy, "not the password at all"); ok || up != "" {
		t.Fatalf("wrong password: ok=%v upgrade=%q", ok, up)
	}
	for _, bad := range []string{"", "$argon2id$v=19$m=1,t=0,p=0$AA$AA", "$bcrypt$x$y$z$w", "plain"} {
		if ok, up := u.verifyPassword(bad, policyTestPassword); ok || up != "" {
			t.Fatalf("malformed hash %q verified", bad)
		}
	}
}

// Every verification costs one Argon2id: peppered, legacy, the dummy and a malformed hash.
func TestPasswordVerificationTimingParity(t *testing.T) {
	u := &Users{Pepper: testPepper}
	peppered, _ := u.HashPassword(policyTestPassword)
	legacy, _ := HashPassword(policyTestPassword)
	fastest := func(fn func()) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			start := time.Now()
			fn()
			best = min(best, time.Since(start))
		}
		return best
	}
	cases := map[string]time.Duration{
		"peppered":  fastest(func() { u.verifyPassword(peppered, "wrong guess for timing") }),
		"legacy":    fastest(func() { u.verifyPassword(legacy, "wrong guess for timing") }),
		"dummy":     fastest(func() { u.dummyVerify("wrong guess for timing") }),
		"malformed": fastest(func() { u.verifyPassword("garbage", "wrong guess for timing") }),
	}
	lo, hi := time.Hour, time.Duration(0)
	for _, d := range cases {
		lo, hi = min(lo, d), max(hi, d)
	}
	if hi > 3*lo {
		t.Fatalf("verification times differ by more than 3x: %v", cases)
	}
}

// ASVS V2.1.7: common passwords, one repeated character or short sequence, the e-mail address
// or its name, and "paymesh" are refused with a specific message; passphrases pass.
func TestPasswordPolicy(t *testing.T) {
	const email = "jane.doe@example.com"
	refused := map[string]string{
		"short":                      PasswordLength,
		strings.Repeat("x", 129):     PasswordLength,
		"aaaaaaaaaaaaaaaa":           PasswordRepeated,
		"abababababababab":           PasswordRepeated,
		"password1234":               PasswordCommon,
		"Password2031!!":             PasswordCommon,
		"P@ssw0rd123456":             PasswordCommon,
		"qwertyuiop123":              PasswordCommon,
		"iloveyou1234":               PasswordCommon,
		"correcthorse":               PasswordCommon,
		"MyPayMeshLogin!":            PasswordContext,
		"login jane.doe@example.com": PasswordContext,
		"JaneDoe1990!!":              PasswordContext,
		"jane.doe.jane.doe":          PasswordContext,
		"letmein!2026":               PasswordCommon,
		"administrator":              PasswordCommon,
		"1q2w3e4r5t6y":               PasswordCommon,
		"monkey123456":               PasswordCommon,
		"bengaluru2025":              PasswordCommon,
		"changeme123456":             PasswordCommon,
		"superman!!!!!!!":            PasswordCommon,
		"welcome@123!":               PasswordCommon,
		strings.Repeat("é", 12):      PasswordRepeated,
		"éééééé":                     PasswordLength,
	}
	for pw, reason := range refused {
		err := CheckPassword(pw, email)
		var pe *PasswordError
		if !errors.As(err, &pe) || pe.Reason != reason || !errors.Is(err, ErrWeakPassword) || pe.Message == "" {
			t.Errorf("%q: got %v, want reason %s", pw, err, reason)
		}
	}
	for _, pw := range []string{
		"correct horse battery staple", "violet anchor drifting slowly", "e2e-local-password-0123",
		"wrong guess number a", "the invitee's own password", "Tr0ub4dor&3-extended", "jane likes long walks",
		strings.Repeat("ab", 3) + "cdefghij", strings.Repeat("y", 11) + "z", "été à paris 2026",
	} {
		if err := CheckPassword(pw, email); err != nil {
			t.Errorf("%q refused: %v", pw, err)
		}
	}
	if err := CheckPassword("JaneDoe1990!!", ""); err != nil {
		t.Errorf("no e-mail: %v", err)
	}
	if len(commonPasswords) < 300 {
		t.Fatalf("denylist has %d entries", len(commonPasswords))
	}
	for pw := range commonPasswords {
		if len([]rune(pw)) < MinPasswordLength || pw != strings.ToLower(pw) {
			t.Fatalf("denylist entry %q is shorter than the minimum or not lower case", pw)
		}
	}
}

type fixedBreach bool

func (b fixedBreach) Breached(context.Context, string) bool { return bool(b) }

// fakeHIBP serves the range API: breached maps a full SHA-1 (upper hex) to its count, and every
// response is padded with count-0 lines, as with Add-Padding.
func fakeHIBP(t *testing.T, breached map[string]int, status int, delay time.Duration) (*httptest.Server, func() []*http.Request) {
	t.Helper()
	var mu sync.Mutex
	var seen []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		time.Sleep(delay)
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		prefix := strings.TrimPrefix(r.URL.Path, "/range/")
		for full, n := range breached {
			if strings.HasPrefix(full, prefix) {
				_, _ = fmt.Fprintf(w, "%s:%d\r\n", full[5:], n)
			}
		}
		for i := 0; i < 50; i++ {
			_, _ = fmt.Fprintf(w, "%035X:0\r\n", i)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []*http.Request {
		mu.Lock()
		defer mu.Unlock()
		return append([]*http.Request(nil), seen...)
	}
}

func sha1Upper(s string) string {
	sum := sha1.Sum([]byte(s))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// The HIBP check sends only the 5-character SHA-1 prefix with Add-Padding, refuses a breached
// password, ignores padding lines, and fails open (with a WARN log) on errors and timeouts.
func TestHIBPBreachCheck(t *testing.T) {
	ctx := context.Background()
	const breachedPW, cleanPW = "breached passphrase example", "never seen passphrase example"
	padded := sha1Upper(cleanPW)[:5] + fmt.Sprintf("%035X", 7) // same prefix as cleanPW, count 0
	srv, seen := fakeHIBP(t, map[string]int{sha1Upper(breachedPW): 4021, padded: 0}, http.StatusOK, 0)
	var logs bytes.Buffer
	h := &HIBP{Endpoint: srv.URL + "/range/", Client: srv.Client(), Log: slog.New(slog.NewTextHandler(&logs, nil))}

	if !h.Breached(ctx, breachedPW) {
		t.Fatal("breached password not found")
	}
	if h.Breached(ctx, cleanPW) {
		t.Fatal("clean password reported as breached")
	}
	if len(seen()) != 2 {
		t.Fatalf("%d range requests, want 2", len(seen()))
	}
	for _, r := range seen() {
		if r.Header.Get("Add-Padding") != "true" || len(strings.TrimPrefix(r.URL.Path, "/range/")) != 5 || r.URL.RawQuery != "" {
			t.Fatalf("request %s %v: want only a 5-character prefix with Add-Padding", r.URL, r.Header)
		}
	}
	u := &Users{Breach: h}
	var pe *PasswordError
	if err := u.CheckNewPassword(ctx, breachedPW, ""); !errors.As(err, &pe) || pe.Reason != PasswordBreached {
		t.Fatalf("CheckNewPassword(breached): %v", err)
	}
	if err := u.CheckNewPassword(ctx, cleanPW, ""); err != nil {
		t.Fatalf("CheckNewPassword(clean): %v", err)
	}
	if logs.Len() != 0 {
		t.Fatalf("unexpected log: %s", logs.String())
	}

	// Failing open: server errors and timeouts accept the password and log a warning.
	down, _ := fakeHIBP(t, nil, http.StatusServiceUnavailable, 0)
	slow, _ := fakeHIBP(t, nil, http.StatusOK, 300*time.Millisecond)
	for name, h := range map[string]*HIBP{
		"server error": {Endpoint: down.URL + "/range/", Client: down.Client(), Log: slog.New(slog.NewTextHandler(&logs, nil))},
		"timeout":      {Endpoint: slow.URL + "/range/", Client: slow.Client(), Timeout: 50 * time.Millisecond, Log: slog.New(slog.NewTextHandler(&logs, nil))},
	} {
		logs.Reset()
		if h.Breached(ctx, breachedPW) {
			t.Errorf("%s: reported breached", name)
		}
		if !strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), breachedPW) {
			t.Errorf("%s: log %q", name, logs.String())
		}
	}
	if NewBreachChecker("off", nil) != nil || NewBreachChecker("", nil) != nil {
		t.Fatal("breach check enabled while off")
	}
	if _, ok := NewBreachChecker("hibp", nil).(*HIBP); !ok {
		t.Fatal("hibp mode has no HIBP checker")
	}
}

func storedHash(t *testing.T, d *db.DB, email string) string {
	t.Helper()
	var h string
	if err := d.System(context.Background(), func(tx db.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT password_hash FROM users WHERE email = $1`, email).Scan(&h)
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

// A successful sign-in rewrites a legacy hash in the peppered format; a failed one does not.
// Afterwards the account opens only with the pepper. A password change stores a peppered hash
// and applies the policy (including the breach check) to the new password.
func TestPepperUpgradeOnLoginAndPasswordChange(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_pep")
	const email = "pepper@example.com"
	mustCreateUser(t, d, email, policyTestPassword, "ten_pep")
	legacy := storedHash(t, d, email)
	u := &Users{DB: d, Pepper: testPepper}
	if _, err := u.Login(ctx, email, "a wrong password guess", "", testIP, "t"); err == nil || storedHash(t, d, email) != legacy {
		t.Fatalf("failed login: %v; hash changed: %v", err, storedHash(t, d, email) != legacy)
	}
	_, p := mustSignIn(t, u, email, policyTestPassword)
	upgraded := storedHash(t, d, email)
	if !strings.HasPrefix(upgraded, "$"+pepperedID+"$") {
		t.Fatalf("hash after sign-in: %s", upgraded)
	}
	mustSignIn(t, u, email, policyTestPassword)
	if storedHash(t, d, email) != upgraded {
		t.Fatal("a peppered hash was rewritten again")
	}
	for name, other := range map[string]*Users{"no pepper": {DB: d}, "other pepper": {DB: d, Pepper: otherPepper}} {
		if _, err := other.Login(ctx, email, policyTestPassword, "", testIP, "t"); !errors.Is(err, ErrBadCredentials) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	mustExec(t, d, `UPDATE users SET failed_logins = 0 WHERE email = $1`, email)

	var pe *PasswordError
	if err := u.ChangePassword(ctx, p, policyTestPassword, "Pepper1990!!!"); !errors.As(err, &pe) || pe.Reason != PasswordContext {
		t.Fatalf("e-mail-based new password: %v", err)
	}
	if err := u.ChangePassword(ctx, p, policyTestPassword, "football2026!"); !errors.As(err, &pe) || pe.Reason != PasswordCommon {
		t.Fatalf("common new password: %v", err)
	}
	breachy := &Users{DB: d, Pepper: testPepper, Breach: fixedBreach(true)}
	if err := breachy.ChangePassword(ctx, p, policyTestPassword, "fresh passphrase for pepper"); !errors.As(err, &pe) || pe.Reason != PasswordBreached {
		t.Fatalf("breached new password: %v", err)
	}
	if storedHash(t, d, email) != upgraded {
		t.Fatal("a refused new password changed the hash")
	}
	if err := u.ChangePassword(ctx, p, policyTestPassword, "fresh passphrase for pepper"); err != nil {
		t.Fatal(err)
	}
	if h := storedHash(t, d, email); !strings.HasPrefix(h, "$"+pepperedID+"$") || h == upgraded {
		t.Fatalf("hash after change: %s", h)
	}
	mustSignIn(t, u, email, "fresh passphrase for pepper")
}

// Accepting an invitation applies the policy only to a password the token chooses (a current
// password is verified, not judged), and an account with MFA also needs a valid code: a missing
// code is ErrMFARequired, a wrong one ErrBadMFA and counted against the token and the account.
func TestInvitationAcceptancePolicyAndMFA(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	a, b := testdb.SeedTenant(t, d, "ten_ipol_a"), testdb.SeedTenant(t, d, "ten_ipol_b")
	u := mfaUsers(d)
	u.Pepper = testPepper

	// A token that chooses the password: the policy applies, the hash is peppered.
	inv := inviteEmail(t, d, "new.hire@ipol.example.com", a, RoleAdmin)
	var pe *PasswordError
	for pw, reason := range map[string]string{"qwertyuiop2025": PasswordCommon, "NewHire2026!!": PasswordContext, "my paymesh password": PasswordContext} {
		if err := u.AcceptInvite(ctx, inv.Token, pw); !errors.As(err, &pe) || pe.Reason != reason {
			t.Fatalf("%q: %v", pw, err)
		}
	}
	if err := u.AcceptInvite(ctx, inv.Token, "chosen by the new hire"); err != nil {
		t.Fatal(err)
	}
	if h := storedHash(t, d, "new.hire@ipol.example.com"); !strings.HasPrefix(h, "$"+pepperedID+"$") {
		t.Fatalf("invitee hash: %s", h)
	}

	// An existing account whose current password predates the policy can still accept.
	mustCreateUser(t, d, "legacy@ipol.example.com", "password123456", a)
	if err := u.AcceptInvite(ctx, inviteEmail(t, d, "legacy@ipol.example.com", b, RoleFinance).Token, "password123456"); err != nil {
		t.Fatalf("existing account with an old weak password: %v", err)
	}

	// An existing account with MFA.
	const email, pw = "mfa.member@ipol.example.com", "mfa member passphrase"
	uid := mustCreateUser(t, d, email, pw, a)
	_, p := mustSignIn(t, u, email, pw)
	secret, _, err := u.SetupMFA(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := u.EnableMFA(ctx, p, TOTPCode(secret, now)); err != nil {
		t.Fatal(err)
	}
	tok := inviteEmail(t, d, email, b, RoleDeveloper).Token
	if err := u.AcceptInvitation(ctx, tok, pw, ""); !errors.Is(err, ErrMFARequired) {
		t.Fatalf("no code: %v", err)
	}
	if err := u.AcceptInvitation(ctx, tok, pw, wrongCodes(secret, now, 1)[0]); !errors.Is(err, ErrBadMFA) {
		t.Fatalf("wrong code: %v", err)
	}
	var fails, attempts int
	if err := d.System(ctx, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT failed_logins FROM users WHERE id = $1`, uid).Scan(&fails); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT failed_attempts FROM user_invitations WHERE token_hash = $1`, hashToken(tok)).Scan(&attempts)
	}); err != nil || fails != 1 || attempts != 1 {
		t.Fatalf("wrong code counted: failed_logins=%d failed_attempts=%d (%v)", fails, attempts, err)
	}
	if invMembership(t, d, uid, b) != "" {
		t.Fatal("membership created without a valid code")
	}
	if err := u.AcceptInvitation(ctx, tok, pw, TOTPCode(secret, now.Add(30*time.Second))); err != nil {
		t.Fatalf("valid code: %v", err)
	}
	if invMembership(t, d, uid, b) != RoleDeveloper {
		t.Fatal("no membership after acceptance")
	}
}
