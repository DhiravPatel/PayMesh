package webhooks

import (
	"context"
	"time"

	"github.com/paymesh/paymesh/internal/db"
)

// Stats is the webhook section of /health/details and the source of the webhook metrics
// (14 §14.3: paymesh_outbox_lag_seconds, paymesh_webhook_dlq_size,
// paymesh_inbound_webhooks_total, paymesh_webhook_deliveries_total).
type Stats struct {
	// Inbound provider webhooks.
	InboundPending          int64   `json:"inbound_pending"`
	InboundOldestPendingAge float64 `json:"inbound_oldest_pending_age_seconds"`
	InboundFailed           int64   `json:"inbound_failed"`
	InboundUnmatched        int64   `json:"inbound_unmatched"`
	// Counters since process start.
	InboundAccepted          int64            `json:"inbound_accepted_total"`
	InboundDuplicates        int64            `json:"inbound_duplicates_total"`
	InboundInvalidSignatures map[string]int64 `json:"inbound_invalid_signature_total"` // by provider

	// Outbound.
	OutboxUndispatched int64   `json:"outbox_undispatched"`
	OutboxLagSeconds   float64 `json:"outbox_lag_seconds"`
	DeliveriesPending  int64   `json:"deliveries_pending"`
	DeliveriesFailing  int64   `json:"deliveries_failing"` // failed with a retry scheduled
	DeadLetter         int64   `json:"deliveries_dead"`    // DLQ
	EndpointsDisabled  int64   `json:"endpoints_disabled"`
	DeliveriesOK       int64   `json:"deliveries_succeeded_total"`
	DeliveriesFailed   int64   `json:"deliveries_failed_attempts_total"`
}

// Stats returns cross-tenant webhook health (system view; RLS bypassed for counting only).
func (s *Service) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	now := s.now()
	err := s.db.System(ctx, func(tx db.Tx) error {
		var oldest *time.Time
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'received'), min(received_at) FILTER (WHERE status = 'received'),
			count(*) FILTER (WHERE status = 'failed') FROM inbound_webhooks WHERE status IN ('received','failed')`).
			Scan(&st.InboundPending, &oldest, &st.InboundFailed); err != nil {
			return err
		}
		if oldest != nil {
			st.InboundOldestPendingAge = max(now.Sub(*oldest).Seconds(), 0)
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM inbound_webhooks WHERE status = 'unmatched'`).Scan(&st.InboundUnmatched); err != nil {
			return err
		}
		var oldestEvent *time.Time
		if err := tx.QueryRow(ctx, `SELECT count(*), min(created_at) FROM outbox_events WHERE dispatched_at IS NULL`).
			Scan(&st.OutboxUndispatched, &oldestEvent); err != nil {
			return err
		}
		if oldestEvent != nil {
			st.OutboxLagSeconds = max(now.Sub(*oldestEvent).Seconds(), 0)
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'pending'), count(*) FILTER (WHERE status = 'failed' AND next_attempt_at IS NOT NULL)
			FROM webhook_deliveries WHERE status IN ('pending','failed')`).Scan(&st.DeliveriesPending, &st.DeliveriesFailing); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE status = 'dead'`).Scan(&st.DeadLetter); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM webhook_endpoints WHERE status = 'disabled'`).Scan(&st.EndpointsDisabled)
	})
	if err != nil {
		return st, err
	}
	st.InboundAccepted, st.InboundDuplicates = s.inboundOK.Load(), s.inboundDup.Load()
	st.DeliveriesOK, st.DeliveriesFailed = s.deliveriesOK.Load(), s.deliveriesFail.Load()
	s.statsMu.Lock()
	st.InboundInvalidSignatures = make(map[string]int64, len(s.invalidSigs))
	for k, v := range s.invalidSigs {
		st.InboundInvalidSignatures[k] = v
	}
	s.statsMu.Unlock()
	return st, nil
}

// TenantHealth is the dashboard home's webhook_health block (IMPLEMENTATION_NOTES §6
// overview): deliveries waiting, deliveries whose latest attempt failed in the last 24 h,
// and the dead-letter queue size.
type TenantHealth struct {
	Pending   int64 `json:"pending"`
	Failed24h int64 `json:"failed_24h"`
	DLQ       int64 `json:"dlq"`
}

// Health returns TenantHealth for one tenant scope.
func (s *Service) Health(ctx context.Context, sc db.Scope) (TenantHealth, error) {
	var h TenantHealth
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'failed' AND last_attempt_at >= $3),
			count(*) FILTER (WHERE status = 'dead')
			FROM webhook_deliveries WHERE tenant_id = $1 AND environment = $2 AND status IN ('pending','failed','dead')`,
			sc.TenantID, sc.Environment, s.now().Add(-24*time.Hour)).Scan(&h.Pending, &h.Failed24h, &h.DLQ)
	})
	return h, err
}
