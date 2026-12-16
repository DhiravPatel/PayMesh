-- Forward-only.

-- Transfers (internal/transfers): part of a captured payment sent on to a recipient account at the same
-- provider (a marketplace's seller, a platform's partner), optionally held from settlement, and taken back
-- by reversals.

-- A recipient: an account the merchant opened at the provider (Razorpay's linked account). The merchant
-- does its KYC there; PayMesh keeps only the provider's id and a label.
CREATE TABLE transfer_recipients (
  id                  text PRIMARY KEY,                -- trcp_...
  tenant_id           text NOT NULL REFERENCES tenants(id),
  environment         text NOT NULL CHECK (environment IN ('test','live')),
  connection_id       text NOT NULL REFERENCES provider_connections(id),
  provider_account_id text NOT NULL,
  name                text NOT NULL,
  reference           text,
  status              text NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled')),
  metadata            jsonb NOT NULL DEFAULT '{}',
  created_by          text,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  UNIQUE (connection_id, provider_account_id)
);
CREATE UNIQUE INDEX transfer_recipients_reference ON transfer_recipients (tenant_id, environment, reference) WHERE reference IS NOT NULL;
CREATE INDEX transfer_recipients_list ON transfer_recipients (tenant_id, environment, created_at DESC, id DESC);
CREATE TRIGGER trg_transfer_recipients_touch BEFORE UPDATE ON transfer_recipients FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('transfer_recipients', true);

-- A transfer of one payment to one recipient.
CREATE TABLE transfers (
  id                   text PRIMARY KEY,               -- xfr_...
  tenant_id            text NOT NULL REFERENCES tenants(id),
  environment          text NOT NULL CHECK (environment IN ('test','live')),
  payment_id           text NOT NULL,
  recipient_id         text NOT NULL REFERENCES transfer_recipients(id),
  connection_id        text NOT NULL REFERENCES provider_connections(id),
  provider_transfer_id text,                           -- NULL until the provider made it
  amount               bigint NOT NULL CHECK (amount > 0),
  currency             char(3) NOT NULL,
  -- creating: asked for at the provider, answer not recorded yet; failed: refused or failed there.
  status               text NOT NULL DEFAULT 'creating'
                         CHECK (status IN ('creating','pending','processed','failed','reversed','partially_reversed')),
  amount_reversed      bigint NOT NULL DEFAULT 0,
  on_hold              boolean NOT NULL DEFAULT false,
  hold_until           timestamptz,
  settlement_status    text,
  failure_code         text,
  failure_message      text,
  description          text,
  metadata             jsonb NOT NULL DEFAULT '{}',
  create_tries         int NOT NULL DEFAULT 0,
  check_at             timestamptz,                    -- when the background job looks at it next
  version              int NOT NULL DEFAULT 1,
  created_by           text,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  processed_at         timestamptz,
  CHECK (amount_reversed BETWEEN 0 AND amount)
);
CREATE UNIQUE INDEX transfers_provider ON transfers (connection_id, provider_transfer_id) WHERE provider_transfer_id IS NOT NULL;
CREATE INDEX transfers_payment ON transfers (tenant_id, environment, payment_id);
CREATE INDEX transfers_recipient ON transfers (tenant_id, environment, recipient_id, created_at DESC);
CREATE INDEX transfers_list ON transfers (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX transfers_check ON transfers (check_at) WHERE check_at IS NOT NULL;
CREATE TRIGGER trg_transfers_touch BEFORE UPDATE ON transfers FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('transfers', true);

-- Money taken back from a transfer's recipient.
CREATE TABLE transfer_reversals (
  id                   text PRIMARY KEY,               -- xfrv_...
  tenant_id            text NOT NULL REFERENCES tenants(id),
  environment          text NOT NULL CHECK (environment IN ('test','live')),
  transfer_id          text NOT NULL REFERENCES transfers(id),
  provider_reversal_id text,
  amount               bigint NOT NULL CHECK (amount > 0),
  status               text NOT NULL DEFAULT 'creating' CHECK (status IN ('creating','succeeded','failed')),
  failure_message      text,
  create_tries         int NOT NULL DEFAULT 0,
  check_at             timestamptz,
  created_by           text,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX transfer_reversals_provider ON transfer_reversals (transfer_id, provider_reversal_id) WHERE provider_reversal_id IS NOT NULL;
CREATE INDEX transfer_reversals_transfer ON transfer_reversals (transfer_id, created_at);
CREATE INDEX transfer_reversals_check ON transfer_reversals (check_at) WHERE check_at IS NOT NULL;
CREATE TRIGGER trg_transfer_reversals_touch BEFORE UPDATE ON transfer_reversals FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('transfer_reversals', true);

-- The sandbox's transfers and reversals are sandbox objects too.
ALTER TABLE sandbox_objects DROP CONSTRAINT IF EXISTS sandbox_objects_kind_check;
ALTER TABLE sandbox_objects ADD CONSTRAINT sandbox_objects_kind_check
  CHECK (kind IN ('payment','refund','mandate','dispute','qr_code','virtual_account','transfer','reversal'));
