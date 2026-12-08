// Package healthsync shares circuit-breaker state between replicas through the
// connection_health table (02 §2.3.5): every replica publishes its local snapshot and merges the
// rows written by the others every 10 s. Breakers stay an optimisation, not a correctness
// mechanism (06 §6.7), so divergence between two syncs is acceptable.
//
// Rules:
//   - The override column belongs to operators (connections module); a sync never writes it,
//     and the merged view always adopts it.
//   - A replica's closed state never overwrites another replica's breaker that is still open;
//     the opener's row stands until its open period ends.
//   - Only (connection, method) pairs with recent traffic or a non-closed state are published,
//     so idle replicas do not churn the table.
package healthsync

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/connections"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Syncer publishes and merges breaker snapshots.
type Syncer struct {
	DB      *db.DB
	Monitor *health.Monitor
	// Replica identifies this process in connection_health.updated_by.
	Replica string
	// Interval between syncs (default 10 s).
	Interval time.Duration
	// Freshness bounds which remote rows are merged (default 5 min).
	Freshness time.Duration
	Log       *slog.Logger
	// Changed, when set, is told inside the publishing transaction that a breaker opened,
	// degraded or closed (connections.Service.HealthChanged emits connection.health_changed).
	Changed func(ctx context.Context, tx db.Tx, sc db.Scope, connectionID string, c connections.HealthChange) error
}

