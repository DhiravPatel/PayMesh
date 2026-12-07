package webhooks

import (
	"context"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// PurgeResult counts rows deleted by one retention run.
type PurgeResult struct {
	Inbound    int64 `json:"inbound_webhooks"`
	Tombstones int64 `json:"inbound_webhook_tombstones"`
	Deliveries int64 `json:"webhook_deliveries"`
	Attempts   int64 `json:"webhook_delivery_attempts"`
	Events     int64 `json:"events"`
}

const purgeBatch = 5000

// tombstoneRetention is how long the dedupe key of a purged inbound webhook is kept. Several
// providers sign no delivery time (Razorpay, PayU, PhonePe, Adyen), so only the key stops a
// captured webhook from being stored and processed again. 400 days is well past every
// provider's redelivery horizon (days; Adyen retries for up to 30) and past the age at which
// an observation could still matter for a payment (refund windows, disputes); webhooks whose
// signed time is older are dropped on receipt (staleSignedTime). A tombstone is a few dozen
// bytes, against kilobytes for the encrypted payload it replaces.
const tombstoneRetention = 400 * 24 * time.Hour

// tombstoneHorizon is how long a dedupe key is remembered: at least tombstoneRetention, and
// never shorter than the inbound retention an operator configured (rows live that long anyway).
func (s *Service) tombstoneHorizon() time.Duration {
	return max(tombstoneRetention, s.cfg.InboundRetention)
}

// Purge applies the retention defaults of 15 §15.8: inbound provider payloads, webhook
// deliveries and delivery attempts, and events (30 days each by default). Events that were
// never dispatched are kept whatever their age, so a stalled dispatcher loses nothing.
//
// An inbound row past its retention is replaced by a tombstone holding only its dedupe key
// (inbound_webhook_tombstones), which store() treats as a duplicate; tombstones are deleted
// after tombstoneHorizon. Deletes run in small batches so no long transaction holds locks on
// hot tables.
func (s *Service) Purge(ctx context.Context) (PurgeResult, error) {
	var res PurgeResult
	now := s.now()
	deadline := time.Now().Add(5 * time.Minute)
	if s.cfg.InboundRetention >= 0 {
		if err := s.tombstoneInbound(ctx, now.Add(-s.cfg.InboundRetention), deadline, &res.Inbound); err != nil {
			return res, err
		}
	}
	type target struct {
		keep time.Duration
		q    string
		n    *int64
	}
	targets := []target{
		{s.tombstoneHorizon(), `DELETE FROM inbound_webhook_tombstones WHERE (connection_id, dedupe_key) IN (
			SELECT connection_id, dedupe_key FROM inbound_webhook_tombstones WHERE received_at < $1 LIMIT $2)`, &res.Tombstones},
		{s.cfg.DeliveryRetention, `DELETE FROM webhook_delivery_attempts WHERE id IN (
			SELECT id FROM webhook_delivery_attempts WHERE created_at < $1 LIMIT $2)`, &res.Attempts},
		{s.cfg.DeliveryRetention, `DELETE FROM webhook_deliveries WHERE id IN (
			SELECT id FROM webhook_deliveries WHERE created_at < $1 LIMIT $2)`, &res.Deliveries},
		{s.cfg.EventRetention, `DELETE FROM outbox_events WHERE id IN (
			SELECT id FROM outbox_events WHERE created_at < $1 AND dispatched_at IS NOT NULL LIMIT $2)`, &res.Events},
	}
	for _, t := range targets {
		if t.keep < 0 {
			continue
		}
		cutoff := now.Add(-t.keep)
		for time.Now().Before(deadline) {
			var n int64
			err := s.db.System(ctx, func(tx db.Tx) error {
				tag, err := tx.Exec(ctx, t.q, cutoff, purgeBatch)
				n = tag.RowsAffected()
				return err
			})
			if err != nil {
				return res, err
			}
			*t.n += n
			if n < purgeBatch {
				break
			}
		}
	}
	if res != (PurgeResult{}) {
		s.log.Info("webhook retention purge", "inbound", res.Inbound, "tombstones", res.Tombstones,
			"deliveries", res.Deliveries, "attempts", res.Attempts, "events", res.Events)
	}
	return res, nil
}

// tombstoneInbound replaces inbound rows received before cutoff by tombstones, in batches.
// Each batch commits its tombstones before it deletes the rows: a replay stored concurrently
// then always meets either the row (unique key) or the tombstone (store), never neither.
func (s *Service) tombstoneInbound(ctx context.Context, cutoff, deadline time.Time, total *int64) error {
	for time.Now().Before(deadline) {
		var batch []int64
		err := s.db.System(ctx, func(tx db.Tx) error {
			rows, err := tx.Query(ctx, `SELECT id FROM inbound_webhooks WHERE received_at < $1 ORDER BY received_at LIMIT $2`,
				cutoff, purgeBatch)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				batch = append(batch, id)
			}
			rows.Close()
			if err := rows.Err(); err != nil || len(batch) == 0 {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO inbound_webhook_tombstones (connection_id, dedupe_key, tenant_id, environment, received_at)
				SELECT connection_id, dedupe_key, tenant_id, environment, received_at FROM inbound_webhooks WHERE id = ANY($1)
				ON CONFLICT (connection_id, dedupe_key) DO NOTHING`, batch)
			return err
		})
		if err != nil || len(batch) == 0 {
			return err
		}
		var n int64
		err = s.db.System(ctx, func(tx db.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM inbound_webhooks WHERE id = ANY($1)`, batch)
			n = tag.RowsAffected()
			return err
		})
		if err != nil {
			return err
		}
		*total += n
		if len(batch) < purgeBatch {
			return nil
		}
	}
	return nil
}
