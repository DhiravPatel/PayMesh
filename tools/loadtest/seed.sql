-- Fills a throwaway installation with finished payments, spread over the last twelve months, for
-- load tests against a database of realistic size. Events, deliveries and request logs cover
-- their retention periods only, as they do in production.
--
--   psql "$PAYMESH_DATABASE_URL" -v payments=1000000 -f tools/loadtest/seed.sql
--
-- It needs a role that bypasses row-level security, adds everything to the oldest tenant's test
-- environment, and refuses a database that holds live payments. A million payments take about
-- 5 GB and 5 to 15 minutes.
\set ON_ERROR_STOP on
\timing off
SELECT count(*) AS live FROM (SELECT 1 FROM payments WHERE environment = 'live' LIMIT 1) l \gset
\if :live
  \warn 'refusing: this database holds live payments'
  \quit 3
\endif
SET synchronous_commit = off;
SET statement_timeout = 0;
SET client_min_messages = warning;

-- A ULID of time t: ids carry their creation time, which payment lookups rely on.
CREATE FUNCTION pg_temp.ulid(t timestamptz) RETURNS text LANGUAGE sql VOLATILE AS $$
  SELECT string_agg(substr('0123456789ABCDEFGHJKMNPQRSTVWXYZ', 1 + CASE WHEN i < 10
      THEN ((floor(extract(epoch FROM t) * 1000)::bigint >> (5 * (9 - i))) & 31)::int ELSE floor(random() * 32)::int END, 1), '' ORDER BY i)
  FROM generate_series(0, 25) i
$$;

SELECT id AS tenant FROM tenants ORDER BY created_at LIMIT 1 \gset
SELECT id AS connection FROM provider_connections WHERE tenant_id = :'tenant' AND environment = 'test' ORDER BY created_at LIMIT 1 \gset
SELECT pm_create_month_partition('payments', (now() - make_interval(months => m))::date) FROM generate_series(0, 12) m \g /dev/null

\echo customers
CREATE TEMP TABLE c AS SELECT n, 'cus_' || pg_temp.ulid(now() - interval '365 days' + random() * interval '1 day') AS id
  FROM generate_series(1, greatest(:payments / 10, 1)) n;
CREATE INDEX ON c (n);
INSERT INTO customers (id, tenant_id, environment, reference, created_at, updated_at)
  SELECT id, :'tenant', 'test', 'seed_' || id, now() - interval '365 days', now() - interval '1 day' FROM c;

\echo payments
CREATE TEMP TABLE p AS
  SELECT n, 'pay_' || pg_temp.ulid(at) AS id, 'att_' || pg_temp.ulid(at) AS att, 'rtd_' || pg_temp.ulid(at) AS rtd, at,
    CASE WHEN r < 0.85 THEN 'succeeded' WHEN r < 0.97 THEN 'failed' WHEN r < 0.99 THEN 'expired' ELSE 'cancelled' END AS status,
    (100 + floor(random() * 500000))::bigint AS amount, (ARRAY['upi','upi','upi','card','netbanking','wallet'])[1 + floor(random() * 6)::int] AS method,
    CASE WHEN random() < 0.5 THEN 1 + floor(random() * greatest(:payments / 10, 1))::int END AS cus, random() < 0.03 AS refunded
  FROM (SELECT n, random() AS r, now() - interval '1 hour' - random() * interval '364 days' AS at FROM generate_series(1, :payments) n) g;
ANALYZE p;
INSERT INTO payments (id, tenant_id, environment, order_id, amount, currency, amount_captured, amount_refunded, status, capture_method, method_type,
    method_options, customer_id, current_attempt_id, selected_connection_id, attempt_count, risk, channel, details_enc, expires_at, version, created_at, updated_at,
    guest_erased_at)
  SELECT p.id, :'tenant', 'test', 'seed_' || p.n || substr(p.id, 18), amount, 'INR', CASE WHEN status = 'succeeded' THEN amount ELSE 0 END,
    CASE WHEN status = 'succeeded' AND refunded THEN amount ELSE 0 END, status, 'automatic', method, jsonb_build_object('type', method), c.id, att, :'connection', 1,
    '{"score": 0, "outcome": "allow", "duration_ms": 0, "rules_evaluated": 0}', 'api', NULL, at + interval '5 to 15 minutes', 4, at, at + interval '5 seconds', at
  FROM p LEFT JOIN c ON c.n = p.cus ORDER BY at;
INSERT INTO payment_index (payment_id, tenant_id, environment, created_at) SELECT id, :'tenant', 'test', at FROM p ORDER BY at;
INSERT INTO payment_order_ids (tenant_id, environment, order_id, payment_id) SELECT :'tenant', 'test', 'seed_' || n || substr(id, 18), id FROM p ORDER BY at;

