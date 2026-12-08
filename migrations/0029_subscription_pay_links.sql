-- Customers pay a failed subscription charge through a link. Forward-only.

ALTER TABLE subscription_charges ADD COLUMN pay_token text;
CREATE UNIQUE INDEX subscription_charges_pay_token ON subscription_charges (pay_token) WHERE pay_token IS NOT NULL;

-- The charge a checkout session pays.
ALTER TABLE checkout_sessions ADD COLUMN IF NOT EXISTS subscription_charge_id text;
CREATE INDEX IF NOT EXISTS checkout_sessions_subscription_charge ON checkout_sessions (subscription_charge_id) WHERE subscription_charge_id IS NOT NULL;
