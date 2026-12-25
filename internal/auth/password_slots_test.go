package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// fillHashing takes every shared Argon2id place until the returned release is called.
func fillHashing(t *testing.T) (release func()) {
	t.Helper()
	n := 0
	for len(hashing) < cap(hashing) {
		hashing <- struct{}{}
		n++
	}
	done := false
	release = func() {
		if !done {
			done = true
			for range n {
				<-hashing
			}
		}
	}
	t.Cleanup(release)
	return release
}

// Strangers who keep every shared password check busy do not stop a browser the account signed in
// from before: it has a place of its own.
func TestKnownBrowserHasReservedHashPlace(t *testing.T) {
	release := fillHashing(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	ran := false
	if err := limitedAs(ctx, false, func() { ran = true }); !errors.Is(err, context.DeadlineExceeded) || ran {
		t.Fatalf("a stranger got a place: %v %v", err, ran)
	}
	if err := limitedAs(context.Background(), true, func() { ran = true }); err != nil || !ran {
		t.Fatalf("the known browser: %v %v", err, ran)
	}
	if len(knownHashing) != 0 {
		t.Fatal("the reserved place was not given back")
	}
	release()
	if err := limited(context.Background(), func() {}); err != nil {
		t.Fatal(err)
	}
}

func TestSignInFromKnownBrowserWhileBusy(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_hash_place")
	const email, pw = "owner@example.com", "correct horse battery staple"
	if err := d.System(ctx, func(tx db.Tx) error {
		_, err := CreateUser(ctx, tx, email, "", pw, tenant, "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	u := &Users{DB: d}
	first, err := u.SignIn(ctx, SignIn{Email: email, Password: pw})
	if err != nil {
		t.Fatal(err)
	}
	fillHashing(t)
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := u.SignIn(short, SignIn{Email: email, Password: pw, Device: "made-up"}); err == nil {
		t.Fatal("an unknown browser signed in while every place was taken")
	}
	if _, err := u.SignIn(ctx, SignIn{Email: email, Password: pw, Device: first.DeviceToken}); err != nil {
		t.Fatalf("the known browser while busy: %v", err)
	}
}
