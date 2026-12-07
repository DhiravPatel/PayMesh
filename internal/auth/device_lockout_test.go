package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// Strangers who guess passwords lock the account for themselves and for new browsers, not for a
// browser its owner uses; a known browser has a lockout of its own (ASVS V2.2.1).
func TestLockoutIsPerKnownBrowser(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_device_lock")
	const email, pw = "owner@example.com", "correct horse battery staple"
	for _, e := range []string{email, "other@example.com"} {
		if err := d.System(ctx, func(tx db.Tx) error {
			_, err := CreateUser(ctx, tx, e, "", pw, tenant, "owner")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	u := &Users{DB: d}
	signIn := func(email, password, device string) (*LoginResult, error) {
		return u.SignIn(ctx, SignIn{Email: email, Password: password, Device: device})
	}
	must := func(res *LoginResult, err error) *LoginResult {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := must(signIn(email, pw, ""))
	foreign := must(signIn("other@example.com", pw, "")).DeviceToken // known, but to another account
	guess := func(device string) {
		t.Helper()
		for range maxFailedLogins {
			if _, err := signIn(email, "wrong password guess", device); !errors.Is(err, ErrBadCredentials) {
				t.Fatalf("guess: %v", err)
			}
		}
	}

	guess(foreign)
	for _, dev := range []string{"", foreign, "made-up"} {
		if _, err := signIn(email, pw, dev); !errors.Is(err, ErrLocked) {
			t.Fatalf("device %q after the lockout: %v", dev, err)
		}
	}
	// The owner's browser still signs in and re-authenticates, and that does not unlock strangers.
	known := must(signIn(email, pw, first.DeviceToken))
	p, err := u.Authenticate(ctx, known.Session.Token, "", false)
	if err != nil {
		t.Fatal(err)
	}
	own := WithClient(ctx, Client{Device: first.DeviceToken})
	if err := u.Reauthenticate(own, p, pw, ""); err != nil {
		t.Fatalf("re-authentication from a known browser: %v", err)
	}
	if err := u.Reauthenticate(ctx, p, pw, ""); !errors.Is(err, ErrLocked) {
		t.Fatalf("the session without its browser: %v", err)
	}
	if _, err := signIn(email, pw, ""); !errors.Is(err, ErrLocked) {
		t.Fatalf("strangers were unlocked: %v", err)
	}

	guess(first.DeviceToken)
	if _, err := signIn(email, pw, first.DeviceToken); !errors.Is(err, ErrLocked) {
		t.Fatalf("a known browser has no lockout: %v", err)
	}
}
