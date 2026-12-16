-- Forward-only.

-- Virtual accounts (internal/vaccounts): a bank account number with IFSC, or a UPI ID, opened at a
-- provider connection, usually one per customer or invoice. Customers pay into it by bank transfer
-- (NEFT, RTGS, IMPS) or UPI; the provider reports each credit and PayMesh records it as a payment of the
-- account.
CREATE TABLE virtual_accounts (
  id               text PRIMARY KEY,                    -- vacc_...
  tenant_id        text NOT NULL REFERENCES tenants(id),
  environment      text NOT NULL CHECK (environment IN ('test','live')),
  connection_id    text NOT NULL REFERENCES provider_connections(id),
  provider_va_id   text,                                -- NULL until the provider opened it
  receivers        text[] NOT NULL,                     -- bank_account, vpa
  name             text,
  description      text,
  reference        text,
  customer_id      text REFERENCES customers(id),
  metadata         jsonb NOT NULL DEFAULT '{}',
  -- creating: asked for at the provider, answer not recorded yet; failed: the provider refused it.
  status           text NOT NULL DEFAULT 'creating' CHECK (status IN ('creating','active','closed','failed')),
  close_reason     text CHECK (close_reason IN ('closed','expired','idle')),
  failure_message  text,
  -- Where customers pay. The merchant gives these out: not secret.
  account_number   text,
  ifsc             text,
  bank_name        text,
  beneficiary_name text,
  vpa              text,
  expires_at       timestamptz,
  payments_count   int NOT NULL DEFAULT 0,
  amount_received  bigint NOT NULL DEFAULT 0,
  currency         char(3) NOT NULL,
  last_paid_at     timestamptz,
  synced_at        timestamptz,                         -- credits listed at the provider up to here
  check_at         timestamptz,                         -- when the background job looks at it next
  create_tries     int NOT NULL DEFAULT 0,
  version          int NOT NULL DEFAULT 1,              -- orders the account's events
  created_by       text,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  closed_at        timestamptz,
  CHECK (cardinality(receivers) > 0 AND receivers <@ ARRAY['bank_account','vpa']),
  CHECK ((status = 'closed') = (close_reason IS NOT NULL))
);
CREATE UNIQUE INDEX virtual_accounts_provider ON virtual_accounts (connection_id, provider_va_id) WHERE provider_va_id IS NOT NULL;
CREATE UNIQUE INDEX virtual_accounts_reference ON virtual_accounts (tenant_id, environment, reference) WHERE reference IS NOT NULL;
CREATE INDEX virtual_accounts_list ON virtual_accounts (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX virtual_accounts_customer ON virtual_accounts (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX virtual_accounts_check ON virtual_accounts (check_at) WHERE check_at IS NOT NULL;
CREATE TRIGGER trg_virtual_accounts_touch BEFORE UPDATE ON virtual_accounts FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('virtual_accounts', true);

-- One row for each provider payment credited to an account: recorded once, also when the webhook and
-- the background listing report it at the same moment.
CREATE TABLE virtual_account_payments (
  connection_id       text NOT NULL,
  provider_payment_id text NOT NULL,
  tenant_id           text NOT NULL REFERENCES tenants(id),
  environment         text NOT NULL CHECK (environment IN ('test','live')),
  virtual_account_id  text NOT NULL REFERENCES virtual_accounts(id),
  payment_id          text NOT NULL,
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (connection_id, provider_payment_id)
);
CREATE INDEX virtual_account_payments_account ON virtual_account_payments (virtual_account_id, created_at);
SELECT pm_enable_rls('virtual_account_payments', true);

-- New and empty: adding it is instant. The index reads payments once without blocking reads; writes
-- to payments wait for it (see docs/guides/upgrading.md).
ALTER TABLE payments ADD COLUMN IF NOT EXISTS virtual_account_id text;
CREATE INDEX IF NOT EXISTS payments_virtual_account ON payments (tenant_id, environment, virtual_account_id, created_at)
  WHERE virtual_account_id IS NOT NULL;

-- The sandbox's virtual accounts are sandbox objects too.
ALTER TABLE sandbox_objects DROP CONSTRAINT IF EXISTS sandbox_objects_kind_check;
ALTER TABLE sandbox_objects ADD CONSTRAINT sandbox_objects_kind_check
  CHECK (kind IN ('payment','refund','mandate','dispute','qr_code','virtual_account'));
