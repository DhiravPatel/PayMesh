-- Forward-only.

-- Payment links: the merchant's reference, partial payments, reminders and events
-- (internal/checkout/links.go, linkpay.go, reminders.go).
ALTER TABLE payment_links
  ADD COLUMN reference            text,
  ADD COLUMN accept_partial       boolean NOT NULL DEFAULT false,
  ADD COLUMN min_partial_amount   bigint CHECK (min_partial_amount > 0),
  ADD COLUMN amount_paid          bigint NOT NULL DEFAULT 0,
  ADD COLUMN reminder_days        int[],
  ADD COLUMN remind_before_expiry boolean NOT NULL DEFAULT false,
  ADD COLUMN next_reminder_at     timestamptz,
  ADD COLUMN reminders_sent       int NOT NULL DEFAULT 0,
  ADD COLUMN version              int NOT NULL DEFAULT 0,
  -- a link paid in parts has one payer and one amount: it is not used a number of times
  ADD CONSTRAINT payment_links_partial_check CHECK (NOT accept_partial OR max_uses IS NULL),
  ADD CONSTRAINT payment_links_min_partial_check CHECK (min_partial_amount IS NULL OR (accept_partial AND min_partial_amount <= amount));
CREATE UNIQUE INDEX payment_links_reference ON payment_links (tenant_id, environment, reference) WHERE reference IS NOT NULL;
CREATE INDEX payment_links_reminders ON payment_links (next_reminder_at) WHERE next_reminder_at IS NOT NULL;

-- Every payment a link received, once: a payment that succeeds after its session expired is
-- counted too, and counting twice is impossible.
CREATE TABLE payment_link_payments (
  payment_id      text PRIMARY KEY,
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  payment_link_id text NOT NULL REFERENCES payment_links(id),
  amount          bigint NOT NULL CHECK (amount > 0),
  created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX payment_link_payments_link ON payment_link_payments (tenant_id, environment, payment_link_id, created_at);
SELECT pm_enable_rls('payment_link_payments', true);

-- A session of a link paid in parts holds its amount while its payment runs, so that two
-- customers cannot pay more than is due between them.
ALTER TABLE checkout_sessions ADD COLUMN link_reserved boolean NOT NULL DEFAULT false;

-- Payments links received before this migration.
INSERT INTO payment_link_payments (payment_id, tenant_id, environment, payment_link_id, amount, created_at)
  SELECT cs.payment_id, cs.tenant_id, cs.environment, cs.payment_link_id, cs.amount, cs.updated_at
  FROM checkout_sessions cs JOIN payment_links l ON l.id = cs.payment_link_id
  WHERE cs.payment_link_id IS NOT NULL AND cs.status = 'complete' AND cs.payment_id IS NOT NULL
  ON CONFLICT DO NOTHING;
UPDATE payment_links l SET amount_paid = s.paid
  FROM (SELECT payment_link_id, sum(amount) AS paid FROM payment_link_payments GROUP BY payment_link_id) s
  WHERE s.payment_link_id = l.id;
