-- Forward-only.

-- Customer portal sessions (internal/checkout/portal.go): a link the merchant gives one customer to see
-- their subscriptions, payments and invoices and to remove saved payment methods. Only a hash of the
-- link's secret is stored; a session ends at expires_at or when the merchant revokes it.
CREATE TABLE customer_portal_sessions (
  id           text PRIMARY KEY,                    -- cps_...
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  customer_id  text NOT NULL,
  token_hash   bytea NOT NULL UNIQUE,
  return_url   text,
  expires_at   timestamptz NOT NULL,
  revoked_at   timestamptz,
  last_used_at timestamptz,
  -- Whether the page links each invoice to its own page, which shows the buyer's details: only when
  -- the creator may see them (customers:read_pii).
  invoice_links boolean NOT NULL DEFAULT false,
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX customer_portal_sessions_customer ON customer_portal_sessions (tenant_id, environment, customer_id, created_at DESC);
CREATE INDEX customer_portal_sessions_expiry ON customer_portal_sessions (expires_at);
SELECT pm_enable_rls('customer_portal_sessions', true);
