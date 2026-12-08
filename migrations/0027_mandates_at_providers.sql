-- Mandates at real providers. Forward-only.

ALTER TABLE mandates
  ADD COLUMN provider_customer_id text,                          -- the provider's customer record (Razorpay, Stripe)
  ADD COLUMN paused_by_merchant   boolean NOT NULL DEFAULT false, -- paused in PayMesh; otherwise the customer or bank paused it
  ADD COLUMN revoke_requested_at  timestamptz;                   -- the provider accepted a revocation and confirms it later

UPDATE mandates SET paused_by_merchant = true WHERE status = 'paused';
-- Active mandates are checked once a day from now on.
UPDATE mandates SET next_status_check_at = now() + interval '1 day' * random(), status_check_count = 0 WHERE status IN ('active','paused');

CREATE INDEX mandates_daily_check ON mandates (next_status_check_at) WHERE status IN ('active','paused');
