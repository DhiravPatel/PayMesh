-- Forward-only.

-- Customer messages by SMS or WhatsApp through the merchant's own provider (internal/messages): PayMesh
-- posts each message, signed, to the merchant's message endpoint, which sends it. The endpoint's URL
-- and signing secret are in the vault (owner type message_endpoint).
CREATE TABLE message_endpoints (
  id            text PRIMARY KEY,                   -- mep_...
  tenant_id     text NOT NULL REFERENCES tenants(id),
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  channel       text NOT NULL CHECK (channel IN ('sms','whatsapp')),
  target        text NOT NULL,                      -- host of the URL, for display
  kinds         text[] NOT NULL,
  status        text NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused')),
  last_sent_at  timestamptz,
  last_error    text,
  last_error_at timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
-- One endpoint per channel and environment.
CREATE UNIQUE INDEX message_endpoints_channel ON message_endpoints (tenant_id, environment, channel);
CREATE TRIGGER trg_message_endpoints_touch BEFORE UPDATE ON message_endpoints FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('message_endpoints', true);

-- Every message: what was sent where, without its content once it is delivered or given up.
CREATE TABLE customer_messages (
  id            text PRIMARY KEY,                   -- msg_...
  tenant_id     text NOT NULL REFERENCES tenants(id),
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  endpoint_id   text NOT NULL,
  channel       text NOT NULL,
  kind          text NOT NULL,
  object_type   text NOT NULL,
  object_id     text NOT NULL,
  to_masked     text NOT NULL,
  payload_enc   bytea,                              -- the message with the phone number, until delivered or failed
  status        text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','sent','failed')),
  attempts      int NOT NULL DEFAULT 0,
  last_error    text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  sent_at       timestamptz
);
CREATE INDEX customer_messages_list ON customer_messages (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX customer_messages_object ON customer_messages (tenant_id, environment, object_id);
SELECT pm_enable_rls('customer_messages', true);

-- When a payment link was last sent by SMS or WhatsApp; emailed_at stays the last e-mail, so messages
-- do not use up the e-mail limit.
ALTER TABLE payment_links ADD COLUMN messaged_at timestamptz;

-- Message endpoints keep their URL and signing secret in the vault.
ALTER TABLE secrets DROP CONSTRAINT IF EXISTS secrets_owner_type_check;
ALTER TABLE secrets ADD CONSTRAINT secrets_owner_type_check
  CHECK (owner_type IN ('connection','webhook_endpoint','tenant','alert_channel','message_endpoint'));
