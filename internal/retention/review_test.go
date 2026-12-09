package retention

import (
	"sync"
	"testing"
	"time"

	"github.com/paymesh/paymesh/internal/customers"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/idempotency"
)

// Two first payments of a customer at once share the customer.
func TestUpsertAtTheSameTime(t *testing.T) {
	h := newRet(t)
	ref, ids, errs := "user-42", make([]string, 2), make([]error, 2)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			errs[i] = h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
				c, err := h.cs.Upsert(h.ctx, tx, h.sc, customers.Params{Reference: &ref})
				if err == nil {
					ids[i] = c.ID
					time.Sleep(200 * time.Millisecond) // the other one arrives before the commit
				}
				return err
			})
		})
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || ids[0] != ids[1] {
		t.Fatalf("%v %v", ids, errs)
	}
	if err := h.d.Tenant(h.ctx, h.sc, func(tx db.Tx) error {
		_, err := h.cs.Create(h.ctx, tx, h.sc, customers.Params{Reference: &ref})
		return err
	}); err == nil {
		t.Fatal("Create accepted a reference in use")
	}
}

func TestIdempotencyPurgeBatch(t *testing.T) {
	h := newRet(t)
	h.exec(`INSERT INTO idempotency_records (tenant_id, environment, key, request_hash, method, path, state, expires_at)
		SELECT $1, 'test', 'k' || g, 'x', 'POST', '/', 'completed', now() + make_interval(hours => g - 3) FROM generate_series(1, 5) g`, h.sc.TenantID)
	for _, want := range []int64{2, 1} {
		if n, err := idempotency.PurgeBatch(h.ctx, h.d, 2); err != nil || n != want {
			t.Fatalf("%d %v, want %d", n, err, want)
		}
	}
}
