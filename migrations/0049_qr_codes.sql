-- Forward-only.

-- UPI QR codes (internal/qrcodes): a code made at a provider connection that customers scan with any
-- UPI app. The customer starts each payment; the provider reports it and PayMesh records it as a
-- payment of the code.
CREATE TABLE qr_codes (
  id              text PRIMARY KEY,                    -- qrc_...
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  connection_id   text NOT NULL REFERENCES provider_connections(id),
  provider_qr_id  text,                                -- NULL until the provider made it
  usage           text NOT NULL CHECK (usage IN ('single_use','multiple_use')),
  amount          bigint CHECK (amount > 0),           -- fixed amount; NULL: the customer types it
  currency        char(3) NOT NULL,
  name            text,
  description     text,
  reference       text,
  customer_id     text REFERENCES customers(id),
  metadata        jsonb NOT NULL DEFAULT '{}',
  -- creating: asked for at the provider, answer not recorded yet; failed: the provider refused it.
  status          text NOT NULL DEFAULT 'creating' CHECK (status IN ('creating','active','closed','failed')),
  close_reason    text CHECK (close_reason IN ('paid','closed','expired')),
  failure_message text,
  image_url       text,                                -- the provider's image of the code
  payload         text,                                -- the text the code encodes, when known
  expires_at      timestamptz,
  payments_count  int NOT NULL DEFAULT 0,
  amount_received bigint NOT NULL DEFAULT 0,
  last_paid_at    timestamptz,
  synced_at       timestamptz,                         -- payments listed at the provider up to here
  check_at        timestamptz,                         -- when the background job looks at it next
  create_tries    int NOT NULL DEFAULT 0,
  version         int NOT NULL DEFAULT 1,              -- orders the code's events
  created_by      text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  closed_at       timestamptz,
  CHECK (usage = 'multiple_use' OR amount IS NOT NULL),
  CHECK ((status = 'closed') = (close_reason IS NOT NULL))
);
CREATE UNIQUE INDEX qr_codes_provider ON qr_codes (connection_id, provider_qr_id) WHERE provider_qr_id IS NOT NULL;
CREATE UNIQUE INDEX qr_codes_reference ON qr_codes (tenant_id, environment, reference) WHERE reference IS NOT NULL;
CREATE INDEX qr_codes_list ON qr_codes (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX qr_codes_check ON qr_codes (check_at) WHERE check_at IS NOT NULL;
CREATE TRIGGER trg_qr_codes_touch BEFORE UPDATE ON qr_codes FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('qr_codes', true);

-- One row for each provider payment made with a code: the payment is recorded once, also when the
-- webhook and the background listing report it at the same moment.
CREATE TABLE qr_code_payments (
  connection_id       text NOT NULL,
  provider_payment_id text NOT NULL,
  tenant_id           text NOT NULL REFERENCES tenants(id),
  environment         text NOT NULL CHECK (environment IN ('test','live')),
  qr_code_id          text NOT NULL REFERENCES qr_codes(id),
  payment_id          text NOT NULL,
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (connection_id, provider_payment_id)
);
CREATE INDEX qr_code_payments_code ON qr_code_payments (qr_code_id, created_at);
SELECT pm_enable_rls('qr_code_payments', true);

-- New and empty: adding it is instant. The index reads payments once without blocking reads; writes
-- to payments wait for it (see docs/guides/upgrading.md).
ALTER TABLE payments ADD COLUMN IF NOT EXISTS qr_code_id text;
CREATE INDEX IF NOT EXISTS payments_qr_code ON payments (tenant_id, environment, qr_code_id, created_at) WHERE qr_code_id IS NOT NULL;

-- The sandbox's codes are sandbox objects too.
ALTER TABLE sandbox_objects DROP CONSTRAINT IF EXISTS sandbox_objects_kind_check;
ALTER TABLE sandbox_objects ADD CONSTRAINT sandbox_objects_kind_check CHECK (kind IN ('payment','refund','mandate','dispute','qr_code'));
