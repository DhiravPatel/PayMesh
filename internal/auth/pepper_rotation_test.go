package auth

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/testdb"
)

var rotatedPepper = []byte("rotated-in-pepper-0123456789abcdefgh")

// ASVS V1.6.1 / V1.6.3: during a pepper rotation a password hash keyed by the previous pepper
// verifies, and verification returns the same Argon2id output re-keyed with the current one. A
// hash keyed by any other pepper is refused.
func TestPasswordPepperRotation(t *testing.T) {
	old := &Users{Pepper: testPepper}
	h, err := old.HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	u := &Users{Pepper: rotatedPepper, PepperPrevious: testPepper}
	ok, up := u.verifyPassword(h, policyTestPassword)
	if !ok || !strings.HasPrefix(up, "$"+pepperedID+"$") {
		t.Fatalf("previous pepper: ok=%v upgrade=%q", ok, up)
	}
	if strings.Split(up, "$")[4] != strings.Split(h, "$")[4] {
		t.Fatal("re-keying changed the salt (a second Argon2id ran)")
	}
	// The rewritten hash needs only the current pepper, and no longer verifies with the old one.
	if ok, again := (&Users{Pepper: rotatedPepper}).verifyPassword(up, policyTestPassword); !ok || again != "" {
		t.Fatalf("re-keyed hash: ok=%v upgrade=%q", ok, again)
	}
	if ok, _ := old.verifyPassword(up, policyTestPassword); ok {
		t.Fatal("re-keyed hash verified with the previous pepper alone")
	}
	if ok, up := u.verifyPassword(up, policyTestPassword); !ok || up != "" {
		t.Fatalf("a hash under the current pepper was re-keyed again: ok=%v upgrade=%q", ok, up)
	}
	for _, pw := range []string{"not the password at all", ""} {
		if ok, up := u.verifyPassword(h, pw); ok || up != "" {
			t.Fatalf("wrong password %q under the previous pepper: ok=%v upgrade=%q", pw, ok, up)
		}
	}
	unrelated, err := (&Users{Pepper: otherPepper}).HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if ok, up := u.verifyPassword(unrelated, policyTestPassword); ok || up != "" {
		t.Fatalf("hash under an unrelated pepper: ok=%v upgrade=%q", ok, up)
	}
	// A previous pepper without a current one never verifies (nothing to re-key to).
	if ok, _ := (&Users{PepperPrevious: testPepper}).verifyPassword(h, policyTestPassword); ok {
		t.Fatal("verified with only a previous pepper")
	}
	// Unpeppered hashes still move straight to the current pepper.
	legacy, err := HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	ok, up = u.verifyPassword(legacy, policyTestPassword)
	if !ok {
		t.Fatal("legacy hash refused during a rotation")
	}
	if ok, _ := (&Users{Pepper: rotatedPepper}).verifyPassword(up, policyTestPassword); !ok {
		t.Fatal("legacy hash not upgraded to the current pepper")
	}
}

