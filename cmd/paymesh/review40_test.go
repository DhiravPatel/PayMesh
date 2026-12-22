package main

import (
	"strings"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
)

// Review 40, defect: a batch looked for a key without revoked_at, but rolling a key sets revoked_at to
// the end of the overlap during which the old key still works. Rolling a key stopped its batches at
// once, and their remaining rows were skipped. Since phase 59 a batch carries on with the key that
// replaced its creator in a roll with an overlap, also after the overlap; it stops when that key does.
func TestReview40BatchOfARolledKey(t *testing.T) {
	b := newBatchTest(t)
	keys := newKeys(b.d, peppers(b.c, b.s.kek), b.s.log)
	roll := func(id string, overlap time.Duration) string {
		t.Helper()
		var next string
		if err := b.d.Tenant(b.ctx, b.sc, func(tx db.Tx) error {
			k, err := keys.Roll(b.ctx, tx, b.sc.TenantID, "test", id, overlap, "")
			if k != nil {
				next = k.ID
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return next
	}
	id := b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	roll(b.id, time.Hour)
	b.call(200, "GET", "/v1/batches/"+id, "") // the old key works
	b.run(id)
	b.batch(id, "completed", 1, 0, 0, 0)

	// Rolled twice with an overlap that has ended since: the old keys no longer work, the newest does.
	other := b.newKey("secret", nil)
	b.key, b.id = other.Secret, other.ID
	id = b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	second := roll(other.ID, time.Hour)
	roll(second, time.Hour)
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `UPDATE api_keys SET revoked_at = now() - interval '1 minute' WHERE id = ANY($1)`, []string{other.ID, second})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.run(id)
	if o, err := b.s.batches.Get(b.ctx, b.sc, id); err != nil || o.Status != "completed" || o.Created != 1 {
		t.Fatalf("batch of a rolled key: %+v %v", o, err)
	}

	// A roll with no overlap is how a leaked key is replaced: its batches stop, as when it is revoked.
	// Revoking the old key during the overlap does the same.
	for _, how := range []string{"no overlap", "revoked in the overlap"} {
		k := b.newKey("secret", nil)
		b.key, b.id = k.Secret, k.ID
		id = b.create("payment_links", `{"amount":100,"currency":"INR"}`)
		if how == "no overlap" {
			roll(k.ID, 0)
		} else {
			roll(k.ID, time.Hour)
			if err := b.d.Tenant(b.ctx, b.sc, func(tx db.Tx) error {
				_, err := auth.Revoke(b.ctx, tx, b.sc.TenantID, "test", k.ID, time.Now())
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		b.run(id)
		if o, err := b.s.batches.Get(b.ctx, b.sc, id); err != nil || o.Status != "cancelled" || o.Skipped != 1 {
			t.Fatalf("batch of a key rolled with %s: %+v %v", how, o, err)
		}
	}

	// The key that replaced the creator is revoked: the batch stops, though the creator still works
	// during its overlap. The newest key of a roll decides.
	third := b.newKey("secret", nil)
	b.key, b.id = third.Secret, third.ID
	id = b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	replacement := roll(third.ID, time.Hour)
	if err := b.d.Tenant(b.ctx, b.sc, func(tx db.Tx) error {
		_, err := auth.Revoke(b.ctx, tx, b.sc.TenantID, "test", replacement, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.call(200, "GET", "/v1/batches/"+id, "") // the creator still works
	b.run(id)
	if o, err := b.s.batches.Get(b.ctx, b.sc, id); err != nil || o.Status != "cancelled" || o.Skipped != 1 ||
		!strings.Contains(o.Error, "the key that replaced it") {
		t.Fatalf("batch of a key whose replacement was revoked: %+v %v", o, err)
	}
}

// Review 40, defect: a suspended account's keys and members can do nothing, but its batches went on
// and refunded payments.
func TestReview40BatchOfASuspendedAccount(t *testing.T) {
	b := newBatchTest(t)
	p, _ := b.pay(5000)
	id := b.create("refunds", `{"payment_id":"`+p+`"}`)
	if err := b.d.System(b.ctx, func(tx db.Tx) error {
		_, err := tx.Exec(b.ctx, `UPDATE tenants SET status = 'suspended' WHERE id = $1`, b.sc.TenantID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.run(id)
	if n := b.count(`SELECT count(*) FROM refunds`); n != 0 {
		t.Fatalf("a suspended account made %d refunds", n)
	}
	if o, err := b.s.batches.Get(b.ctx, b.sc, id); err != nil || o.Status != "cancelled" || o.Error == "" {
		t.Fatalf("batch %+v %v", o, err)
	}
}
