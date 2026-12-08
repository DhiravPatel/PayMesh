-- Subscriptions: plans, billed on a schedule through mandates. Forward-only.

CREATE TABLE plans (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL REFERENCES tenants(id),
  environment text NOT NULL CHECK (environment IN ('test','live')),
  name        text NOT NULL,
  description text,
  amount      bigint NOT NULL CHECK (amount > 0),
  currency    char(3) NOT NULL,
  frequency   text NOT NULL CHECK (frequency IN ('weekly','monthly','quarterly','half_yearly','yearly')),
  trial_days  int NOT NULL DEFAULT 0 CHECK (trial_days >= 0),
  active      boolean NOT NULL DEFAULT true,
  metadata    jsonb NOT NULL DEFAULT '{}',
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX plans_list ON plans (tenant_id, environment, created_at DESC, id DESC);
CREATE TRIGGER trg_plans_touch BEFORE UPDATE ON plans FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('plans', true);

CREATE TABLE subscriptions (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  customer_id  text NOT NULL,
  plan_id      text NOT NULL REFERENCES plans(id),
  mandate_id   text NOT NULL,
  owns_mandate boolean NOT NULL,               -- created with the subscription, revoked with it
  bank_cycles  boolean NOT NULL DEFAULT false, -- UPI: one debit per calendar week or month
  status       text NOT NULL CHECK (status IN ('incomplete','active','past_due','unpaid','paused','cancelled','completed')),
  amount       bigint NOT NULL CHECK (amount > 0),
  currency     char(3) NOT NULL,
  frequency    text NOT NULL,
  timezone     text NOT NULL,
  start_at     timestamptz,                    -- requested first billing date
  trial_days   int NOT NULL DEFAULT 0,
  anchor_at    timestamptz,                    -- start of period 0, set when the mandate is approved
  next_period  int NOT NULL DEFAULT 0,         -- the period billed next
  next_billing_at timestamptz,
  current_period_start timestamptz,
  current_period_end   timestamptz,
  total_cycles int CHECK (total_cycles > 0),
  cycles       int NOT NULL DEFAULT 0,         -- charges created
  cancel_at_period_end boolean NOT NULL DEFAULT false,
  cancelled_at timestamptz,
  cancellation_reason text,
  pause_reason text CHECK (pause_reason IN ('merchant','mandate')),
  notify_customer boolean NOT NULL DEFAULT false,
  emailed_at   timestamptz,
  next_run_at  timestamptz,                    -- when the billing job looks at it next
  metadata     jsonb NOT NULL DEFAULT '{}',
  version      int NOT NULL DEFAULT 1,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX subscriptions_list ON subscriptions (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX subscriptions_customer ON subscriptions (tenant_id, environment, customer_id);
CREATE INDEX subscriptions_plan ON subscriptions (plan_id);
CREATE INDEX subscriptions_due ON subscriptions (next_run_at) WHERE next_run_at IS NOT NULL;
CREATE INDEX subscriptions_emailed ON subscriptions (tenant_id, environment, emailed_at) WHERE emailed_at IS NOT NULL;
CREATE INDEX subscriptions_mandate ON subscriptions (mandate_id);
-- Banks allow one debit per period on a mandate.
CREATE UNIQUE INDEX subscriptions_one_per_mandate ON subscriptions (mandate_id) WHERE status NOT IN ('cancelled','completed');
CREATE TRIGGER trg_subscriptions_touch BEFORE UPDATE ON subscriptions FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('subscriptions', true);

-- One row per billed period.
CREATE TABLE subscription_charges (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  subscription_id text NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
  plan_id         text NOT NULL,
  cycle           int NOT NULL,
  period_start    timestamptz NOT NULL,
  period_end      timestamptz NOT NULL,
  amount          bigint NOT NULL CHECK (amount > 0),
  currency        char(3) NOT NULL,
  status          text NOT NULL CHECK (status IN ('processing','retrying','paid','unpaid','void')),
  attempts        int NOT NULL DEFAULT 0,
  next_attempt_at timestamptz,                 -- next retry; while a debit is being sent: when to check that it was
  payment_id      text,                        -- the last debit, or the one that paid
  duplicate_payment_id text,                   -- a second debit that also took money
  failure_code    text,
  failure_message text,
  paid_at         timestamptz,
  version         int NOT NULL DEFAULT 1,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (subscription_id, cycle)
);
CREATE TRIGGER trg_subscription_charges_touch BEFORE UPDATE ON subscription_charges FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('subscription_charges', true);

-- Every debit of a charge, written before it is sent. The order id makes it unique: sending it
-- again after a crash finds the payment instead of creating a second one.
CREATE TABLE subscription_debits (
  tenant_id   text NOT NULL REFERENCES tenants(id),
  environment text NOT NULL CHECK (environment IN ('test','live')),
  order_id    text NOT NULL,
  charge_id   text NOT NULL REFERENCES subscription_charges(id) ON DELETE CASCADE,
  attempt     int NOT NULL,
  status      text NOT NULL CHECK (status IN ('sending','sent','succeeded','failed','uncertain')),
  payment_id  text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, environment, order_id),
  UNIQUE (charge_id, attempt)
);
SELECT pm_enable_rls('subscription_debits', true);
