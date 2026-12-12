-- Forward-only.

-- Payment pages (internal/checkout/paypage*.go): a public page with the things a merchant sells or
-- collects money for. A customer chooses items and fills in the merchant's fields; that makes an
-- order and a checkout session for its amount.
CREATE TABLE payment_pages (
  id              text PRIMARY KEY,                 -- ppg_...
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  slug            text NOT NULL UNIQUE,             -- /page/{slug}: one namespace per installation
  status          text NOT NULL DEFAULT 'active' CHECK (status IN ('active','inactive')),
  title           text NOT NULL,
  description     text,
  currency        char(3) NOT NULL,
  collect         jsonb NOT NULL DEFAULT '{}',      -- name, email, phone: required | optional | off
  fields          jsonb NOT NULL DEFAULT '[]',      -- the merchant's own questions
  button_text     text,
  success_message text,
  theme_color     text,
  allowed_methods text[],
  return_url      text,
  metadata        jsonb NOT NULL DEFAULT '{}',
  expires_at      timestamptz,
  orders_paid     bigint NOT NULL DEFAULT 0,
  amount_paid     bigint NOT NULL DEFAULT 0,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX payment_pages_list ON payment_pages (tenant_id, environment, created_at DESC, id DESC);
CREATE TRIGGER trg_payment_pages_touch BEFORE UPDATE ON payment_pages FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('payment_pages', true);

CREATE TABLE payment_page_items (
  id           text PRIMARY KEY,                    -- ppi_...
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  page_id      text NOT NULL REFERENCES payment_pages(id),
  position     int NOT NULL,
  name         text NOT NULL,
  description  text,
  amount_type  text NOT NULL DEFAULT 'fixed' CHECK (amount_type IN ('fixed','customer_choice')),
  amount       bigint NOT NULL CHECK (amount > 0),  -- the price of one, or the suggestion
  min_amount   bigint CHECK (min_amount > 0),
  max_amount   bigint CHECK (max_amount > 0),
  required     boolean NOT NULL DEFAULT false,
  max_quantity int NOT NULL DEFAULT 1 CHECK (max_quantity BETWEEN 1 AND 100),
  stock        bigint CHECK (stock >= 0),           -- how many can be sold in all; NULL: no limit
  sold         bigint NOT NULL DEFAULT 0,
  removed      boolean NOT NULL DEFAULT false       -- no longer offered; orders keep naming it
);
CREATE INDEX payment_page_items_page ON payment_page_items (tenant_id, environment, page_id);
SELECT pm_enable_rls('payment_page_items', true);

ALTER TABLE checkout_sessions ADD COLUMN payment_page_id text REFERENCES payment_pages(id);

-- One order per checkout session. The name, contact and answers of the customer are encrypted.
CREATE TABLE payment_page_orders (
  id          text PRIMARY KEY,                     -- ppo_...
  tenant_id   text NOT NULL REFERENCES tenants(id),
  environment text NOT NULL CHECK (environment IN ('test','live')),
  page_id     text NOT NULL REFERENCES payment_pages(id),
  session_id  text NOT NULL UNIQUE REFERENCES checkout_sessions(id) ON DELETE CASCADE,
  status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open','paid')),
  amount      bigint NOT NULL CHECK (amount > 0),
  currency    char(3) NOT NULL,
  details_enc bytea,
  reserved    boolean NOT NULL DEFAULT false,       -- its payment runs: it holds the stock of its items
  payment_id  text,
  paid_at     timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX payment_page_orders_list ON payment_page_orders (tenant_id, environment, page_id, created_at DESC, id DESC);
CREATE INDEX payment_page_orders_reserved ON payment_page_orders (tenant_id, environment, page_id) WHERE reserved;
CREATE INDEX payment_page_orders_payment ON payment_page_orders (tenant_id, environment, payment_id) WHERE payment_id IS NOT NULL;
SELECT pm_enable_rls('payment_page_orders', true);

CREATE TABLE payment_page_order_lines (
  order_id    text NOT NULL REFERENCES payment_page_orders(id) ON DELETE CASCADE,
  tenant_id   text NOT NULL REFERENCES tenants(id),
  environment text NOT NULL CHECK (environment IN ('test','live')),
  item_id     text NOT NULL REFERENCES payment_page_items(id),
  name        text NOT NULL,                        -- as it was when ordered
  unit_amount bigint NOT NULL CHECK (unit_amount > 0),
  quantity    int NOT NULL CHECK (quantity > 0),
  amount      bigint NOT NULL CHECK (amount > 0),
  PRIMARY KEY (order_id, item_id)
);
CREATE INDEX payment_page_order_lines_item ON payment_page_order_lines (tenant_id, environment, item_id);
SELECT pm_enable_rls('payment_page_order_lines', true);

-- Batches (internal/batches): many payment links or refunds from one request, made one after the
-- other in the background.
CREATE TABLE batches (
  id           text PRIMARY KEY,                    -- bat_...
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  type         text NOT NULL CHECK (type IN ('payment_links','refunds')),
  name         text,
  status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','completed','cancelled')),
  total        int NOT NULL CHECK (total > 0),
  error        text,                                -- why it was stopped, when PayMesh stopped it
  wait_until   timestamptz,                         -- waiting for a limit
  wait_reason  text,
  actor_type   text NOT NULL,                       -- whose permission it runs with
  actor_id     text NOT NULL,
  reauthenticated boolean NOT NULL DEFAULT false,
  version      int NOT NULL DEFAULT 0,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz
);
CREATE INDEX batches_list ON batches (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX batches_unfinished ON batches (created_at) WHERE status IN ('pending','running');
CREATE TRIGGER trg_batches_touch BEFORE UPDATE ON batches FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('batches', true);

CREATE TABLE batch_rows (
  id            text PRIMARY KEY,                   -- batr_...
  tenant_id     text NOT NULL REFERENCES tenants(id),
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  batch_id      text NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
  row_number    int NOT NULL,                       -- from 1, as in the request
  status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','created','failed','skipped')),
  input_enc     bytea,                              -- the request of the row, until it is made or given up
  summary       jsonb NOT NULL DEFAULT '{}',        -- what the row is about, without personal data
  object_id     text,                               -- the payment link or refund made
  attempts      int NOT NULL DEFAULT 0,             -- tries that PayMesh itself failed
  error_code    text,
  error_param   text,
  error_message text,
  updated_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (batch_id, row_number)
);
CREATE INDEX batch_rows_object ON batch_rows (tenant_id, environment, object_id) WHERE object_id IS NOT NULL;
SELECT pm_enable_rls('batch_rows', true);
