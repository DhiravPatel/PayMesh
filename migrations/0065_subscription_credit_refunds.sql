-- Forward-only.

-- The credit an ended subscription still had (a negative pending_amount), paid back to the customer by
-- refunds of its payments (internal/subscriptions/credit.go). A refund that fails, is cancelled or is
-- reversed stops counting, so that part of the credit can be refunded again.
CREATE TABLE subscription_credit_refunds (
  refund_id       text PRIMARY KEY REFERENCES refunds(id),
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  subscription_id text NOT NULL REFERENCES subscriptions(id),
  amount          bigint NOT NULL CHECK (amount > 0),
  created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX subscription_credit_refunds_sub ON subscription_credit_refunds (tenant_id, subscription_id);
SELECT pm_enable_rls('subscription_credit_refunds', true);

-- The frequency the running period was billed at. After a change of frequency (which starts the new
-- schedule at the next billing date) it differs from frequency until the next period, and a prorated
-- change, which prices the rest of the running period, waits until then.
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS period_frequency text;
