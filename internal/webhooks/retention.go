package webhooks

import (
	"context"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// PurgeResult counts rows deleted by one retention run.
type PurgeResult struct {
	Inbound    int64 `json:"inbound_webhooks"`
	Deliveries int64 `json:"webhook_deliveries"`
	Attempts   int64 `json:"webhook_delivery_attempts"`
	Events     int64 `json:"events"`
}

const purgeBatch = 5000

// Purge applies the retention defaults of 15 §15.8: inbound provider payloads (the whole
// row: the payload is the only reason to keep it, and providers stop retrying long before),
// webhook deliveries and delivery attempts, and events (30 days each by default). Events that
// were never dispatched are kept whatever their age, so a stalled dispatcher loses nothing.
// Deletes run in small batches so no long transaction holds locks on hot tables.
func (s *Service) Purge(ctx context.Context) (PurgeResult, error) {
	var res PurgeResult
	now := s.now()
	deadline := time.Now().Add(5 * time.Minute)
	type target struct {
		keep time.Duration
		q    string
		n    *int64
	}
	targets := []target{
		{s.cfg.InboundRetention, `DELETE FROM inbound_webhooks WHERE id IN (
			SELECT id FROM inbound_webhooks WHERE received_at < $1 LIMIT $2)`, &res.Inbound},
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
		s.log.Info("webhook retention purge", "inbound", res.Inbound, "deliveries", res.Deliveries, "attempts", res.Attempts, "events", res.Events)
	}
	return res, nil
}
