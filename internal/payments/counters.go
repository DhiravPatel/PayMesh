package payments

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/routing"
)

// counterSlots is the number of rows one connection's daily counter is spread over. A payment
// keeps its row locked until its transaction commits; with a single row the payments of a
// connection would run one at a time.
const counterSlots = 64

// counterDay is the day a routing counter belongs to.
func counterDay(t time.Time) string { return t.Format("2006-01-02") }

// countAttempt adds one attempt to the connection's counter of the day. A transaction must not
// call it twice: two transactions could then wait for each other's slots.
func countAttempt(ctx context.Context, tx db.Tx, s db.Scope, connectionID string, now time.Time, amount int64) error {
	return db.Later(ctx, tx, `INSERT INTO routing_counter_shards AS c (tenant_id, environment, day, connection_id, slot, count, amount)
		VALUES ($1,$2,$3,$4,$5,1,$6)
		ON CONFLICT (tenant_id, environment, day, connection_id, slot) DO UPDATE SET count = c.count + 1, amount = c.amount + EXCLUDED.amount`,
		s.TenantID, s.Environment, counterDay(now), connectionID, rand.IntN(counterSlots), amount) // #nosec G404 -- spreads load, no secret
}

// RoutingCounters returns the day's attempt count and amount per connection, which daily caps
// compare with. It also counts what replicas of earlier versions wrote to routing_counters.
func RoutingCounters(ctx context.Context, tx db.Tx, s db.Scope, now time.Time) (map[string]routing.Counter, error) {
	rows, err := tx.Query(ctx, `SELECT connection_id, sum(count)::bigint, sum(amount)::bigint FROM (
			SELECT connection_id, count, amount FROM routing_counter_shards WHERE tenant_id=$1 AND environment=$2 AND day=$3
			UNION ALL
			SELECT connection_id, count, amount FROM routing_counters WHERE tenant_id=$1 AND environment=$2 AND day=$3
		) c GROUP BY connection_id`, s.TenantID, s.Environment, counterDay(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]routing.Counter{}
	for rows.Next() {
		var id string
		var c routing.Counter
		if err := rows.Scan(&id, &c.Count, &c.Amount); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rows.Err()
}
