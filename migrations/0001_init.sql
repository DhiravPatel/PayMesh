-- PayMesh schema v1 (spec chapter 16). Forward-only; applied by `paymesh migrate` under an
-- advisory lock. Conventions: amounts bigint minor units, timestamptz, text prefixed ULIDs,
-- enum-like columns as text + CHECK.

CREATE EXTENSION IF NOT EXISTS citext;

-- ===================== Helpers =====================

-- Row-level security predicate (16 §16.2). The application sets, per transaction,
--   SET LOCAL app.tenant_id = '<ten_...>'; SET LOCAL app.environment = 'test'|'live';
-- System work (workers claiming jobs across tenants, migrations, CLI) sets app.bypass_rls = 'on'
-- through one audited code path. RLS is defence in depth: every query also filters tenant_id.
CREATE FUNCTION pm_rls_ok(t text, e text) RETURNS boolean
LANGUAGE sql STABLE PARALLEL SAFE AS $$
  SELECT coalesce(current_setting('app.bypass_rls', true), '') = 'on'
      OR (t = current_setting('app.tenant_id', true)
          AND (e IS NULL OR e = current_setting('app.environment', true)))
$$;

-- Enables and forces RLS with the standard policy on a tenant table.
CREATE FUNCTION pm_enable_rls(tbl regclass, has_env boolean) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
  EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
  IF has_env THEN
    EXECUTE format('CREATE POLICY tenant_isolation ON %s USING (pm_rls_ok(tenant_id, environment)) WITH CHECK (pm_rls_ok(tenant_id, environment))', tbl);
  ELSE
    EXECUTE format('CREATE POLICY tenant_isolation ON %s USING (pm_rls_ok(tenant_id, NULL)) WITH CHECK (pm_rls_ok(tenant_id, NULL))', tbl);
  END IF;
END $$;

-- Creates the monthly partition of `parent` containing `month` (idempotent).
CREATE FUNCTION pm_create_month_partition(parent text, month date) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
  start_d date := date_trunc('month', month)::date;
  end_d   date := (date_trunc('month', month) + interval '1 month')::date;
  name    text := format('%s_y%sm%s', parent, to_char(start_d, 'YYYY'), to_char(start_d, 'MM'));
BEGIN
  IF to_regclass(name) IS NULL THEN
    EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)', name, parent, start_d, end_d);
  END IF;
END $$;

-- Ensures partitions from one month back to `months_ahead` months ahead (maintenance job).
CREATE FUNCTION pm_ensure_partitions(parent text, months_ahead int) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE i int;
BEGIN
  FOR i IN -1..months_ahead LOOP
    PERFORM pm_create_month_partition(parent, (date_trunc('month', now()) + make_interval(months => i))::date);
  END LOOP;
END $$;

CREATE FUNCTION pm_touch_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := now();
  RETURN NEW;
END $$;

