-- Customer retention (ASVS V8.3.8; tenant setting customer_retention_days). Forward-only.
--
-- Building an index blocks writes to its table until this migration commits. Installations with
-- millions of payments can build these indexes beforehand without blocking
-- (docs/guides/upgrading.md); IF NOT EXISTS then skips them.

-- When the retention job removed the personal data of a payment that names no customer.
ALTER TABLE payments ADD COLUMN IF NOT EXISTS guest_erased_at timestamptz;

-- Retention periods count from updated_at, so rewrites that are no activity (re-encryption after
-- a key rotation) keep it: they set app.keep_updated_at for their transaction (db.KeepUpdatedAt).
CREATE OR REPLACE FUNCTION pm_touch_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('app.keep_updated_at', true) IS DISTINCT FROM 'on' THEN
    NEW.updated_at := now();
  END IF;
  RETURN NEW;
END $$;
CREATE OR REPLACE FUNCTION payments_immutable_amount() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.amount <> OLD.amount OR NEW.currency <> OLD.currency THEN
    RAISE EXCEPTION 'payment amount/currency are immutable';
  END IF;
  IF NEW.tenant_id <> OLD.tenant_id OR NEW.environment <> OLD.environment THEN
    RAISE EXCEPTION 'payment tenant/environment are immutable';
  END IF;
  IF current_setting('app.keep_updated_at', true) IS DISTINCT FROM 'on' THEN
    NEW.updated_at := now();
  END IF;
  RETURN NEW;
END $$;

-- The daily retention.customers job: its scans over customers not changed lately and over
-- payments without a customer, and the lookups that decide whether one is still needed.
CREATE INDEX IF NOT EXISTS customers_retention ON customers (tenant_id, environment, updated_at, id) WHERE anonymised_at IS NULL;
CREATE INDEX IF NOT EXISTS checkout_sessions_customer ON checkout_sessions (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS payment_method_tokens_customer ON payment_method_tokens (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS payments_token ON payments (tenant_id, environment, token_id) WHERE token_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS payments_guest ON payments (tenant_id, environment, created_at, id) WHERE customer_id IS NULL AND guest_erased_at IS NULL;
CREATE INDEX IF NOT EXISTS reconciliation_items_open_object ON reconciliation_items (tenant_id, environment, paymesh_object_id)
  WHERE status = 'open' AND paymesh_object_id IS NOT NULL;
