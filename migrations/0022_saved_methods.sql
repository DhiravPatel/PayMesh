-- Saved payment methods with real providers (adapter contract 2.2). Forward-only.

-- The customer record at the provider that holds the saved method (for example a Stripe
-- customer). Later payments with the method name it.
ALTER TABLE payment_method_tokens ADD COLUMN IF NOT EXISTS provider_customer_id text;
-- When the provider confirmed that the method is removed there.
ALTER TABLE payment_method_tokens ADD COLUMN IF NOT EXISTS provider_removed_at timestamptz;
-- The provider's token is deleted here once the method is detached.
ALTER TABLE payment_method_tokens ALTER COLUMN provider_token_enc DROP NOT NULL;
ALTER TABLE payment_method_tokens ADD CONSTRAINT payment_method_tokens_active_token
  CHECK (status <> 'active' OR provider_token_enc IS NOT NULL);

-- Methods detached before this version keep their token until the provider was told: queue that.
INSERT INTO jobs (kind, tenant_id, environment, payload, run_at, unique_key)
SELECT 'payment_method.remove', tenant_id, environment, jsonb_build_object('payment_method_id', id), now(), 'payment_method.remove:' || id
FROM payment_method_tokens WHERE status = 'detached'
ON CONFLICT DO NOTHING;
