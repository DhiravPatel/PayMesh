package webhooks

import (
	"context"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// dispatchBatch bounds the events fanned out per transaction.
const dispatchBatch = 500

// DispatchOnce fans one batch of undispatched outbox events out to the matching endpoints and
// returns the number of events processed.
//
// Events are claimed with FOR UPDATE SKIP LOCKED (REQ-WHO-002) and the deliveries are created
// and the events marked dispatched in that same transaction, so a crash either commits the
// whole fan-out or leaves the events claimable; no lease is needed. Endpoints that are
// active or paused receive deliveries (paused endpoints hold them until resumed); disabled
// endpoints receive none. An endpoint created after an event was dispatched does not get it
// (use redeliver).
func (s *Service) DispatchOnce(ctx context.Context) (int, error) {
	n := 0
	now := s.now()
	err := s.db.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, tenant_id, environment, type FROM outbox_events
			WHERE dispatched_at IS NULL ORDER BY created_at, id LIMIT $1 FOR UPDATE SKIP LOCKED`, dispatchBatch)
		if err != nil {
			return err
		}
		type ev struct{ id, tenant, env, typ string }
		var evs []ev
		tenants := map[string]bool{}
		for rows.Next() {
			var e ev
			if err := rows.Scan(&e.id, &e.tenant, &e.env, &e.typ); err != nil {
				rows.Close()
				return err
			}
			evs = append(evs, e)
			tenants[e.tenant] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(evs) == 0 {
			return nil
		}
		tenantList := make([]string, 0, len(tenants))
		for t := range tenants {
			tenantList = append(tenantList, t)
		}
		type ep struct {
			id, env  string
			events   []string
			disabled bool
		}
		byTenant := map[string][]ep{}
		// FOR KEY SHARE: an endpoint being deleted is waited for and then left out. Read without a
		// lock, its deliveries failed the whole batch, every tenant's, with a foreign key violation.
		// Status changes do not conflict with this lock.
		erows, err := tx.Query(ctx, `SELECT id, tenant_id, environment, events, status = 'disabled' FROM webhook_endpoints
			WHERE tenant_id = ANY($1) AND (status IN ('active','paused') OR status = 'disabled' AND updated_at > $2) FOR KEY SHARE`, tenantList, now.Add(-disabledKeep))
		if err != nil {
			return err
		}
		for erows.Next() {
			var e ep
			var tenant string
			if err := erows.Scan(&e.id, &tenant, &e.env, &e.events, &e.disabled); err != nil {
				erows.Close()
				return err
			}
			byTenant[tenant] = append(byTenant[tenant], e)
		}
		erows.Close()
		if err := erows.Err(); err != nil {
			return err
		}
		var dTenant, dEnv, dEndpoint, dEvent, evIDs []string
		var dDead []bool
		for _, e := range evs {
			evIDs = append(evIDs, e.id)
			for _, end := range byTenant[e.tenant] {
				if end.env == e.env && MatchEvent(end.events, e.typ) {
					dTenant, dEnv, dEndpoint, dEvent = append(dTenant, e.tenant), append(dEnv, e.env), append(dEndpoint, end.id), append(dEvent, e.id)
					dDead = append(dDead, end.disabled)
				}
			}
		}
		if len(dEvent) > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status, next_attempt_at, last_error, created_at)
				SELECT t, e, ep, ev, CASE WHEN dead THEN 'dead' ELSE 'pending' END, CASE WHEN NOT dead THEN $5::timestamptz END,
					CASE WHEN dead THEN 'endpoint disabled' END, $5 FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $6::boolean[]) AS u(t, e, ep, ev, dead)
				ON CONFLICT (endpoint_id, event_id) DO NOTHING`, dTenant, dEnv, dEndpoint, dEvent, now, dDead); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE outbox_events SET dispatched_at = $2, claimed_until = NULL WHERE id = ANY($1)`, evIDs, now); err != nil {
			return err
		}
		n = len(evs)
		return nil
	})
	return n, err
}

// runDispatchPump dispatches until the budget is spent, polling briefly when idle so new
// events go out within about half a second.
func (s *Service) runDispatchPump(ctx context.Context) error {
	deadline := time.Now().Add(s.pumpBudget)
	for time.Now().Before(deadline) && !s.stopping() {
		n, err := s.DispatchOnce(ctx)
		if err != nil {
			return err
		}
		if n == dispatchBatch {
			continue
		}
		if !s.pause(ctx, 500*time.Millisecond) {
			return nil
		}
	}
	return nil
}
