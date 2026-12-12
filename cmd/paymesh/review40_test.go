package main

import (
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// Review 40, defect: a batch looked for a key without revoked_at, but rolling a key sets revoked_at to
// the end of the overlap during which the old key still works. Rolling a key stopped its batches at
// once, and their remaining rows were skipped.
func TestReview40BatchOfARolledKey(t *testing.T) {
	b := newBatchTest(t)
	roll := func(overlap time.Duration) {
		t.Helper()
		if err := b.d.Tenant(b.ctx, b.sc, func(tx db.Tx) error {
			_, err := newKeys(b.d, peppers(b.c, b.s.kek), b.s.log).Roll(b.ctx, tx, b.sc.TenantID, "test", b.id, overlap, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	id := b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	roll(time.Hour)
	b.call(200, "GET", "/v1/batches/"+id, "") // the old key works
	b.run(id)
	b.batch(id, "completed", 1, 0, 0, 0)

	other := b.newKey("secret", nil)
	b.key, b.id = other.Secret, other.ID
	id = b.create("payment_links", `{"amount":100,"currency":"INR"}`)
	roll(0)
	b.run(id)
	if o, err := b.s.batches.Get(b.ctx, b.sc, id); err != nil || o.Status != "cancelled" || o.Skipped != 1 {
		t.Fatalf("batch of a key that no longer works: %+v %v", o, err)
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