// ASVS V1.6.3: an API key whose verifier the previous pepper keyed authenticates during a
// rotation, and its stored verifier and fingerprint are rewritten with the current pepper.
func TestAPIKeyPepperRotation(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_pepper_keys")
	create := func(k *Keys, name string) *APIKey {
		t.Helper()
		var key *APIKey
		if err := d.Tenant(ctx, db.Scope{TenantID: tenant, Environment: "test"}, func(tx db.Tx) error {
			var err error
			key, err = k.Create(ctx, tx, NewKeySpec{TenantID: tenant, Environment: "test", Kind: "secret", Name: name})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return key
	}
	pepperID := func(id string) string {
		t.Helper()
		var got *string
		if err := d.System(ctx, func(tx db.Tx) error {
			return tx.QueryRow(ctx, `SELECT pepper_id FROM api_keys WHERE id = $1`, id).Scan(&got)
		}); err != nil {
			t.Fatal(err)
		}
		if got == nil {
			return ""
		}
		return *got
	}
	ip := netip.MustParseAddr("192.0.2.1")

	before := NewKeys(d, testPepper)
	k1, k2 := create(before, "before rotation"), create(before, "never used")
	foreign := create(NewKeys(d, otherPepper), "unrelated pepper")
	if pepperID(k1.ID) != pepper.ID(testPepper) {
		t.Fatalf("pepper_id %q of a new key, want %q", pepperID(k1.ID), pepper.ID(testPepper))
	}

	rotated := NewKeys(d, rotatedPepper)
	rotated.Previous = testPepper
	wrong := k1.Secret[:len(k1.Secret)-1] + "0"
	if wrong == k1.Secret {
		wrong = k1.Secret[:len(k1.Secret)-1] + "1"
	}
	if _, err := rotated.Authenticate(ctx, wrong, ip); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("wrong secret of a key under the previous pepper: %v", err)
	}
	if pepperID(k1.ID) != pepper.ID(testPepper) {
		t.Fatal("a failed authentication re-keyed the key")
	}
	p, err := rotated.Authenticate(ctx, k1.Secret, ip)
	if err != nil || p.KeyID != k1.ID {
		t.Fatalf("key under the previous pepper: %+v %v", p, err)
	}
	if got := pepperID(k1.ID); got != pepper.ID(rotatedPepper) {
		t.Fatalf("pepper_id after use = %q, want %q", got, pepper.ID(rotatedPepper))
	}
	// The stored verifier is the current pepper's: it needs no previous pepper any more.
	if _, err := NewKeys(d, rotatedPepper).Authenticate(ctx, k1.Secret, ip); err != nil {
		t.Fatalf("re-keyed key without the previous pepper: %v", err)
	}
	if _, err := NewKeys(d, testPepper).Authenticate(ctx, k1.Secret, ip); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("re-keyed key with the old pepper alone: %v", err)
	}
	if _, err := rotated.Authenticate(ctx, foreign.Secret, ip); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("key under an unrelated pepper: %v", err)
	}
	if pepperID(foreign.ID) != pepper.ID(otherPepper) {
		t.Fatal("a refused key was re-keyed")
	}

	// Status counts: only keys that can still authenticate.
	counts, err := APIKeyPepperCounts(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	cur, prev, other := counts.Split(pepper.Set{Current: rotatedPepper, Previous: testPepper})
	if cur != 1 || prev != 1 || other != 1 || counts.Unknown != 0 {
		t.Fatalf("counts %+v: current %d previous %d other %d", counts, cur, prev, other)
	}
	if err := d.Tenant(ctx, db.Scope{TenantID: tenant, Environment: "test"}, func(tx db.Tx) error {
		_, err := Revoke(ctx, tx, tenant, "test", k2.ID, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if counts, err = APIKeyPepperCounts(ctx, d); err != nil || counts.ByID[pepper.ID(testPepper)] != 0 {
		t.Fatalf("a revoked key still counts as using the previous pepper: %+v %v", counts, err)
	}
}

// Fingerprints are recorded on values stored before they were kept: API keys and peppered
// password hashes, not unpeppered hashes, and no password when there is no explicit pepper.
func TestBackfillPepperIDs(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	tenant := testdb.SeedTenant(t, d, "ten_pepper_backfill")
	u := &Users{Pepper: testPepper}
	peppered, err := u.HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := HashPassword(policyTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	sys := func(sql string, args ...any) {
		t.Helper()
		if err := d.System(ctx, func(tx db.Tx) error { _, err := tx.Exec(ctx, sql, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	for id, hash := range map[string]string{"usr_peppered": peppered, "usr_legacy": legacy} {
		sys(`INSERT INTO users (id, email, password_hash, status) VALUES ($1, $1 || '@example.com', $2, 'active')`, id, hash)
	}
	if err := d.Tenant(ctx, db.Scope{TenantID: tenant, Environment: "test"}, func(tx db.Tx) error {
		_, err := NewKeys(d, testPepper).Create(ctx, tx, NewKeySpec{TenantID: tenant, Environment: "test", Kind: "secret", Name: "old"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sys(`UPDATE api_keys SET pepper_id = NULL`)
	pw, err := PasswordPepperCounts(ctx, d)
	if err != nil || pw.Unknown != 1 || pw.Unpeppered != 1 {
		t.Fatalf("passwords before the backfill: %+v %v", pw, err)
	}

	if keys, passwords, err := BackfillPepperIDs(ctx, d, pepper.ID(testPepper), ""); err != nil || keys != 1 || passwords != 0 {
		t.Fatalf("backfill without a password pepper: %d %d %v", keys, passwords, err)
	}
	if keys, passwords, err := BackfillPepperIDs(ctx, d, pepper.ID(testPepper), pepper.ID(testPepper)); err != nil || keys != 0 || passwords != 1 {
		t.Fatalf("backfill: %d %d %v", keys, passwords, err)
	}
	if keys, passwords, err := BackfillPepperIDs(ctx, d, "other", "other"); err != nil || keys+passwords != 0 {
		t.Fatalf("second backfill rewrote fingerprints: %d %d %v", keys, passwords, err)
	}
	pw, err = PasswordPepperCounts(ctx, d)
	if err != nil || pw.ByID[pepper.ID(testPepper)] != 1 || pw.Unknown != 0 || pw.Unpeppered != 1 {
		t.Fatalf("passwords after the backfill: %+v %v", pw, err)
	}
}