-- ===================== Tenancy and identity =====================
CREATE TABLE organizations (
  id            text PRIMARY KEY,
  name          text NOT NULL,
  plan          text NOT NULL DEFAULT 'community',
  created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenants (
  id               text PRIMARY KEY,
  organization_id  text REFERENCES organizations(id),
  parent_tenant_id text REFERENCES tenants(id),
  name             text NOT NULL,
  status           text NOT NULL DEFAULT 'active' CHECK (status IN ('active','suspended','closed')),
  country          char(2) NOT NULL,
  default_currency char(3) NOT NULL,
  timezone         text NOT NULL DEFAULT 'Asia/Kolkata',
  api_version      text NOT NULL,
  settings         jsonb NOT NULL DEFAULT '{}',
  home_region      text,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER trg_tenants_touch BEFORE UPDATE ON tenants FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE users (
  id                  text PRIMARY KEY,
  email               citext NOT NULL UNIQUE,
  name                text,
  password_hash       text,
  mfa_secret_enc      bytea,
  mfa_enabled         boolean NOT NULL DEFAULT false,
  mfa_last_step       bigint NOT NULL DEFAULT 0,   -- TOTP replay protection
  status              text NOT NULL DEFAULT 'active' CHECK (status IN ('active','invited','disabled')),
  failed_logins       int NOT NULL DEFAULT 0,
  locked_until        timestamptz,
  password_changed_at timestamptz,
  last_login_at       timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER trg_users_touch BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE memberships (
  user_id      text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  tenant_id    text NOT NULL REFERENCES tenants(id),
  role         text NOT NULL CHECK (role IN ('owner','admin','developer','finance','support','read_only','auditor')),
  refund_limit bigint,                    -- support role: max refund amount (minor units)
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, tenant_id)
);
CREATE INDEX ON memberships (tenant_id);

CREATE TABLE user_invitations (
  token_hash  bytea PRIMARY KEY,
  user_id     text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  tenant_id   text NOT NULL REFERENCES tenants(id),
  expires_at  timestamptz NOT NULL,
  used_at     timestamptz,
  created_by  text,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_sessions (
  id_hash       bytea PRIMARY KEY,          -- SHA-256 of the opaque cookie value
  user_id       text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  tenant_id     text REFERENCES tenants(id),
  environment   text NOT NULL DEFAULT 'test' CHECK (environment IN ('test','live')),
  csrf_hash     bytea NOT NULL,
  mfa_verified  boolean NOT NULL DEFAULT false,
  reauth_at     timestamptz,
  ip            inet,
  user_agent    text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_seen_at  timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  revoked_at    timestamptz
);
CREATE INDEX ON user_sessions (user_id);
CREATE INDEX ON user_sessions (expires_at);

CREATE TABLE api_keys (
  id            text PRIMARY KEY,           -- key_... (API object id)
  lookup_id     text NOT NULL UNIQUE,       -- public key-id part embedded in the key string
  tenant_id     text NOT NULL REFERENCES tenants(id),
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  kind          text NOT NULL CHECK (kind IN ('secret','restricted','publishable')),
  name          text NOT NULL,
  display       text NOT NULL,              -- e.g. sk_test_…a1b2 (never the secret)
  verifier      bytea NOT NULL,             -- HMAC-SHA256(pepper, secret), never the secret
  scopes        text[] NOT NULL,
  ip_allowlist  cidr[],
  expires_at    timestamptz,
  revoked_at    timestamptz,
  rolled_to     text,
  last_used_at  timestamptz,
  created_by    text,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON api_keys (tenant_id, environment);

-- ===================== Vault =====================
CREATE TABLE data_keys (
  tenant_id   text NOT NULL REFERENCES tenants(id),
  version     int  NOT NULL,
  wrapped_dek bytea NOT NULL,
  kek_id      text NOT NULL,
  status      text NOT NULL CHECK (status IN ('active','retiring','destroyed')),
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, version)
);
CREATE UNIQUE INDEX data_keys_one_active ON data_keys (tenant_id) WHERE status = 'active';

CREATE TABLE secrets (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL,
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  owner_type   text NOT NULL CHECK (owner_type IN ('connection','webhook_endpoint','tenant')),
  owner_id     text NOT NULL,
  field_name   text NOT NULL,
  version      int  NOT NULL,
  dek_version  int  NOT NULL,
  nonce        bytea NOT NULL,
  ciphertext   bytea NOT NULL,
  status       text NOT NULL CHECK (status IN ('active','previous','destroyed')),
  valid_until  timestamptz,                 -- for 'previous' during overlap
  created_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (owner_type, owner_id, field_name, version),
  FOREIGN KEY (tenant_id, dek_version) REFERENCES data_keys(tenant_id, version)
);
CREATE INDEX ON secrets (owner_type, owner_id, status);
CREATE INDEX ON secrets (tenant_id, dek_version) WHERE status <> 'destroyed';

-- ===================== Providers =====================
CREATE TABLE provider_connections (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL REFERENCES tenants(id),
  environment    text NOT NULL CHECK (environment IN ('test','live')),
  adapter_code   text NOT NULL,
  display_name   text NOT NULL,
  status         text NOT NULL CHECK (status IN ('active','disabled_for_new_payments','disabled')),
  enabled_methods jsonb NOT NULL,           -- {"upi": ["intent","qr"], "card": []}
  currencies     char(3)[] NOT NULL,
  limits         jsonb NOT NULL DEFAULT '{}',
  fees           jsonb NOT NULL DEFAULT '[]',
  settings       jsonb NOT NULL DEFAULT '{}',
  maintenance    jsonb NOT NULL DEFAULT '[]',
  routing_order  int NOT NULL DEFAULT 0,
  allow_experimental boolean NOT NULL DEFAULT false,
  credential_fingerprint text,
  credentials_status text NOT NULL DEFAULT 'unknown' CHECK (credentials_status IN ('unknown','valid','invalid')),
  credentials_checked_at timestamptz,
  disabled_at    timestamptz,
  config_version int NOT NULL DEFAULT 1,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, environment, id)
);
CREATE INDEX ON provider_connections (tenant_id, environment, status);
CREATE TRIGGER trg_connections_touch BEFORE UPDATE ON provider_connections FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE connection_health (
  connection_id text NOT NULL REFERENCES provider_connections(id) ON DELETE CASCADE,
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  method        text NOT NULL,
  breaker_state text NOT NULL CHECK (breaker_state IN ('closed','half_open','open','forced_open','forced_closed','degraded')),
  override      text CHECK (override IN ('forced_open','forced_closed')),
  opened_at     timestamptz,
  open_count    int NOT NULL DEFAULT 0,
  window_stats  jsonb NOT NULL,
  updated_by    text,                         -- replica id that wrote the snapshot
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (connection_id, method)
);

-- ===================== Customers =====================
CREATE TABLE customers (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL CHECK (environment IN ('test','live')),
  reference   text,
  name_enc    bytea, email_enc bytea, phone_enc bytea,
  email_hash  bytea,                          -- tenant-salted HMAC for lookup
  phone_hash  bytea,
  metadata    jsonb NOT NULL DEFAULT '{}',
  anonymised_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, environment, reference)
);
CREATE INDEX ON customers (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON customers (tenant_id, environment, email_hash) WHERE email_hash IS NOT NULL;
CREATE TRIGGER trg_customers_touch BEFORE UPDATE ON customers FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE payment_method_tokens (
  id             text PRIMARY KEY,
  tenant_id      text NOT NULL,
  environment    text NOT NULL CHECK (environment IN ('test','live')),
  customer_id    text REFERENCES customers(id),
  connection_id  text NOT NULL REFERENCES provider_connections(id),
  type           text NOT NULL,
  provider_token_enc bytea NOT NULL,
  token_kind     text NOT NULL CHECK (token_kind IN ('provider_token','network_token','paymesh_vault')),
  portable       boolean NOT NULL DEFAULT false,
  display        jsonb NOT NULL,             -- brand, last4, expiry, issuer_country; never PAN
  status         text NOT NULL DEFAULT 'active' CHECK (status IN ('active','detached','expired')),
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON payment_method_tokens (customer_id) WHERE status = 'active';

-- ===================== Payments =====================
CREATE TABLE payments (
  id               text NOT NULL,
  tenant_id        text NOT NULL,
  environment      text NOT NULL CHECK (environment IN ('test','live')),
  order_id         text NOT NULL,
  amount           bigint NOT NULL CHECK (amount > 0),
  currency         char(3) NOT NULL,
  amount_capturable bigint NOT NULL DEFAULT 0,
  amount_captured  bigint NOT NULL DEFAULT 0,
  amount_refunded  bigint NOT NULL DEFAULT 0,
  amount_refund_pending bigint NOT NULL DEFAULT 0,
  status           text NOT NULL CHECK (status IN ('created','requires_review','requires_customer_action',
                     'processing','authorized','succeeded','failed','cancelled','expired')),
  outcome_uncertain boolean NOT NULL DEFAULT false,
  late_success     boolean NOT NULL DEFAULT false,
  duplicate_detected boolean NOT NULL DEFAULT false,
  expired_unconfirmed boolean NOT NULL DEFAULT false,  -- 03 §3.10 expired_without_confirmation
  capture_method   text NOT NULL CHECK (capture_method IN ('automatic','manual')),
  method_type      text,
  method_options   jsonb,                      -- payment_method object (no PAN; VPA stored encrypted below)
  method_pii_enc   bytea,                      -- encrypted VPA / phone entered for the method
  customer_id      text,
  mandate_id       text,
  mandate_role     text CHECK (mandate_role IN ('setup','execution')),
  token_id         text,
  checkout_session_id text,
  current_attempt_id text,
  selected_connection_id text,
  routing_policy_id text,
  routing_override jsonb,
  attempt_count    int NOT NULL DEFAULT 0,
  next_action      jsonb,
  failure_code     text,
  failure_message  text,
  cancellation_reason text,
  risk             jsonb,
  description      text,
  statement_descriptor text,
  return_url       text,
  cancel_url       text,
  setup_future_usage text,
  channel          text,
  details_enc      bytea,                      -- billing/shipping address, browser_info (encrypted)
  expires_at       timestamptz NOT NULL,
  next_expiry_check_at timestamptz,            -- expiry job schedule (NULL = at expires_at)
  metadata         jsonb NOT NULL DEFAULT '{}',
  version          int NOT NULL DEFAULT 1,     -- also the outbox per-object sequence
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id, created_at),
  CHECK (amount_captured <= amount),
  CHECK (amount_refunded + amount_refund_pending <= amount_captured)
) PARTITION BY RANGE (created_at);
CREATE TABLE payments_default PARTITION OF payments DEFAULT;
SELECT pm_ensure_partitions('payments', 3);

-- Uniqueness on (tenant, env, order_id) and id lookup without created_at (partitioned table).
CREATE TABLE payment_order_ids (
  tenant_id text NOT NULL, environment text NOT NULL, order_id text NOT NULL,
  payment_id text NOT NULL,
  PRIMARY KEY (tenant_id, environment, order_id)
);
CREATE TABLE payment_index (
  payment_id  text PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  created_at  timestamptz NOT NULL
);
CREATE INDEX ON payments (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON payments (id);
CREATE INDEX ON payments (tenant_id, environment, order_id);
CREATE INDEX ON payments (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX ON payments (tenant_id, environment, status) WHERE status IN ('processing','requires_customer_action','authorized','requires_review');
CREATE INDEX payments_expiry_due ON payments ((coalesce(next_expiry_check_at, expires_at)))
  WHERE status IN ('requires_customer_action','processing','created','requires_review','authorized');
CREATE INDEX ON payments (tenant_id, outcome_uncertain) WHERE outcome_uncertain;

-- Immutable amount/currency (03 invariant).
CREATE FUNCTION payments_immutable_amount() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.amount <> OLD.amount OR NEW.currency <> OLD.currency THEN
    RAISE EXCEPTION 'payment amount/currency are immutable';
  END IF;
  IF NEW.tenant_id <> OLD.tenant_id OR NEW.environment <> OLD.environment THEN
    RAISE EXCEPTION 'payment tenant/environment are immutable';
  END IF;
  NEW.updated_at := now();
  RETURN NEW;
END $$;
CREATE TRIGGER trg_payments_immutable BEFORE UPDATE ON payments
  FOR EACH ROW EXECUTE FUNCTION payments_immutable_amount();

CREATE TABLE payment_attempts (
  id                 text PRIMARY KEY,
  payment_id         text NOT NULL,
  tenant_id          text NOT NULL,
  environment        text NOT NULL CHECK (environment IN ('test','live')),
  sequence           int  NOT NULL,
  connection_id      text NOT NULL REFERENCES provider_connections(id),
  adapter_code       text NOT NULL,
  adapter_version    text NOT NULL,
  routing_decision_id text NOT NULL,
  provider_reference text NOT NULL,
  provider_payment_id text,
  provider_order_id  text,
  amount             bigint NOT NULL CHECK (amount > 0),
  currency           char(3) NOT NULL,
  method_type        text,
  flow               text,
  status             text NOT NULL CHECK (status IN ('initialized','request_sent','requires_action','processing',
                       'authorized','succeeded','failed','cancelled','expired','unknown')),
  reached_provider   text NOT NULL DEFAULT 'no' CHECK (reached_provider IN ('no','yes','maybe')),
  reached_customer   boolean NOT NULL DEFAULT false,
  customer_acted     boolean NOT NULL DEFAULT false,
  failure_category   text,
  failure_code       text,
  failure_code_provider text,
  failure_message    text,
  failover_reason    text,
  duplicate_capture  boolean NOT NULL DEFAULT false,
  late_success       boolean NOT NULL DEFAULT false,
  amount_authorized  bigint NOT NULL DEFAULT 0,
  amount_captured    bigint NOT NULL DEFAULT 0,
  capture_before     timestamptz,
  provider_fee       bigint,
  provider_tax       bigint,
  method_details     jsonb,
  next_action        jsonb,
  provider_status_raw text,
  rrn text, utr text, arn text,
  latency_ms         int,
  status_check_count int NOT NULL DEFAULT 0,
  next_status_check_at timestamptz,
  not_found_count    int NOT NULL DEFAULT 0,       -- consecutive not-found inquiry answers (06 §6.9.4)
  first_not_found_at timestamptz,
  manual_review      boolean NOT NULL DEFAULT false, -- unknown past the 7-day schedule
  last_observation_at timestamptz,
  last_observation_seq bigint NOT NULL DEFAULT 0,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  request_sent_at    timestamptz,
  completed_at       timestamptz,
  UNIQUE (payment_id, sequence),
  UNIQUE (connection_id, provider_reference)
);
CREATE UNIQUE INDEX one_primary_success_per_payment
  ON payment_attempts (payment_id) WHERE status = 'succeeded' AND NOT duplicate_capture;
CREATE INDEX ON payment_attempts (next_status_check_at) WHERE status IN ('unknown','request_sent','processing','requires_action','authorized');
CREATE INDEX ON payment_attempts (connection_id, provider_payment_id);
CREATE INDEX ON payment_attempts (connection_id, provider_order_id);
CREATE INDEX ON payment_attempts (payment_id);
CREATE TRIGGER trg_attempts_touch BEFORE UPDATE ON payment_attempts FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE attempt_observations (            -- append-only history
  id           bigserial PRIMARY KEY,
  tenant_id    text NOT NULL,
  environment  text NOT NULL,
  attempt_id   text NOT NULL REFERENCES payment_attempts(id),
  source       text NOT NULL,
  state        text NOT NULL,
  applied      boolean NOT NULL,
  reason       text,
  provider_status_raw text,
  failure_code text,
  observed_at  timestamptz NOT NULL,
  received_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON attempt_observations (attempt_id, id);

CREATE TABLE operations (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL,
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  kind         text NOT NULL,
  target_id    text NOT NULL,                  -- attempt / refund / mandate id
  payment_id   text,
  connection_id text NOT NULL,
  provider_idempotency_key text,
  request_hash bytea NOT NULL,
  payload_enc  bytea,                          -- encrypted inputs needed to resume after a crash
  status       text NOT NULL CHECK (status IN ('pending','sent','succeeded','failed','unknown')),
  attempts     int NOT NULL DEFAULT 0,
  reached      text NOT NULL DEFAULT 'no' CHECK (reached IN ('no','yes','maybe')),
  last_error   text,
  result       jsonb,
  sent_at      timestamptz,
  completed_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON operations (status, created_at) WHERE status IN ('pending','sent','unknown');
CREATE INDEX ON operations (target_id);
CREATE TRIGGER trg_operations_touch BEFORE UPDATE ON operations FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE routing_policies (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL CHECK (environment IN ('test','live')),
  name        text NOT NULL,
  description text,
  draft       jsonb,                           -- latest saved (not yet activated) document
  active_version int,
  is_default  boolean NOT NULL DEFAULT false,
  archived_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX routing_policies_one_default ON routing_policies (tenant_id, environment) WHERE is_default;
CREATE TRIGGER trg_policies_touch BEFORE UPDATE ON routing_policies FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
CREATE TABLE routing_policy_versions (
  policy_id   text NOT NULL REFERENCES routing_policies(id),
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  version     int NOT NULL,
  document    jsonb NOT NULL,
  document_sha256 bytea NOT NULL,
  created_by  text NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (policy_id, version)
);
CREATE TABLE routing_decisions (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  payment_id  text NOT NULL,
  policy_id   text, policy_version int,
  inputs      jsonb NOT NULL,     -- redacted, sufficient for replay
  result      jsonb NOT NULL,
  evaluation_ms double precision,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON routing_decisions (payment_id);
CREATE TABLE routing_counters (
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  connection_id text NOT NULL, day date NOT NULL,
  count bigint NOT NULL DEFAULT 0, amount bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (connection_id, day)
);
CREATE TABLE sticky_routes (
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  customer_id   text NOT NULL,
  method_type   text NOT NULL,
  connection_id text NOT NULL,
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, environment, customer_id, method_type)
);

-- ===================== Risk =====================
CREATE TABLE risk_rule_sets (
  tenant_id   text NOT NULL,
  environment text NOT NULL CHECK (environment IN ('test','live')),
  version     int NOT NULL,
  document    jsonb NOT NULL,
  updated_by  text,
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, environment, version)
);
CREATE TABLE blocklists (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL CHECK (environment IN ('test','live')),
  name        text NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('vpa','email','email_domain','phone','ip','card_bin','customer_id','country','card_fingerprint')),
  description text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, environment, name)
);
CREATE TABLE blocklist_entries (
  id          bigserial PRIMARY KEY,
  list_id     text NOT NULL REFERENCES blocklists(id) ON DELETE CASCADE,
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  value       text NOT NULL,
  value_cidr  cidr,                            -- for kind = ip
  note        text,
  expires_at  timestamptz,
  created_by  text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (list_id, value)
);
CREATE INDEX ON blocklist_entries USING gist (value_cidr inet_ops) WHERE value_cidr IS NOT NULL;
CREATE TABLE velocity_events (
  id          bigserial PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  dimension   text NOT NULL,
  key_hash    text NOT NULL,                  -- peppered hash, never the raw value
  amount      bigint NOT NULL,
  currency    char(3) NOT NULL,
  at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON velocity_events (tenant_id, environment, dimension, key_hash, at);
CREATE INDEX ON velocity_events (at);

-- ===================== Refunds, mandates, disputes =====================
CREATE TABLE refunds (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  payment_id    text NOT NULL,
  attempt_id    text NOT NULL REFERENCES payment_attempts(id),
  connection_id text NOT NULL,
  amount        bigint NOT NULL CHECK (amount > 0),
  currency      char(3) NOT NULL,
  status        text NOT NULL CHECK (status IN ('pending','processing','succeeded','failed','unknown','cancelled')),
  reason        text,
  refund_reference text,
  provider_reference text NOT NULL,
  provider_refund_id text,
  provider_status_raw text,
  speed_requested text, speed_processed text,
  origin        text NOT NULL DEFAULT 'merchant' CHECK (origin IN ('merchant','provider_auto','duplicate_auto')),
  reversed      boolean NOT NULL DEFAULT false,
  arn text, utr text, rrn text,
  failure_code  text,
  failure_message text,
  status_check_count int NOT NULL DEFAULT 0,
  next_status_check_at timestamptz,
  not_found_count int NOT NULL DEFAULT 0,
  first_not_found_at timestamptz,
  manual_review boolean NOT NULL DEFAULT false,
  metadata      jsonb NOT NULL DEFAULT '{}',
  version       int NOT NULL DEFAULT 1,
  created_by    text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  completed_at  timestamptz,
  UNIQUE (tenant_id, environment, refund_reference),
  UNIQUE (connection_id, provider_reference)
);
CREATE INDEX ON refunds (payment_id);
CREATE INDEX ON refunds (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON refunds (next_status_check_at) WHERE status IN ('pending','processing','unknown');
CREATE INDEX ON refunds (connection_id, provider_refund_id);
CREATE TRIGGER trg_refunds_touch BEFORE UPDATE ON refunds FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE mandates (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL, environment text NOT NULL CHECK (environment IN ('test','live')),
  customer_id   text NOT NULL,
  connection_id text NOT NULL,
  method_type   text NOT NULL,
  method        jsonb NOT NULL DEFAULT '{}',
  status        text NOT NULL CHECK (status IN ('created','requires_customer_action','pending_confirmation','active','paused','revoked','expired','failed')),
  amount_rule   text NOT NULL CHECK (amount_rule IN ('max','fixed')),
  max_amount    bigint NOT NULL CHECK (max_amount > 0),
  currency      char(3) NOT NULL,
  frequency     text NOT NULL,
  start_at timestamptz, end_at timestamptz,
  provider_reference text NOT NULL,
  provider_mandate_id text,
  setup_payment_id text,
  next_action   jsonb,
  return_url    text,
  failure_code  text,
  failure_message text,
  status_check_count int NOT NULL DEFAULT 0,
  next_status_check_at timestamptz,
  metadata      jsonb NOT NULL DEFAULT '{}',
  version       int NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (connection_id, provider_reference)
);
CREATE INDEX ON mandates (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON mandates (connection_id, provider_mandate_id);
CREATE INDEX ON mandates (next_status_check_at) WHERE status IN ('created','requires_customer_action','pending_confirmation');
CREATE TRIGGER trg_mandates_touch BEFORE UPDATE ON mandates FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE disputes (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL, environment text NOT NULL CHECK (environment IN ('test','live')),
  payment_id    text NOT NULL, attempt_id text NOT NULL,
  connection_id text NOT NULL,
  provider_dispute_id text NOT NULL,
  amount bigint NOT NULL, currency char(3) NOT NULL,
  reason text NOT NULL, network_reason_code text,
  status text NOT NULL,
  provider_status_raw text,
  evidence_due_by timestamptz,
  evidence_submitted_at timestamptz,
  evidence     jsonb,
  closed_at    timestamptz,
  metadata     jsonb NOT NULL DEFAULT '{}',
  version      int NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (connection_id, provider_dispute_id)
);
CREATE INDEX ON disputes (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON disputes (payment_id);
CREATE TRIGGER trg_disputes_touch BEFORE UPDATE ON disputes FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

-- ===================== Checkout sessions and payment links =====================
CREATE TABLE checkout_sessions (
  id              text PRIMARY KEY,
  tenant_id       text NOT NULL,
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  status          text NOT NULL CHECK (status IN ('open','complete','expired','cancelled')),
  amount          bigint NOT NULL CHECK (amount > 0),
  currency        char(3) NOT NULL,
  order_id        text NOT NULL,
  allowed_methods text[] NOT NULL,
  method_order    text[] NOT NULL,
  customer_id     text,
  customer_enc    bytea,                       -- prefill email/phone (encrypted)
  description     text,
  return_url      text,
  cancel_url      text,
  ui              jsonb NOT NULL DEFAULT '{}',
  client_secret_hash bytea NOT NULL,
  payment_id      text,
  payment_link_id text,
  capture_method  text NOT NULL DEFAULT 'automatic',
  metadata        jsonb NOT NULL DEFAULT '{}',
  expires_at      timestamptz NOT NULL,
  completed_at    timestamptz,
  version         int NOT NULL DEFAULT 1,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON checkout_sessions (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON checkout_sessions (expires_at) WHERE status = 'open';
CREATE TRIGGER trg_sessions_touch BEFORE UPDATE ON checkout_sessions FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE payment_links (
  id            text PRIMARY KEY,
  tenant_id     text NOT NULL,
  environment   text NOT NULL CHECK (environment IN ('test','live')),
  token         text NOT NULL UNIQUE,          -- unguessable URL component
  status        text NOT NULL CHECK (status IN ('active','inactive','expired','completed')),
  amount        bigint NOT NULL CHECK (amount > 0),
  currency      char(3) NOT NULL,
  description   text,
  allowed_methods text[],
  max_uses      int,
  uses          int NOT NULL DEFAULT 0,
  customer_notify jsonb,
  return_url    text,
  metadata      jsonb NOT NULL DEFAULT '{}',
  expires_at    timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON payment_links (tenant_id, environment, created_at DESC, id DESC);
CREATE TRIGGER trg_links_touch BEFORE UPDATE ON payment_links FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

-- ===================== Webhooks and outbox =====================
CREATE TABLE inbound_webhooks (
  id            bigserial PRIMARY KEY,
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  connection_id text NOT NULL,
  dedupe_key    text NOT NULL,
  event_type    text,
  provider_event_id text,
  payload_enc   bytea,
  headers_enc   bytea,
  status        text NOT NULL CHECK (status IN ('received','processed','ignored','failed')),
  attempts      int NOT NULL DEFAULT 0,
  last_error    text,
  received_at   timestamptz NOT NULL DEFAULT now(),
  processed_at  timestamptz,
  UNIQUE (connection_id, dedupe_key)
);
CREATE INDEX ON inbound_webhooks (status, received_at) WHERE status IN ('received','failed');
CREATE INDEX ON inbound_webhooks (received_at);

CREATE TABLE outbox_events (
  id            text PRIMARY KEY,          -- evt_...
  tenant_id     text NOT NULL, environment text NOT NULL,
  type          text NOT NULL,
  object_type   text NOT NULL, object_id text NOT NULL,
  sequence      bigint NOT NULL,
  payload       jsonb NOT NULL,            -- canonical (version-neutral) representation
  previous_attributes jsonb,
  extra         jsonb,                     -- e.g. data.attempt for payment.attempt_failed
  trace_context text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  dispatched_at timestamptz,
  claimed_until timestamptz,
  UNIQUE (object_id, type, sequence)
);
CREATE INDEX ON outbox_events (created_at) WHERE dispatched_at IS NULL;
CREATE INDEX ON outbox_events (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON outbox_events (tenant_id, environment, type, created_at DESC);
CREATE INDEX ON outbox_events (object_id);

CREATE TABLE webhook_endpoints (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL, environment text NOT NULL CHECK (environment IN ('test','live')),
  url         text NOT NULL,
  description text,
  events      text[] NOT NULL,
  api_version text NOT NULL,
  status      text NOT NULL CHECK (status IN ('active','paused','disabled')),
  disabled_reason text,
  max_concurrency int NOT NULL DEFAULT 10,
  last_success_at timestamptz,
  failing_since timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON webhook_endpoints (tenant_id, environment);
CREATE TRIGGER trg_endpoints_touch BEFORE UPDATE ON webhook_endpoints FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();

CREATE TABLE webhook_deliveries (
  id           bigserial PRIMARY KEY,
  tenant_id    text NOT NULL,
  environment  text NOT NULL,
  endpoint_id  text NOT NULL REFERENCES webhook_endpoints(id) ON DELETE CASCADE,
  event_id     text NOT NULL,
  status       text NOT NULL CHECK (status IN ('pending','succeeded','failed','dead')),
  attempt_count int NOT NULL DEFAULT 0,
  next_attempt_at timestamptz,
  claimed_until timestamptz,
  last_status_code int,
  last_error   text,
  last_response_excerpt text,
  last_duration_ms int,
  last_attempt_at timestamptz,
  delivered_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (endpoint_id, event_id)
);
CREATE INDEX ON webhook_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX ON webhook_deliveries (endpoint_id, created_at DESC);
CREATE INDEX ON webhook_deliveries (event_id);

CREATE TABLE webhook_delivery_attempts (
  id           bigserial PRIMARY KEY,
  delivery_id  bigint NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
  tenant_id    text NOT NULL,
  environment  text NOT NULL,
  attempt      int NOT NULL,
  status_code  int,
  error        text,
  response_excerpt text,
  duration_ms  int,
  manual       boolean NOT NULL DEFAULT false,
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON webhook_delivery_attempts (delivery_id, id);

-- ===================== Idempotency, jobs =====================
CREATE TABLE idempotency_records (
  tenant_id    text NOT NULL, environment text NOT NULL,
  key          text NOT NULL,
  request_hash bytea NOT NULL,
  method       text NOT NULL, path text NOT NULL,
  state        text NOT NULL CHECK (state IN ('in_progress','completed')),
  response_status int,
  response_body jsonb,
  resource_id  text,
  locked_until timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, environment, key)
);
CREATE INDEX ON idempotency_records (expires_at);

CREATE TABLE jobs (
  id          bigserial PRIMARY KEY,
  kind        text NOT NULL,
  tenant_id   text,
  environment text,
  payload     jsonb NOT NULL,
  run_at      timestamptz NOT NULL,
  attempts    int NOT NULL DEFAULT 0,
  max_attempts int NOT NULL DEFAULT 20,
  claimed_by  text, claimed_until timestamptz,
  last_error  text,
  failed_at   timestamptz,                    -- exhausted attempts (dead letter)
  unique_key  text UNIQUE,                    -- prevents duplicate scheduling
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON jobs (run_at) WHERE failed_at IS NULL;
CREATE INDEX ON jobs (kind, failed_at);
-- Claim: SELECT ... WHERE run_at <= now() AND failed_at IS NULL AND
--        (claimed_until IS NULL OR claimed_until < now()) ORDER BY run_at LIMIT n FOR UPDATE SKIP LOCKED

-- ===================== Files, reconciliation, exports =====================
CREATE TABLE files (
  id text PRIMARY KEY, tenant_id text NOT NULL, environment text NOT NULL,
  sha256 bytea NOT NULL, size_bytes bigint NOT NULL,
  purpose text NOT NULL CHECK (purpose IN ('reconciliation','dispute_evidence','export')),
  filename text, content_type text,
  storage_ref text NOT NULL,
  encrypted boolean NOT NULL DEFAULT true,
  uploaded_by text, created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz,
  UNIQUE (tenant_id, environment, sha256, purpose)
);
CREATE TABLE reconciliation_runs (
  id text PRIMARY KEY, tenant_id text NOT NULL, environment text NOT NULL,
  connection_id text NOT NULL, source text NOT NULL CHECK (source IN ('provider_api','file')), file_id text,
  period_start date NOT NULL, period_end date NOT NULL,
  status text NOT NULL CHECK (status IN ('pending','running','completed','failed')),
  summary jsonb, error text,
  created_by text,
  created_at timestamptz NOT NULL DEFAULT now(), started_at timestamptz, completed_at timestamptz
);
CREATE INDEX ON reconciliation_runs (tenant_id, environment, created_at DESC);
CREATE TABLE recon_records (
  id bigserial PRIMARY KEY,
  tenant_id text NOT NULL, environment text NOT NULL, connection_id text NOT NULL,
  source text NOT NULL, source_key text NOT NULL,
  kind text NOT NULL,
  provider_reference text, provider_payment_id text, provider_refund_id text,
  settlement_id text, bank_reference text,
  amount bigint NOT NULL, currency char(3) NOT NULL,
  fee bigint, tax bigint, net bigint,
  status_at_source text,
  occurred_at timestamptz, settled_at timestamptz,
  run_id text,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (connection_id, source, source_key)
);
CREATE INDEX ON recon_records (connection_id, provider_payment_id);
CREATE INDEX ON recon_records (connection_id, provider_reference);
CREATE TABLE reconciliation_items (
  id text PRIMARY KEY,
  tenant_id text NOT NULL, environment text NOT NULL,
  run_id text NOT NULL REFERENCES reconciliation_runs(id),
  outcome text NOT NULL,
  paymesh_object_type text, paymesh_object_id text,
  record_ids bigint[],
  details jsonb NOT NULL,
  amount_difference bigint,
  status text NOT NULL DEFAULT 'open' CHECK (status IN ('open','resolved','auto_resolved')),
  resolution text, resolved_by text, resolved_at timestamptz, note text,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON reconciliation_items (run_id, outcome);
CREATE INDEX ON reconciliation_items (tenant_id, environment, status);

CREATE TABLE exports (
  id          text PRIMARY KEY,
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  objects     text[] NOT NULL,
  format      text NOT NULL CHECK (format IN ('csv','jsonl')),
  period_from timestamptz NOT NULL,
  period_to   timestamptz NOT NULL,
  status      text NOT NULL CHECK (status IN ('pending','running','succeeded','failed','expired')),
  file_id     text,
  row_count   bigint,
  error       text,
  created_by  text,
  created_at  timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz,
  expires_at  timestamptz
);
CREATE INDEX ON exports (tenant_id, environment, created_at DESC);

-- ===================== Analytics, request logs =====================
CREATE TABLE analytics_rollups (
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  granularity   text NOT NULL CHECK (granularity IN ('minute','hour','day')),
  bucket        timestamptz NOT NULL,
  kind          text NOT NULL CHECK (kind IN ('attempt','payment')),
  connection_id text NOT NULL DEFAULT '',
  method        text NOT NULL DEFAULT '',
  currency      char(3) NOT NULL,
  total         bigint NOT NULL DEFAULT 0,
  succeeded     bigint NOT NULL DEFAULT 0,
  failed        bigint NOT NULL DEFAULT 0,
  declined      bigint NOT NULL DEFAULT 0,
  abandoned     bigint NOT NULL DEFAULT 0,
  provider_errors bigint NOT NULL DEFAULT 0,
  failovers     bigint NOT NULL DEFAULT 0,
  amount_succeeded bigint NOT NULL DEFAULT 0,
  fees_estimated bigint NOT NULL DEFAULT 0,
  latency_count bigint NOT NULL DEFAULT 0,
  latency_sum_ms bigint NOT NULL DEFAULT 0,
  latency_hist  bigint[] NOT NULL DEFAULT '{}', -- fixed log-scale buckets (analytics package)
  PRIMARY KEY (tenant_id, environment, granularity, bucket, kind, connection_id, method, currency)
);
CREATE TABLE analytics_cursor (
  name        text PRIMARY KEY,
  last_event_created_at timestamptz NOT NULL,
  last_event_id text NOT NULL
);

CREATE TABLE request_logs (
  id            text PRIMARY KEY,               -- req_...
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  method        text NOT NULL,
  path          text NOT NULL,
  status        int NOT NULL,
  duration_ms   double precision NOT NULL,
  api_key_id    text,
  user_id       text,
  ip            inet,
  idempotency_key text,
  error_code    text,
  object_id     text,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON request_logs (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX ON request_logs (object_id) WHERE object_id IS NOT NULL;

-- ===================== Sandbox provider (simulated provider-side state) =====================
CREATE TABLE sandbox_objects (
  id            text PRIMARY KEY,               -- provider-side id (sbx_pay_..., sbx_rfd_..., sbx_mdt_...)
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  connection_id text NOT NULL,
  kind          text NOT NULL CHECK (kind IN ('payment','refund','mandate','dispute')),
  reference     text NOT NULL,                  -- PayMesh provider_reference (idempotency key)
  parent_id     text,
  amount        bigint NOT NULL,
  currency      char(3) NOT NULL,
  state         text NOT NULL,
  scenario      text NOT NULL,
  data          jsonb NOT NULL DEFAULT '{}',
  visible_at    timestamptz NOT NULL DEFAULT now(),  -- simulates provider visibility delay
  resolve_at    timestamptz,                    -- scheduled automatic transition
  resolve_to    text,
  webhook_pending boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (connection_id, kind, reference)
);
CREATE INDEX ON sandbox_objects (resolve_at) WHERE resolve_at IS NOT NULL;
CREATE INDEX ON sandbox_objects (parent_id);
CREATE TABLE sandbox_clocks (
  tenant_id     text PRIMARY KEY,
  offset_seconds bigint NOT NULL DEFAULT 0,
  updated_at    timestamptz NOT NULL DEFAULT now()
);
-- Webhooks the simulated provider will send (deliver_at is in sandbox time: real time plus the
-- tenant's clock offset).
CREATE TABLE sandbox_webhooks (
  id            bigserial PRIMARY KEY,
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  connection_id text NOT NULL,
  object_id     text NOT NULL,
  body          bytea NOT NULL,
  bad_signature boolean NOT NULL DEFAULT false,
  deliver_at    timestamptz NOT NULL,
  delivered_at  timestamptz,
  attempts      int NOT NULL DEFAULT 0,
  last_error    text,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON sandbox_webhooks (deliver_at) WHERE delivered_at IS NULL;

-- ===================== Licence (Enterprise) =====================
CREATE TABLE licenses (
  id           text PRIMARY KEY,
  payload      jsonb NOT NULL,
  signature    bytea NOT NULL,
  installed_by text,
  installed_at timestamptz NOT NULL DEFAULT now()
);

-- ===================== Audit =====================
CREATE TABLE audit_events (
  seq         bigserial PRIMARY KEY,
  id          text NOT NULL UNIQUE,         -- aud_... (API id)
  tenant_id   text,
  environment text,
  actor_type  text NOT NULL CHECK (actor_type IN ('user','api_key','system')),
  actor_id    text,
  action      text NOT NULL,
  object_type text, object_id text,
  details     jsonb NOT NULL,               -- redacted
  ip          inet,
  request_id  text,
  prev_hash   bytea NOT NULL,
  hash        bytea NOT NULL,               -- sha256(prev_hash || canonical(row))
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON audit_events (tenant_id, created_at DESC);
CREATE INDEX ON audit_events (tenant_id, action, created_at DESC);

-- Append-only enforcement (works whatever the application role is named).
CREATE FUNCTION audit_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'audit_events is append-only';
END $$;
CREATE TRIGGER trg_audit_no_update BEFORE UPDATE OR DELETE ON audit_events
  FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();
CREATE TRIGGER trg_audit_no_truncate BEFORE TRUNCATE ON audit_events
  FOR EACH STATEMENT EXECUTE FUNCTION audit_events_append_only();
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'paymesh_app') THEN
    EXECUTE 'REVOKE UPDATE, DELETE, TRUNCATE ON audit_events FROM paymesh_app';
  END IF;
END $$;

-- ===================== Row-level security =====================
SELECT pm_enable_rls('api_keys', true);
SELECT pm_enable_rls('data_keys', false);
SELECT pm_enable_rls('secrets', true);
SELECT pm_enable_rls('provider_connections', true);
SELECT pm_enable_rls('connection_health', true);
SELECT pm_enable_rls('customers', true);
SELECT pm_enable_rls('payment_method_tokens', true);
SELECT pm_enable_rls('payments', true);
SELECT pm_enable_rls('payment_order_ids', true);
SELECT pm_enable_rls('payment_index', true);
SELECT pm_enable_rls('payment_attempts', true);
SELECT pm_enable_rls('attempt_observations', true);
SELECT pm_enable_rls('operations', true);
SELECT pm_enable_rls('routing_policies', true);
SELECT pm_enable_rls('routing_policy_versions', true);
SELECT pm_enable_rls('routing_decisions', true);
SELECT pm_enable_rls('routing_counters', true);
SELECT pm_enable_rls('sticky_routes', true);
SELECT pm_enable_rls('risk_rule_sets', true);
SELECT pm_enable_rls('blocklists', true);
SELECT pm_enable_rls('blocklist_entries', true);
SELECT pm_enable_rls('velocity_events', true);
SELECT pm_enable_rls('refunds', true);
SELECT pm_enable_rls('mandates', true);
SELECT pm_enable_rls('disputes', true);
SELECT pm_enable_rls('checkout_sessions', true);
SELECT pm_enable_rls('payment_links', true);
SELECT pm_enable_rls('inbound_webhooks', true);
SELECT pm_enable_rls('outbox_events', true);
SELECT pm_enable_rls('webhook_endpoints', true);
SELECT pm_enable_rls('webhook_deliveries', true);
SELECT pm_enable_rls('webhook_delivery_attempts', true);
SELECT pm_enable_rls('idempotency_records', true);
SELECT pm_enable_rls('files', true);
SELECT pm_enable_rls('reconciliation_runs', true);
SELECT pm_enable_rls('recon_records', true);
SELECT pm_enable_rls('reconciliation_items', true);
SELECT pm_enable_rls('exports', true);
SELECT pm_enable_rls('analytics_rollups', true);
SELECT pm_enable_rls('request_logs', true);
SELECT pm_enable_rls('sandbox_objects', true);
SELECT pm_enable_rls('sandbox_webhooks', true);
