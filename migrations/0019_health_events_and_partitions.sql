-- connection.health_changed events: the breaker state merchants were last told about, the replica
-- that reported it, and when that replica last confirmed it. Replicas have their own breakers, so
-- without this two of them could announce opposite states in turn (internal/healthsync).
ALTER TABLE connection_health
  ADD COLUMN IF NOT EXISTS notified_state text NOT NULL DEFAULT 'closed',
  ADD COLUMN IF NOT EXISTS notified_by text,
  ADD COLUMN IF NOT EXISTS notified_at timestamptz;

-- Monthly partitions of payments were created once, by 0001, for three months; after that every
-- payment would have gone to payments_default. The worker now calls this function
-- (internal/retention, job maintenance.partitions).
--
-- The application role may not create tables (docs/operations/database-roles.md), so the function
-- runs as the schema owner. It takes no names from the caller and looks only in the PayMesh
-- schema. A month that already has rows in payments_default is skipped: its rows stay there.
--
-- The partition is created apart and then attached: attaching lets payments of other months be
-- written meanwhile, where CREATE TABLE ... PARTITION OF locks all of payments. PostgreSQL still
-- locks and scans payments_default, so a large one is refused (it is empty when the job has run
-- since installation).
DO $do$
BEGIN
  EXECUTE format($f$
CREATE FUNCTION pm_create_payment_partitions(months_ahead int) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, %1$I, pg_temp SET lock_timeout = '3s' SET timezone = 'UTC' AS $$
DECLARE
  start_d timestamptz;
  end_d   timestamptz;
  part    text;
  taken   boolean;
  created int := 0;
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('pm_create_payment_partitions'));
  FOR i IN 0..least(months_ahead, 12) LOOP
    start_d := date_trunc('month', now()) + make_interval(months => i);
    end_d := start_d + interval '1 month';
    part := format('payments_y%%sm%%s', to_char(start_d, 'YYYY'), to_char(start_d, 'MM'));
    CONTINUE WHEN to_regclass(format('%%I.%%I', %1$L, part)) IS NOT NULL;
    IF pg_relation_size('%1$I.payments_default') > 256 * 1024 * 1024 THEN
      RAISE EXCEPTION 'payments_default is too large to add partitions while PayMesh is running'
        USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    SELECT EXISTS (SELECT 1 FROM %1$I.payments_default WHERE created_at >= start_d AND created_at < end_d) INTO taken;
    CONTINUE WHEN taken;
    EXECUTE format('CREATE TABLE %%I.%%I (LIKE %%1$I.payments INCLUDING DEFAULTS INCLUDING CONSTRAINTS)', %1$L, part);
    EXECUTE format('ALTER TABLE %%1$I.payments ATTACH PARTITION %%1$I.%%2$I FOR VALUES FROM (%%3$L) TO (%%4$L)', %1$L, part, start_d, end_d);
    created := created + 1;
  END LOOP;
  RETURN created;
END $$
$f$, current_schema());
END $do$;
