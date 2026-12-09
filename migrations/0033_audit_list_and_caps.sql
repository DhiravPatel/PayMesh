-- Forward-only.

-- The audit log of one tenant, newest first. Building an index blocks writes to its table, here
-- every audited change: large installations build it beforehand (docs/guides/upgrading.md).
CREATE INDEX IF NOT EXISTS audit_events_tenant_seq ON audit_events (tenant_id, seq DESC);

-- daily_amount caps compare amounts of one currency. A table of its own, because replicas of the
-- previous version still write routing_counter_shards during a rolling upgrade.
CREATE TABLE routing_currency_counters (
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  day           date NOT NULL,
  connection_id text NOT NULL,
  currency      char(3) NOT NULL,
  slot          smallint NOT NULL,
  count         bigint NOT NULL DEFAULT 0,
  amount        bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (tenant_id, environment, day, connection_id, currency, slot)
) WITH (fillfactor = 50);
SELECT pm_enable_rls('routing_currency_counters', true);

-- Lets an editor notice that somebody else saved the draft.
ALTER TABLE routing_policies ADD COLUMN draft_version int NOT NULL DEFAULT 1;