// Run syncs until ctx ends.
func (s *Syncer) Run(ctx context.Context) {
	every := s.Interval
	if every <= 0 {
		every = 10 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.Once(ctx); err != nil && ctx.Err() == nil {
			s.Log.Warn("health snapshot sync failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once publishes the local snapshot, then merges the shared one. Rows this replica wrote are
// merged too: they carry operator overrides (and their removal) like any other row, and a
// replica's own open state never re-opens its breaker (Merge only adopts newer opens).
func (s *Syncer) Once(ctx context.Context) error {
	if err := s.publish(ctx); err != nil {
		return err
	}
	return s.merge(ctx)
}

func (s *Syncer) publish(ctx context.Context) error {
	now := time.Now()
	var rows []health.State
	for _, st := range s.Monitor.States() {
		recent := st.LastTraffic != nil && now.Sub(*st.LastTraffic) < 10*time.Minute
		if st.State == routing.HealthClosed && !recent {
			continue
		}
		rows = append(rows, st)
	}
	if len(rows) == 0 {
		return nil
	}
	return s.DB.System(ctx, func(tx db.Tx) error {
		for _, st := range rows {
			state := st.State
			// Overrides are reflected by the override column; publish the underlying state.
			if state == routing.HealthForcedOpen || state == routing.HealthForcedClosed {
				state = routing.HealthClosed
				if st.OpenUntil != nil {
					state = routing.HealthOpen
				}
			}
			forced := st.Override != ""
			st.Transitions = nil // history stays local; the table holds the current state
			st.Override = ""
			stats, err := json.Marshal(st)
			if err != nil {
				return err
			}
			var openedAt *time.Time
			if state == routing.HealthOpen {
				t := st.Since
				openedAt = &t
			}
			// The connection may have been deleted since it was observed: the INSERT ... SELECT
			// then inserts nothing.
			_, err = tx.Exec(ctx, `INSERT INTO connection_health
					(connection_id, tenant_id, environment, method, breaker_state, opened_at, open_count, window_stats, updated_by, updated_at)
				SELECT c.id, c.tenant_id, c.environment, $2, $3, $4, CASE WHEN $3 = 'open' THEN 1 ELSE 0 END, $5, $6, now()
				FROM provider_connections c WHERE c.id = $1
				ON CONFLICT (connection_id, method) DO UPDATE SET
					breaker_state = EXCLUDED.breaker_state,
					opened_at = CASE WHEN EXCLUDED.breaker_state = 'open' THEN EXCLUDED.opened_at ELSE connection_health.opened_at END,
					open_count = connection_health.open_count +
						CASE WHEN EXCLUDED.breaker_state = 'open' AND connection_health.breaker_state <> 'open' THEN 1 ELSE 0 END,
					window_stats = EXCLUDED.window_stats,
					updated_by = EXCLUDED.updated_by,
					updated_at = now()
				WHERE NOT (connection_health.breaker_state = 'open'
					AND EXCLUDED.breaker_state <> 'open'
					AND connection_health.updated_by IS DISTINCT FROM EXCLUDED.updated_by
					AND (connection_health.window_stats->>'open_until')::timestamptz > now())`,
				st.ConnectionID, string(st.Method), state, openedAt, stats, s.Replica)
			if err != nil {
				return err
			}
			if s.Changed != nil && !forced {
				if err := s.announce(ctx, tx, st, state); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// staleNotice is how long a replica that reported a problem may stay silent before another one
// may report the recovery.
const staleNotice = time.Minute

var severity = map[string]int{routing.HealthClosed: 0, routing.HealthDegraded: 1, routing.HealthOpen: 2}

// announce tells Changed about a new breaker state. Half-open is not announced: it is part of
// recovering from open. Every replica may report a worse state, but a better one only comes from
// the replica that reported the problem, or from any once that one is silent: replicas see
// different traffic, and their states would otherwise alternate.
func (s *Syncer) announce(ctx context.Context, tx db.Tx, st health.State, state string) error {
	sev, ok := severity[state]
	if !ok && state != routing.HealthHalfOpen {
		return nil
	}
	var sc db.Scope
	var told, by string
	var age float64
	err := tx.QueryRow(ctx, `SELECT tenant_id, environment, notified_state, coalesce(notified_by,''),
			extract(epoch FROM now() - coalesce(notified_at, 'epoch'))::float8
		FROM connection_health WHERE connection_id=$1 AND method=$2 FOR UPDATE`, st.ConnectionID, string(st.Method)).
		Scan(&sc.TenantID, &sc.Environment, &told, &by, &age)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return nil // the connection was deleted
	}
	if err != nil {
		return err
	}
	mine := by == s.Replica
	if !ok || state == told || (sev < severity[told] && !mine && age < staleNotice.Seconds()) {
		if mine && told != routing.HealthClosed {
			_, err = tx.Exec(ctx, `UPDATE connection_health SET notified_at=now() WHERE connection_id=$1 AND method=$2 AND tenant_id=$3`,
				st.ConnectionID, string(st.Method), sc.TenantID)
		}
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE connection_health SET notified_state=$4, notified_by=$5, notified_at=now()
		WHERE connection_id=$1 AND method=$2 AND tenant_id=$3`, st.ConnectionID, string(st.Method), sc.TenantID, state, s.Replica); err != nil {
		return err
	}
	return s.Changed(ctx, tx, sc, st.ConnectionID, connections.HealthChange{Method: st.Method, State: state, PreviousState: told, Since: stamp.At(st.Since)})
}

func (s *Syncer) merge(ctx context.Context) error {
	fresh := s.Freshness
	if fresh <= 0 {
		fresh = 5 * time.Minute
	}
	var remote []health.State
	err := s.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT connection_id, method, breaker_state, coalesce(override, ''), window_stats
			FROM connection_health
			WHERE override IS NOT NULL OR updated_at > now() - make_interval(secs => $1)`, fresh.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, method, state, override string
			var stats []byte
			if err := rows.Scan(&id, &method, &state, &override, &stats); err != nil {
				return err
			}
			var st health.State
			if len(stats) > 0 {
				_ = json.Unmarshal(stats, &st) // a malformed snapshot only loses its statistics
			}
			st.ConnectionID, st.State, st.Override = id, state, override
			st.Method = sdk.MethodType(method)
			remote = append(remote, st)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if len(remote) > 0 {
		s.Monitor.Merge(remote)
	}
	return nil
}
