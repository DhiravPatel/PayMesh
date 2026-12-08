-- Connection check: what each provider connection has proved with real traffic. Forward-only.

CREATE TABLE IF NOT EXISTS connection_checks (
  connection_id text NOT NULL REFERENCES provider_connections(id) ON DELETE CASCADE,
  tenant_id     text NOT NULL REFERENCES tenants(id),
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  name          text NOT NULL CHECK (name IN ('payment','webhook','status_lookup','refund')),
  passed_at     timestamptz NOT NULL,       -- the first time since the credentials or settings changed
  payment_id    text NOT NULL,
  refund_id     text,
  PRIMARY KEY (connection_id, name)
);
SELECT pm_enable_rls('connection_checks', true);

-- A payment or refund started before this proves nothing about the connection as it is now.
-- NULL: unchanged since the connection was created.
ALTER TABLE provider_connections ADD COLUMN IF NOT EXISTS setup_changed_at timestamptz;

-- The connection a test payment is pinned to.
ALTER TABLE checkout_sessions ADD COLUMN IF NOT EXISTS connection_id text;
