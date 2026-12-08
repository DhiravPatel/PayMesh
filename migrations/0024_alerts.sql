-- Alerts (14 §14.3.3) and payment link e-mails. Forward-only.

-- Where the alerts of one environment are sent. URLs and signing secrets are in secrets
-- (owner_type 'alert_channel'); target is what the dashboard shows.
CREATE TABLE IF NOT EXISTS alert_channels (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL REFERENCES tenants(id),
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  type          text NOT NULL CHECK (type IN ('email','slack','teams','webhook')),
  name          text NOT NULL,
  target        text NOT NULL,
  alerts        text[] NOT NULL,             -- alert kinds, or {*}
  status        text NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused')),
  last_sent_at  timestamptz,
  last_error    text,                        -- of the latest message; NULL once one is accepted
  last_error_at timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS alert_channels_scope ON alert_channels (tenant_id, environment, created_at);
CREATE TRIGGER trg_alert_channels_touch BEFORE UPDATE ON alert_channels FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE IF NOT EXISTS alerts (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  kind         text NOT NULL,
  subject      text NOT NULL,                -- what it is about: one open alert per kind and subject
  severity     text NOT NULL CHECK (severity IN ('warning','critical')),
  level        int  NOT NULL DEFAULT 0,      -- rises when it gets more urgent (dispute deadlines)
  summary      text NOT NULL,
  details      jsonb NOT NULL DEFAULT '{}',
  opened_at    timestamptz NOT NULL,
  last_seen_at timestamptz NOT NULL,
  ended_at     timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS alerts_open ON alerts (kind, tenant_id, environment, subject) WHERE ended_at IS NULL;
CREATE INDEX IF NOT EXISTS alerts_list ON alerts (tenant_id, environment, opened_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS alerts_ended ON alerts (ended_at) WHERE ended_at IS NOT NULL;

SELECT pm_enable_rls('alert_channels', true);
SELECT pm_enable_rls('alerts', true);

ALTER TABLE secrets DROP CONSTRAINT IF EXISTS secrets_owner_type_check;
ALTER TABLE secrets ADD CONSTRAINT secrets_owner_type_check
  CHECK (owner_type IN ('connection','webhook_endpoint','tenant','alert_channel'));

-- The unknown-outcomes alert reads only these few rows.
CREATE INDEX IF NOT EXISTS payment_attempts_unknown ON payment_attempts (tenant_id, environment, created_at) WHERE status = 'unknown';

-- When a payment link was last e-mailed to its customer.
ALTER TABLE payment_links ADD COLUMN IF NOT EXISTS emailed_at timestamptz;
CREATE INDEX IF NOT EXISTS payment_links_emailed ON payment_links (tenant_id, environment, emailed_at) WHERE emailed_at IS NOT NULL;
