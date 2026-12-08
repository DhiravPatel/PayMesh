package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
)

// The key statements filter on environment themselves, so a test credential cannot reach live
// keys even where row-level security does not apply (a superuser or BYPASSRLS DSN). A System
// transaction bypasses RLS the same way.
func TestKeyStatementsFilterEnvironmentWithoutRLS(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_env")
	k := NewKeys(d, []byte("0123456789abcdef0123456789abcdef"))
	var testKey, liveKey *APIKey
	for _, env := range []string{"test", "live"} {
		if err := d.Tenant(ctx, db.Scope{TenantID: "ten_env", Environment: env}, func(tx db.Tx) error {
			nk, err := k.Create(ctx, tx, NewKeySpec{TenantID: "ten_env", Environment: env, Kind: "secret", Name: env + " key"})
			if env == "test" {
				testKey = nk
			} else {
				liveKey = nk
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.System(ctx, func(tx db.Tx) error {
		keys, err := ListKeys(ctx, tx, "ten_env", "test")
		if err != nil {
			return err
		}
		if len(keys) != 1 || keys[0].ID != testKey.ID {
			t.Errorf("test listing without RLS returned %d keys", len(keys))
		}
		if _, err := GetKey(ctx, tx, "ten_env", "test", liveKey.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("GetKey of a live key in test: %v", err)
		}
		if _, err := Revoke(ctx, tx, "ten_env", "test", liveKey.ID, time.Now()); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("Revoke of a live key in test: %v", err)
		}
		if _, err := k.Roll(ctx, tx, "ten_env", "test", liveKey.ID, time.Hour, "usr_x"); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("Roll of a live key in test: %v", err)
		}
		got, err := GetKey(ctx, tx, "ten_env", "live", liveKey.ID)
		if err != nil {
			return err
		}
		if got.RevokedAt != nil || got.RolledTo != "" {
			t.Errorf("live key changed through test-scoped statements: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A-12: a key is rolled once, and its expiry only ever moves earlier, so repeated rolls cannot
// keep a superseded key alive. The replacement keeps the daily refund limit.
func TestRollOnceNeverExtendsOldKey(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	testdb.SeedTenant(t, d, "ten_roll")
	k := NewKeys(d, []byte("0123456789abcdef0123456789abcdef"))
	sc := db.Scope{TenantID: "ten_roll", Environment: "test"}
	limit := int64(2500)
	var old, next *APIKey
	run := func(fn func(tx db.Tx) error) error { return d.Tenant(ctx, sc, fn) }
	if err := run(func(tx db.Tx) (err error) {
		old, err = k.Create(ctx, tx, NewKeySpec{TenantID: "ten_roll", Environment: "test", Kind: "restricted", Name: "r",
			Scopes: []string{"refunds:write"}, DailyRefundLimit: &limit})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := run(func(tx db.Tx) (err error) {
		next, err = k.Roll(ctx, tx, "ten_roll", "test", old.ID, time.Hour, "usr_x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if next.DailyRefundLimit == nil || *next.DailyRefundLimit != limit {
		t.Fatalf("rolled key lost the daily refund limit: %v", next.DailyRefundLimit)
	}
	if got, err := k.DailyRefundLimit(ctx, next.ID); err != nil || got == nil || *got != limit {
		t.Fatalf("DailyRefundLimit(%s) = %v, %v", next.ID, got, err)
	}
	expiry := func() time.Time {
		var at *APIKey
		if err := run(func(tx db.Tx) (err error) { at, err = GetKey(ctx, tx, "ten_roll", "test", old.ID); return err }); err != nil {
			t.Fatal(err)
		}
		if at.RevokedAt == nil || at.RolledTo != next.ID {
			t.Fatalf("old key after roll: revoked_at %v rolled_to %q", at.RevokedAt, at.RolledTo)
		}
		return at.RevokedAt.Time
	}
	first := expiry()
	// Rolling the same key again (with a longer overlap) is refused and changes nothing.
	if err := run(func(tx db.Tx) error {
		_, err := k.Roll(ctx, tx, "ten_roll", "test", old.ID, 7*24*time.Hour, "usr_x")
		return err
	}); !errors.Is(err, ErrKeyRolled) {
		t.Fatalf("second roll: %v", err)
	}
	if got := expiry(); !got.Equal(first) {
		t.Fatalf("second roll moved the old key's expiry from %v to %v", first, got)
	}
	var keys []*APIKey
	if err := run(func(tx db.Tx) (err error) { keys, err = ListKeys(ctx, tx, "ten_roll", "test"); return err }); err != nil || len(keys) != 2 {
		t.Fatalf("keys after a refused roll: %d %v", len(keys), err)
	}
	// Revoking moves the expiry earlier, never later.
	if err := run(func(tx db.Tx) error {
		_, err := Revoke(ctx, tx, "ten_roll", "test", old.ID, first.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := expiry(); !got.Equal(first) {
		t.Fatalf("revoke extended the old key: %v → %v", first, got)
	}
	// Publishable keys cannot refund, so they carry no limit.
	if err := run(func(tx db.Tx) error {
		_, err := k.Create(ctx, tx, NewKeySpec{TenantID: "ten_roll", Environment: "test", Kind: "publishable", Name: "p", DailyRefundLimit: &limit})
		return err
	}); err == nil {
		t.Fatal("publishable key with a daily refund limit accepted")
	}
}
