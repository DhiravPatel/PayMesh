package payments

import (
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/routing"
)

// A payment whose transaction is still open must not hold up the next payment of the same
// connection: with one counter row per connection and day, all of them queued behind it.
func TestRoutingCounterDoesNotSerialisePayments(t *testing.T) {
	h := newHarness(t)
	conn, now := ids.New(ids.Connection), time.Now()
	add := func(tx db.Tx) error { return countAttempt(h.ctx, tx, h.s, conn, "INR", now, 100) }
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
		// What a replica of the previous version writes during a rolling upgrade counts too.
		_, err := tx.Exec(h.ctx, `INSERT INTO routing_counters (tenant_id, environment, connection_id, day, count, amount) VALUES ($1,$2,$3,$4,2,50)`,
			h.s.TenantID, h.s.Environment, conn, counterDay(now))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	passed := 0
	if err := h.d.Tenant(h.ctx, h.s, func(open db.Tx) error {
		if err := add(open); err != nil {
			return err
		}
		// A try that picks the slot of the open transaction times out; five in a row do not.
		for range 5 {
			if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
				if _, err := tx.Exec(h.ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
					return err
				}
				return add(tx)
			}); err == nil {
				passed++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if passed == 0 {
		t.Fatal("every payment waited for the open one")
	}
	// Another currency counts as attempts only.
	if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error { return countAttempt(h.ctx, tx, h.s, conn, "JPY", now, 7) }); err != nil {
		t.Fatal(err)
	}
	var got map[string]routing.Counter
	if err := h.d.TenantRead(h.ctx, h.s, func(tx db.Tx) (err error) {
		got, err = RoutingCounters(h.ctx, tx, h.s, now, "INR")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := (routing.Counter{Count: int64(passed) + 4, Amount: int64(passed)*100 + 150}); got[conn] != want {
		t.Fatalf("counter %+v, want %+v", got[conn], want)
	}
}
