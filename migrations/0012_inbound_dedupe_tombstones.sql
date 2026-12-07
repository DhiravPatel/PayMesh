-- Inbound webhook dedupe tombstones and the purge of unpaid closed checkout sessions. Forward-only.
--
-- The webhook retention purge (internal/webhooks Purge, PAYMESH_INBOUND_PAYLOAD_RETENTION,
-- 30 days by default) deleted whole inbound_webhooks rows, dedupe key included. Several
-- providers sign no delivery time (Razorpay, PayU, PhonePe, Adyen), so a captured webhook was
-- accepted, stored and processed again once its row was gone. The purge now copies the key
-- here and then deletes the row (payload and metadata); storing a new webhook treats a key
-- found here as a duplicate. Tombstones expire after 400 days (or the inbound retention when
-- an operator sets a longer one); webhooks whose signed event time is older than that are
-- acknowledged and dropped (07 §7.1.2).
--
--   connection_id, dedupe_key  the inbound_webhooks unique key (one tombstone per key).
--   received_at                when the original webhook was received (drives the expiry).
CREATE TABLE inbound_webhook_tombstones (
  connection_id text NOT NULL,
  dedupe_key    text NOT NULL,
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  received_at   timestamptz NOT NULL,
  PRIMARY KEY (connection_id, dedupe_key)
);
CREATE INDEX inbound_webhook_tombstones_received_idx ON inbound_webhook_tombstones (received_at);
SELECT pm_enable_rls('inbound_webhook_tombstones', true);

-- Expired or cancelled checkout sessions that never had a payment are purged after 30 days
-- (internal/retention, task checkout_sessions); payment links could open them without limit.
CREATE INDEX checkout_sessions_unpaid_closed_idx ON checkout_sessions (expires_at)
  WHERE status IN ('expired', 'cancelled') AND payment_id IS NULL;
