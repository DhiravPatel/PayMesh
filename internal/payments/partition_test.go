package payments

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
)

// payments has a partition for every month the installation has run. Loading and saving one
// payment must touch only its own month: the cost and the locks would otherwise grow with age.
func TestPaymentLookupTouchesOneMonth(t *testing.T) {
	h := newHarness(t)
	h.addConn(1, nil)
	o := h.create(5000, card())
	touched := func(id string) (n int) {
		t.Helper()
		if err := h.d.Tenant(h.ctx, h.s, func(tx db.Tx) error {
			p, err := loadPayment(h.ctx, tx, h.s, id, true)
			if err != nil {
				return err
			}
			if err := savePayment(h.ctx, tx, p); err != nil {
				return err
			}
			return tx.QueryRow(h.ctx, `SELECT count(DISTINCT l.relation) FROM pg_locks l JOIN pg_inherits i ON i.inhrelid = l.relation
				WHERE l.pid = pg_backend_pid() AND i.inhparent = 'payments'::regclass`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	wide := 0
	for range 20 {
		if touched(o.ID) > 2 { // two around the turn of a month
			wide++
		}
	}
	// PostgreSQL prices a generic plan over all months once per connection and statement, at the
	// sixth execution, and then stays with the plan for one month.
	if wide > 4 {
		t.Fatalf("%d of 20 payments locked the partitions of other months", wide)
	}
	// A payment outside the month its id names is still found.
	h.sql(`UPDATE payments SET created_at = created_at + interval '2 months' WHERE id = $1`, o.ID)
	if got := h.get(o.ID); got.ID != o.ID {
		t.Fatal(got)
	}
}

// Matching a provider event to its attempt looks each reference up in its own index, also for a
// connection that is newer than the table's statistics.
func TestAttemptsByReferencePlan(t *testing.T) {
	h := newHarness(t)
	var conns []string
	for i := range 5 {
		conns = append(conns, h.addConn(i, nil))
	}
	h.sql(`INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version, routing_decision_id,
			provider_reference, provider_payment_id, provider_order_id, amount, currency, status, reached_provider)
		SELECT 'att_' || n, 'pay_' || n, $1, $2, 1, ($3::text[])[n % 5 + 1], 'sandbox', '1', 'rd', 'ref_' || n, 'pid_' || n, 'oid_' || n, 1, 'INR', 'failed', 'yes'
		FROM generate_series(1, 20000) n`, h.s.TenantID, h.s.Environment, conns)
	h.sql(`ANALYZE payment_attempts`)
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		var plan []string
		if err := h.d.System(h.ctx, func(tx db.Tx) error {
			if _, err := tx.Exec(h.ctx, `SET LOCAL plan_cache_mode = `+mode+`;
				PREPARE `+mode+`(text, text, text, text, text) AS `+AttemptsByReference); err != nil {
				return err
			}
			rows, err := tx.Query(h.ctx, `EXPLAIN EXECUTE `+mode+`('conn_new', 'b', 'c', 'd', 'e')`)
			if err != nil {
				return err
			}
			plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		lookups := 0
		for _, l := range plan {
			if strings.Contains(l, "Index Cond:") && (strings.Contains(l, " AND ") || strings.Contains(l, "(id = ")) {
				lookups++
			}
		}
		if lookups != 4 {
			t.Errorf("%s: %d lookups by reference, want 4:\n%s", mode, lookups, strings.Join(plan, "\n"))
		}
	}
}
