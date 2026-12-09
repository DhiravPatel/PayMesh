-- Forward-only.

-- Plan changes with proration (internal/subscriptions/prorate.go). What a change owes or credits waits
-- for the next payment: a mandate allows one debit a period.
ALTER TABLE subscriptions ADD COLUMN pending_amount bigint NOT NULL DEFAULT 0,
  ADD COLUMN pending_lines jsonb NOT NULL DEFAULT '[]',
  -- The price and plan the running period is paid at: a change without proration does not alter them.
  ADD COLUMN period_amount bigint, ADD COLUMN period_plan text;

-- What a charge is made of. A credit can cover a whole charge, which is then paid without a debit.
ALTER TABLE subscription_charges ADD COLUMN lines jsonb NOT NULL DEFAULT '[]';
ALTER TABLE subscription_charges DROP CONSTRAINT IF EXISTS subscription_charges_amount_check;
ALTER TABLE subscription_charges ADD CONSTRAINT subscription_charges_amount_check CHECK (amount >= 0) NOT VALID;
ALTER TABLE subscription_charges VALIDATE CONSTRAINT subscription_charges_amount_check;
