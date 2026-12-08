-- Payouts (settlements) of every provider connection. Forward-only.

CREATE TABLE IF NOT EXISTS settlements (
  id              text PRIMARY KEY,          -- stl_ + hash of connection and provider id
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  connection_id   text NOT NULL REFERENCES provider_connections(id) ON DELETE CASCADE,
  provider_settlement_id text NOT NULL,
  source          text NOT NULL,             -- recon_records.source of the payout
  state           text NOT NULL CHECK (state IN ('in_transit','paid','failed','unknown')),
  provider_status text NOT NULL DEFAULT '',
  currency        char(3) NOT NULL,
  gross bigint, refunds bigint, chargebacks bigint, fees bigint, tax bigint, -- NULL: the provider listed no transactions
  net             bigint NOT NULL,
  item_count      int NOT NULL DEFAULT 0,
  utr             text,
  settled_at      timestamptz,
  bank_status     text NOT NULL DEFAULT 'unconfirmed' CHECK (bank_status IN ('unconfirmed','received','missing')),
  bank_note       text,
  bank_checked_by text,
  bank_checked_at timestamptz,
  run_id          text,                      -- the run that last read its transactions
  state_at        timestamptz NOT NULL DEFAULT now(), -- since when it has its state
  sort_at         timestamptz NOT NULL,      -- settled_at, or when it was first seen
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (connection_id, provider_settlement_id)
);
CREATE INDEX IF NOT EXISTS settlements_list ON settlements (tenant_id, environment, sort_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS settlements_failed ON settlements (state_at) WHERE state = 'failed';
CREATE INDEX IF NOT EXISTS settlements_created ON settlements (created_at);
CREATE TRIGGER trg_settlements_touch BEFORE UPDATE ON settlements FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('settlements', true);

-- Captured payments of a connection that are in no payout yet.
CREATE INDEX IF NOT EXISTS payment_attempts_captured ON payment_attempts (connection_id, completed_at) WHERE status = 'succeeded';

-- Payouts that reconciliation stored before this table existed. Earlier versions also stored the
-- ledger entry Stripe keeps for a payout, as a second payout record: only 'settlement:' is real.
INSERT INTO settlements (id, tenant_id, environment, connection_id, provider_settlement_id, source, state, provider_status, currency,
    net, utr, settled_at, sort_at, created_at)
SELECT DISTINCT ON (r.connection_id, r.settlement_id)
    'stl_' || substr(encode(sha256(convert_to(r.connection_id || chr(31) || r.settlement_id, 'UTF8')), 'hex'), 1, 32),
    r.tenant_id, r.environment, r.connection_id, r.settlement_id, r.source,
    CASE WHEN lower(r.status_at_source) IN ('processed','paid') THEN 'paid'
         WHEN lower(r.status_at_source) IN ('created','initiated','pending','in_transit','partially_processed') THEN 'in_transit'
         WHEN lower(r.status_at_source) IN ('failed','canceled') THEN 'failed' ELSE 'unknown' END,
    coalesce(r.status_at_source, ''), r.currency, coalesce(r.net, r.amount), r.bank_reference, r.settled_at,
    coalesce(r.settled_at, r.created_at), r.created_at
FROM recon_records r JOIN provider_connections c ON c.id = r.connection_id AND c.tenant_id = r.tenant_id
WHERE r.kind = 'payout' AND r.settlement_id IS NOT NULL AND (r.source <> 'provider_settlement' OR r.source_key LIKE 'settlement:%')
ORDER BY r.connection_id, r.settlement_id, (r.source = 'provider_settlement') DESC, r.id DESC
ON CONFLICT DO NOTHING;
DELETE FROM recon_records WHERE kind = 'payout' AND source = 'provider_settlement' AND source_key LIKE 'item:%';
