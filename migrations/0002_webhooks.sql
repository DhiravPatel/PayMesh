-- Webhook engine (spec 07). Forward-only. No new tenant tables, so no new RLS policies:
-- inbound_webhooks, outbox_events, webhook_endpoints, webhook_deliveries and
-- webhook_delivery_attempts already have pm_enable_rls from 0001.

-- Inbound webhooks whose observations never matched a PayMesh object after the bounded
-- retries (the object was created outside PayMesh, or belongs to nothing) end as 'unmatched':
-- distinct from 'failed' (parse errors) so /health/details and alerting can tell them apart.
ALTER TABLE inbound_webhooks DROP CONSTRAINT IF EXISTS inbound_webhooks_status_check;
ALTER TABLE inbound_webhooks ADD CONSTRAINT inbound_webhooks_status_check
  CHECK (status IN ('received','processed','ignored','failed','unmatched'));

-- Delivery claim: due rows are 'pending' (never attempted / manually requeued) or 'failed'
-- with a retry scheduled. 0001 indexes only 'pending'.
CREATE INDEX webhook_deliveries_due ON webhook_deliveries (next_attempt_at, id)
  WHERE status IN ('pending','failed');

-- In-flight deliveries (claimed_until is cleared when an attempt finishes), used for the
-- per-endpoint concurrency cap and best-effort per-object ordering. Stays tiny.
CREATE INDEX webhook_deliveries_inflight ON webhook_deliveries (endpoint_id)
  WHERE claimed_until IS NOT NULL;

-- Dead-letter queue lookups (/health/details, dashboard DLQ view).
CREATE INDEX webhook_deliveries_dead ON webhook_deliveries (tenant_id, environment, last_attempt_at DESC)
  WHERE status = 'dead';

-- Retention purges (15 §15.8): events and delivery attempts are kept 30 days by default.
CREATE INDEX outbox_events_created_at ON outbox_events (created_at);
CREATE INDEX webhook_delivery_attempts_created_at ON webhook_delivery_attempts (created_at);
CREATE INDEX webhook_deliveries_created_at ON webhook_deliveries (created_at);
