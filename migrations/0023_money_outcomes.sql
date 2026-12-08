-- Money outcomes the provider reports after a payment is final (adapter contract 2.3). Forward-only.

-- The provider took back a capture it had accepted: the money did not arrive. NULL again once a
-- later capture succeeds.
ALTER TABLE payments ADD COLUMN IF NOT EXISTS capture_failed_at timestamptz;
-- Further provider payments that took the money for the same attempt (one order paid twice).
ALTER TABLE payment_attempts ADD COLUMN IF NOT EXISTS duplicate_provider_payment_ids text[] NOT NULL DEFAULT '{}';
-- The duplicate provider payment a refund returns. NULL: the payment itself.
ALTER TABLE refunds ADD COLUMN IF NOT EXISTS provider_payment_id text;
