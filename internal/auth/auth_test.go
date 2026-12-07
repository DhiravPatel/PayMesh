package auth

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

func TestPasswordAndTOTP(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil || !VerifyPassword(h, "correct horse battery") || VerifyPassword(h, "wrong horse battery!") {
		t.Fatal("argon2id round trip")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("weak password accepted")
	}
	sec := NewTOTPSecret()
	now := time.Unix(1764399600, 0)
	code := TOTPCode(sec, now)
	step, ok := VerifyTOTP(sec, code, now.Add(25*time.Second), 0)
	if !ok {
		t.Fatal("totp within window rejected")
	}
	if _, ok := VerifyTOTP(sec, code, now, step); ok {
		t.Fatal("TOTP replay accepted")
	}
	if _, ok := VerifyTOTP(sec, code, now.Add(5*time.Minute), 0); ok {
		t.Fatal("stale TOTP accepted")
	}
	// RFC 6238 test vector (SHA1, secret "12345678901234567890", T=59 → 94287082 → last 6 digits).
	if c, _ := totpAt("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", 59/30); c != "287082" {
		t.Fatalf("rfc vector %s", c)
	}
}

func TestRBAC(t *testing.T) {
	dev := &Principal{Kind: KindUser, Role: RoleDeveloper, Environment: "live"}
	if dev.Can(ScopeConnectionsWrite) || dev.Can(ScopeRefundsWrite) || !dev.Can(ScopeWebhooksWrite) || !dev.Can(ScopePaymentsRead) {
		t.Fatal("developer live permissions")
	}
	dev.Environment = "test"
	if !dev.Can(ScopeConnectionsWrite) || !dev.Can(ScopeRefundsWrite) {
		t.Fatal("developer test permissions")
	}
	aud := &Principal{Kind: KindUser, Role: RoleAuditor, Environment: "live"}
	if !aud.Can(ScopeAuditRead) || !aud.Can(ScopeExports) || aud.Can(ScopeRefundsWrite) {
		t.Fatal("auditor")
	}
	if (&Principal{Kind: KindUser, Role: RoleAdmin}).Can(ScopeTenantDangerous) || !(&Principal{Kind: KindUser, Role: RoleOwner}).Can(ScopeTenantDangerous) {
		t.Fatal("owner-only")
	}
	rk := &Principal{Kind: KindAPIKey, KeyKind: "restricted", Scopes: []string{"payments:write", "customers:*"}}
	if !rk.Can(ScopePaymentsRead) || !rk.Can(ScopeCustomersPII) || rk.Can(ScopeRefundsWrite) {
		t.Fatal("restricted scopes")
	}
	if (&Principal{Kind: KindAPIKey, KeyKind: "publishable"}).Can(ScopePaymentsRead) {
		t.Fatal("publishable key has scopes")
	}
}

func TestKeysAndSessions(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_a")
	k := NewKeys(d, []byte("0123456789abcdef0123456789abcdef"))
	sc := db.Scope{TenantID: "ten_a", Environment: "test"}
	var created, restricted *APIKey
	allow := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	err := d.Tenant(ctx, sc, func(tx db.Tx) error {
		var err error
		if created, err = k.Create(ctx, tx, NewKeySpec{TenantID: "ten_a", Environment: "test", Kind: "secret", Name: "main"}); err != nil {
			return err
		}
		restricted, err = k.Create(ctx, tx, NewKeySpec{TenantID: "ten_a", Environment: "test", Kind: "restricted", Name: "r",
			Scopes: []string{"payments:read"}, IPAllowlist: allow})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("203.0.113.1")
	p, err := k.Authenticate(ctx, created.Secret, ip)
	if err != nil || p.TenantID != "ten_a" || p.Environment != "test" || p.KeyKind != "secret" {
		t.Fatalf("auth %v %+v", err, p)
	}
	bad := created.Secret[:len(created.Secret)-1] + "x"
	if bad == created.Secret {
		bad = created.Secret[:len(created.Secret)-1] + "y"
	}
	if _, err := k.Authenticate(ctx, bad, ip); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("tampered key: %v", err)
	}
	if _, err := k.Authenticate(ctx, restricted.Secret, ip); !errors.Is(err, ErrIPNotAllowed) {
		t.Fatalf("allowlist: %v", err)
	}
	if _, err := k.Authenticate(ctx, restricted.Secret, netip.MustParseAddr("10.1.2.3")); err != nil {
		t.Fatalf("allowlisted ip: %v", err)
	}
	// Roll with zero overlap: old key stops immediately.
	var rolled *APIKey
	_ = d.Tenant(ctx, sc, func(tx db.Tx) error {
		rolled, err = k.Roll(ctx, tx, "ten_a", "test", created.ID, 0, "usr_x")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := k.Authenticate(ctx, created.Secret, ip); !errors.Is(err, ErrKeyExpired) {
		t.Fatalf("old key after roll: %v", err)
	}
	if _, err := k.Authenticate(ctx, rolled.Secret, ip); err != nil {
		t.Fatalf("new key: %v", err)
	}

	// Users: login, CSRF, lockout, MFA, reauth.
	u := &Users{DB: d,
		EncryptMFA: func(_ context.Context, _ db.Tx, _ string, s []byte) ([]byte, error) {
			return append([]byte("enc:"), s...), nil
		},
		DecryptMFA: func(_ context.Context, _ db.Tx, _ string, b []byte) ([]byte, error) { return b[4:], nil }}
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := CreateUser(ctx, tx, "Owner@Example.com", "Owner", "a-very-long-password", "ten_a", RoleOwner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lr, err := u.Login(ctx, "owner@example.com", "a-very-long-password", "", ip, "test")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := u.Authenticate(ctx, lr.Session.Token, "", false)
	if err != nil || pr.Role != RoleOwner || pr.TenantID != "ten_a" {
		t.Fatalf("session %v %+v", err, pr)
	}
	if _, err := u.Authenticate(ctx, lr.Session.Token, "wrong", true); !errors.Is(err, ErrCSRF) {
		t.Fatalf("csrf: %v", err)
	}
	if _, err := u.Authenticate(ctx, lr.Session.Token, lr.Session.CSRF, true); err != nil {
		t.Fatalf("csrf ok: %v", err)
	}
	secret, _, err := u.SetupMFA(ctx, pr)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.EnableMFA(ctx, pr, TOTPCode(secret, time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Login(ctx, "owner@example.com", "a-very-long-password", "", ip, "t"); !errors.Is(err, ErrMFARequired) {
		t.Fatalf("mfa required: %v", err)
	}
	if !pr.RecentlyReauthenticated(time.Now()) {
		t.Fatal("login must count as a recent authentication")
	}
	for i := 0; i < maxFailedLogins; i++ {
		_, _ = u.Login(ctx, "owner@example.com", "nope-nope-nope", "", ip, "t")
	}
	if _, err := u.Login(ctx, "owner@example.com", "a-very-long-password", "000000", ip, "t"); !errors.Is(err, ErrLocked) {
		t.Fatalf("lockout: %v", err)
	}
	if err := u.Logout(ctx, pr.SessionHash); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Authenticate(ctx, lr.Session.Token, "", false); !errors.Is(err, ErrNoSession) {
		t.Fatalf("after logout: %v", err)
	}
}
