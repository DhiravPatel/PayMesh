-- Forward-only.

-- Split plans: transfers made automatically once a payment is captured. A checkout session or payment
-- link keeps the plan it passes on to its payments; each payment's plan is carried out once.
ALTER TABLE checkout_sessions ADD COLUMN IF NOT EXISTS transfer_plan jsonb;
ALTER TABLE payment_links ADD COLUMN IF NOT EXISTS transfer_plan jsonb;

CREATE TABLE payment_transfer_plans (
  payment_id      text PRIMARY KEY,
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  items           jsonb NOT NULL,
  -- pending: waiting for the capture; done: its transfers were made; failed: they could not be (why in
  -- failure_message); skipped: the payment was not captured.
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','done','failed','skipped')),
  failure_message text,
  transfer_ids    text[],
  check_at        timestamptz,
  version         int NOT NULL DEFAULT 1,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX payment_transfer_plans_check ON payment_transfer_plans (check_at) WHERE status = 'pending';
CREATE TRIGGER trg_payment_transfer_plans_touch BEFORE UPDATE ON payment_transfer_plans FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('payment_transfer_plans', true);
