-- Daily routing counters spread over several rows. Forward-only; creates one empty table.
--
-- routing_counters has one row per connection and day. Every payment updated it and kept it
-- locked until its commit, so the payments of one connection ran one at a time. New payments
-- add to a random slot here instead, and a day's total is the sum of both tables: during a
-- rolling upgrade replicas of the previous version still write routing_counters.
CREATE TABLE routing_counter_shards (
  tenant_id     text NOT NULL,
  environment   text NOT NULL,
  day           date NOT NULL,
  connection_id text NOT NULL,
  slot          smallint NOT NULL,
  count         bigint NOT NULL DEFAULT 0,
  amount        bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (tenant_id, environment, day, connection_id, slot)
) WITH (fillfactor = 50);
SELECT pm_enable_rls('routing_counter_shards', true);
