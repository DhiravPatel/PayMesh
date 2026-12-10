-- Forward-only.

-- Monthly recurring revenue (internal/subscriptions/mrr.go). A subscription counts from its first
-- billed period while it is active or past due, at its price after the coupon discount of its next
-- payment, normalised to a month. Every change is a movement; MRR at any moment is their sum.
ALTER TABLE subscriptions ADD COLUMN mrr bigint NOT NULL DEFAULT 0 CHECK (mrr >= 0);

CREATE TABLE subscription_mrr_movements (
  id               text PRIMARY KEY,                -- mrrm_...
  tenant_id        text NOT NULL REFERENCES tenants(id),
  environment      text NOT NULL CHECK (environment IN ('test','live')),
  subscription_id  text NOT NULL REFERENCES subscriptions(id),
  customer_id      text NOT NULL,
  plan_id          text NOT NULL,
  currency         char(3) NOT NULL,
  kind             text NOT NULL CHECK (kind IN ('new','expansion','contraction','churn','reactivation')),
  mrr_delta        bigint NOT NULL CHECK (mrr_delta <> 0),
  mrr_after        bigint NOT NULL CHECK (mrr_after >= 0),
  subscriber_delta smallint NOT NULL CHECK (subscriber_delta BETWEEN -1 AND 1),
  status           text NOT NULL,                   -- the subscription's status after the change
  occurred_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX subscription_mrr_movements_time ON subscription_mrr_movements (tenant_id, environment, currency, occurred_at, id);
CREATE INDEX subscription_mrr_movements_sub ON subscription_mrr_movements (subscription_id, occurred_at);
-- Subscriptions that keep an MRR their status does not count: saved by a replica of the previous version
-- during a rolling upgrade. The billing sweep saves them (repairMRR); normally there are none.
CREATE INDEX subscriptions_mrr_stale ON subscriptions (id) WHERE mrr > 0 AND status NOT IN ('active','past_due');
SELECT pm_enable_rls('subscription_mrr_movements', true);

-- Subscriptions that count now. Their history before this migration is not known: each starts with
-- one "new" movement at its first charge (or its creation), at today's price.
WITH counted AS (
  SELECT s.id, s.tenant_id, s.environment, s.customer_id, s.plan_id, s.currency, s.status, s.frequency,
    s.amount - CASE WHEN c.id IS NULL OR (s.coupon_periods_left IS NOT NULL AND s.coupon_periods_left <= 0) THEN 0
      WHEN c.amount_off IS NOT NULL THEN least(c.amount_off, s.amount)
      ELSE (s.amount * c.percent_off * 2 + 10000) / 20000 END AS price,
    coalesce((SELECT min(ch.created_at) FROM subscription_charges ch WHERE ch.subscription_id = s.id), s.created_at) AS since
  FROM subscriptions s LEFT JOIN coupons c ON c.id = s.coupon_id
  WHERE s.status IN ('active','past_due') AND s.cycles > 0
), priced AS (
  SELECT *, CASE frequency
      WHEN 'weekly' THEN (price * 13 * 2 + 3) / 6
      WHEN 'quarterly' THEN (price * 2 + 3) / 6
      WHEN 'half_yearly' THEN (price * 2 + 6) / 12
      WHEN 'yearly' THEN (price * 2 + 12) / 24
      ELSE price END AS mrr
  FROM counted
), updated AS (
  UPDATE subscriptions s SET mrr = p.mrr FROM priced p WHERE s.id = p.id AND p.mrr > 0 RETURNING s.id
)
INSERT INTO subscription_mrr_movements (id, tenant_id, environment, subscription_id, customer_id, plan_id, currency, kind,
  mrr_delta, mrr_after, subscriber_delta, status, occurred_at)
SELECT 'mrrm_' || upper(substr(md5('mrr:' || p.id), 1, 26)), p.tenant_id, p.environment, p.id, p.customer_id, p.plan_id, p.currency,
  'new', p.mrr, p.mrr, 1, p.status, p.since
FROM priced p WHERE p.mrr > 0;
