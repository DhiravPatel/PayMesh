-- Forward-only.

-- Discounts on subscriptions (internal/subscriptions/coupons.go). The terms never change once created:
-- subscriptions were sold with them.
CREATE TABLE coupons (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  code            text,                         -- what a customer types; unique, in capitals
  name            text NOT NULL,
  percent_off     int CHECK (percent_off BETWEEN 1 AND 10000), -- basis points
  amount_off      bigint CHECK (amount_off > 0),
  currency        char(3),
  duration        text NOT NULL CHECK (duration IN ('once','repeating','forever')),
  duration_periods int CHECK (duration_periods > 0),
  max_redemptions int CHECK (max_redemptions > 0),
  redeem_by       timestamptz,
  times_redeemed  int NOT NULL DEFAULT 0,
  active          boolean NOT NULL DEFAULT true,
  metadata        jsonb NOT NULL DEFAULT '{}',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  CHECK ((percent_off IS NULL) <> (amount_off IS NULL)),
  CHECK ((amount_off IS NULL) = (currency IS NULL)),
  CHECK ((duration = 'repeating') = (duration_periods IS NOT NULL)),
  CHECK (max_redemptions IS NULL OR times_redeemed <= max_redemptions)
);
CREATE UNIQUE INDEX coupons_code ON coupons (tenant_id, environment, code) WHERE code IS NOT NULL;
CREATE INDEX coupons_list ON coupons (tenant_id, environment, created_at DESC, id DESC);
CREATE TRIGGER trg_coupons_touch BEFORE UPDATE ON coupons FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('coupons', true);

-- The coupon of a subscription, and how many more payments it reduces (NULL: all).
ALTER TABLE subscriptions ADD COLUMN coupon_id text REFERENCES coupons(id), ADD COLUMN coupon_periods_left int;

-- The price the running period is paid at, for subscriptions billed before 0036: a prorated change credits it.
UPDATE subscriptions s SET period_amount = coalesce((c.lines->0->>'amount')::bigint, c.amount), period_plan = p.name
  FROM subscription_charges c JOIN plans p ON p.id = c.plan_id
  WHERE c.subscription_id = s.id AND c.tenant_id = s.tenant_id AND c.cycle = s.cycles AND s.cycles > 0 AND s.period_amount IS NULL;

-- Invoices look up the charge a payment paid.
CREATE INDEX subscription_charges_payment ON subscription_charges (tenant_id, payment_id) WHERE payment_id IS NOT NULL;