\echo attempts
INSERT INTO payment_attempts (id, payment_id, tenant_id, environment, sequence, connection_id, adapter_code, adapter_version, routing_decision_id,
    provider_reference, provider_payment_id, amount, currency, method_type, status, reached_provider, amount_captured, failure_code, latency_ms, created_at,
    updated_at, request_sent_at, completed_at)
  SELECT att, id, :'tenant', 'test', 1, :'connection', 'sandbox', '1.1.0', rtd, att, 'seed_' || substr(att, 5), amount, 'INR', method,
    CASE status WHEN 'succeeded' THEN 'succeeded' ELSE 'failed' END, 'yes', CASE WHEN status = 'succeeded' THEN amount ELSE 0 END,
    CASE WHEN status = 'succeeded' THEN NULL ELSE 'card_declined' END, 300, at, at + interval '5 seconds', at, at + interval '5 seconds'
  FROM p ORDER BY at;
INSERT INTO operations (id, tenant_id, environment, kind, target_id, payment_id, connection_id, provider_idempotency_key, request_hash, status, attempts, reached,
    sent_at, completed_at, created_at, updated_at)
  SELECT 'op_' || substr(att, 5), :'tenant', 'test', 'payment_create', att, id, :'connection', 'pm-op_' || substr(att, 5), sha256(att::bytea), 'succeeded', 1, 'yes',
    at, at, at, at FROM p ORDER BY at;
INSERT INTO routing_decisions (id, tenant_id, environment, payment_id, inputs, result, evaluation_ms, created_at)
  SELECT rtd, :'tenant', 'test', id, jsonb_build_object('context', jsonb_build_object('amount', amount, 'currency', 'INR', 'payment_id', id)),
    jsonb_build_object('id', rtd, 'selected_connection_id', :'connection'::text, 'candidates', '[]'::jsonb), 1, at
  FROM p ORDER BY at;
INSERT INTO attempt_observations (tenant_id, environment, attempt_id, source, state, applied, observed_at, received_at)
  SELECT :'tenant', 'test', att, 'webhook', CASE status WHEN 'succeeded' THEN 'succeeded' ELSE 'failed' END, true, at, at FROM p ORDER BY at;
INSERT INTO refunds (id, tenant_id, environment, payment_id, attempt_id, connection_id, amount, currency, status, provider_reference, provider_refund_id, created_at,
    updated_at, completed_at)
  SELECT 'rfd_' || substr(att, 5), :'tenant', 'test', id, att, :'connection', amount, 'INR', 'succeeded', 'rfd_' || substr(att, 5), 'seed_rfd_' || substr(att, 5),
    at + interval '1 minute', at + interval '1 minute', at + interval '1 minute' FROM p WHERE refunded AND status = 'succeeded' ORDER BY at;

\echo events and logs
SELECT 'whe_' || pg_temp.ulid(now()) AS endpoint \gset
INSERT INTO webhook_endpoints (id, tenant_id, environment, url, events, api_version, status)
  SELECT :'endpoint', id, 'test', 'https://example.com/seed', '{payment.seeded}', api_version, 'paused' FROM tenants WHERE id = :'tenant';
INSERT INTO outbox_events (id, tenant_id, environment, type, object_type, object_id, sequence, payload, created_at, dispatched_at)
  SELECT 'evt_' || pg_temp.ulid(at), :'tenant', 'test', t.type, 'payment', id, t.seq, jsonb_build_object('id', id, 'object', 'payment', 'amount', amount, 'status', status,
    'currency', 'INR', 'metadata', '{}'::jsonb, 'description', repeat('x', 400)), at + t.seq * interval '1 second', at + t.seq * interval '1 second'
  FROM p CROSS JOIN (VALUES ('payment.created', 1), ('payment.processing', 2), ('payment.completed', 3)) t(type, seq) WHERE at > now() - interval '29 days' ORDER BY at;
INSERT INTO webhook_deliveries (tenant_id, environment, endpoint_id, event_id, status, attempt_count, last_status_code, last_duration_ms, last_attempt_at, delivered_at, created_at)
  SELECT :'tenant', 'test', :'endpoint', id, 'succeeded', 1, 200, 50, created_at, created_at, created_at FROM outbox_events
  WHERE payload ->> 'description' LIKE 'xxx%' ORDER BY created_at;
INSERT INTO request_logs (id, tenant_id, environment, method, path, status, duration_ms, object_id, created_at)
  SELECT 'req_' || pg_temp.ulid(at), :'tenant', 'test', 'POST', '/v1/payments', 201, 350, id, at FROM p CROSS JOIN generate_series(1, 3)
  WHERE at > now() - interval '7 days' ORDER BY at;

\echo analyze
VACUUM ANALYZE;
SELECT count(*) AS payments, pg_size_pretty(pg_database_size(current_database())) AS database FROM payments;
