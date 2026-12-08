-- Indexes for queries that slowed down with the size of the installation. Forward-only.
--
-- Building an index blocks writes to its table until this migration commits. Busy installations
-- can build these beforehand without blocking (docs/guides/upgrading.md); IF NOT EXISTS then
-- skips them.

-- Outgoing webhooks are claimed per endpoint, so that the backlog of one merchant does not delay
-- the others.
CREATE INDEX IF NOT EXISTS webhook_deliveries_endpoint_due ON webhook_deliveries (endpoint_id, next_attempt_at, id)
  WHERE status IN ('pending', 'failed');
-- The counts of undelivered webhooks on the dashboard's home page.
CREATE INDEX IF NOT EXISTS webhook_deliveries_open ON webhook_deliveries (tenant_id, environment, status) WHERE status <> 'succeeded';
-- Payment search by the bank's reference numbers.
CREATE INDEX IF NOT EXISTS payment_attempts_utr ON payment_attempts (tenant_id, utr) WHERE utr IS NOT NULL;
CREATE INDEX IF NOT EXISTS payment_attempts_rrn ON payment_attempts (tenant_id, rrn) WHERE rrn IS NOT NULL;
CREATE INDEX IF NOT EXISTS payment_attempts_arn ON payment_attempts (tenant_id, arn) WHERE arn IS NOT NULL;
-- The list of routing decisions.
CREATE INDEX IF NOT EXISTS routing_decisions_list ON routing_decisions (tenant_id, environment, created_at DESC, id DESC);
