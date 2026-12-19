-- Forward-only.

-- The ledger of transfers (internal/transfers/entries.go): one entry when a transfer reaches its recipient
-- and one for every amount taken back, also when that was done in the provider's dashboard. A recipient's
-- statement is the sum of its entries. Entries are only added, at the time PayMesh recorded the movement,
-- so the total of a period that is over never changes.
CREATE TABLE transfer_entries (
  id           text PRIMARY KEY,                    -- xfe_...
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  recipient_id text NOT NULL REFERENCES transfer_recipients(id),
  transfer_id  text NOT NULL REFERENCES transfers(id),
  payment_id   text NOT NULL,
  type         text NOT NULL CHECK (type IN ('transfer','reversal')),
  -- The reversal made through PayMesh; NULL for one made at the provider. No foreign key: creating it would
  -- lock transfer_reversals after transfers, a deadlock with a reversal being recorded (it locks them the
  -- other way round), which fails the upgrade. Reversals are never deleted.
  reversal_id  text,
  amount       bigint NOT NULL,                     -- to the recipient; negative when taken back
  currency     char(3) NOT NULL,
  created_at   timestamptz NOT NULL,
  CHECK ((type = 'transfer') = (amount > 0) AND amount <> 0)
);
CREATE UNIQUE INDEX transfer_entries_once ON transfer_entries (transfer_id) WHERE type = 'transfer';
CREATE INDEX transfer_entries_transfer ON transfer_entries (transfer_id);
CREATE INDEX transfer_entries_recipient ON transfer_entries (tenant_id, environment, recipient_id, created_at DESC, id DESC);
CREATE INDEX transfer_entries_list ON transfer_entries (tenant_id, environment, created_at DESC, id DESC);
SELECT pm_enable_rls('transfer_entries', true);

-- An entry id for a time: ULID-shaped, so ids sort by time and exports can be bounded by them.
CREATE FUNCTION pm_transfer_entry_id(at timestamptz) RETURNS text LANGUAGE sql VOLATILE AS $$
  SELECT 'xfe_' || string_agg(substr('0123456789ABCDEFGHJKMNPQRSTVWXYZ',
      ((floor(extract(epoch FROM at) * 1000)::bigint >> (5 * i)) & 31)::int + 1, 1), '' ORDER BY i DESC)
    || upper(substr(replace(gen_random_uuid()::text, '-', ''), 1, 12)) || upper(substr(replace(gen_random_uuid()::text, '-', ''), 1, 4))
  FROM generate_series(0, 9) i
$$;

-- Writing the entries in the database covers every way a transfer changes, also by a replica of the
-- previous version during a rolling upgrade. What is missing is computed from the entries there are, so a
-- change seen twice adds nothing; the transfer's row is locked by the update itself.
--
-- The amounts follow amount_reversed alone; reversal_id says whose they are. amount_reversed may run ahead of
-- PayMesh's reversals (a read counted one whose answer was lost) and behind them (one made after a reversal
-- in the dashboard raises it only by the difference, until the provider's total is read). So an entry written
-- ahead is named once its reversal has succeeded, and what is still missing of a reversal that succeeded is
-- the first part of the next amount taken back: a reversal's entries may be several.
CREATE FUNCTION pm_transfer_entries() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  at   timestamptz := clock_timestamp();
  rest bigint;
  part bigint;
  v    record;
BEGIN
  IF NEW.status NOT IN ('processed','partially_reversed','reversed') THEN
    RETURN NULL;
  END IF;
  INSERT INTO transfer_entries (id, tenant_id, environment, recipient_id, transfer_id, payment_id, type, amount, currency, created_at)
  VALUES (pm_transfer_entry_id(at), NEW.tenant_id, NEW.environment, NEW.recipient_id, NEW.id, NEW.payment_id, 'transfer', NEW.amount, NEW.currency, at)
  ON CONFLICT (transfer_id) WHERE type = 'transfer' DO NOTHING;
  IF NEW.amount_reversed = 0 THEN
    RETURN NULL;
  END IF;
  -- Entries written before their reversal succeeded. Not those older than the reversal (with a minute for
  -- clocks that differ): they are of the dashboard.
  FOR v IN SELECT r.id, r.amount, r.created_at FROM transfer_reversals r WHERE r.transfer_id = NEW.id AND r.status = 'succeeded'
      AND NOT EXISTS (SELECT 1 FROM transfer_entries e WHERE e.transfer_id = NEW.id AND e.reversal_id = r.id) ORDER BY r.created_at, r.id LOOP
    UPDATE transfer_entries SET reversal_id = v.id WHERE id = (SELECT e.id FROM transfer_entries e WHERE e.transfer_id = NEW.id
      AND e.type = 'reversal' AND e.reversal_id IS NULL AND e.amount = -v.amount AND e.created_at >= v.created_at - interval '1 minute'
      ORDER BY e.created_at, e.id LIMIT 1);
  END LOOP;
  SELECT NEW.amount_reversed + coalesce(sum(amount), 0) INTO rest FROM transfer_entries WHERE transfer_id = NEW.id AND type = 'reversal';
  IF rest <= 0 THEN
    RETURN NULL;
  END IF;
  -- First what is missing of the reversals that succeeded, then those still being made (an entry of their
  -- amount, named later), then the dashboard's.
  FOR v IN SELECT r.id, r.status = 'succeeded' AS made, r.amount + coalesce((SELECT sum(e.amount) FROM transfer_entries e
        WHERE e.transfer_id = NEW.id AND e.reversal_id = r.id), 0)::bigint AS missing
      FROM transfer_reversals r WHERE r.transfer_id = NEW.id AND r.status IN ('succeeded','creating')
      UNION ALL SELECT NULL, NULL, NULL ORDER BY made DESC NULLS LAST, id LOOP
    part := CASE WHEN v.id IS NULL THEN rest WHEN v.made THEN least(v.missing, rest) WHEN v.missing <= rest THEN v.missing ELSE 0 END;
    CONTINUE WHEN part <= 0;
    at := greatest(clock_timestamp(), at + interval '1 microsecond');
    INSERT INTO transfer_entries (id, tenant_id, environment, recipient_id, transfer_id, payment_id, type, reversal_id, amount, currency, created_at)
    VALUES (pm_transfer_entry_id(at), NEW.tenant_id, NEW.environment, NEW.recipient_id, NEW.id, NEW.payment_id, 'reversal',
      CASE WHEN v.made THEN v.id END, -part, NEW.currency, at);
    rest := rest - part;
  END LOOP;
  RETURN NULL;
END $$;
-- Before the past is read: creating it blocks changes to transfers until this migration commits.
CREATE TRIGGER trg_transfers_entries AFTER INSERT OR UPDATE OF status, amount_reversed ON transfers
  FOR EACH ROW EXECUTE FUNCTION pm_transfer_entries();

-- The past: transfers at the time they were processed, PayMesh's reversals at their last change (their
-- success), and what was taken back at the provider at the transfer's last change.
INSERT INTO transfer_entries (id, tenant_id, environment, recipient_id, transfer_id, payment_id, type, amount, currency, created_at)
SELECT pm_transfer_entry_id(coalesce(t.processed_at, t.updated_at)), t.tenant_id, t.environment, t.recipient_id, t.id, t.payment_id,
  'transfer', t.amount, t.currency, coalesce(t.processed_at, t.updated_at)
FROM transfers t WHERE t.status IN ('processed','partially_reversed','reversed');
INSERT INTO transfer_entries (id, tenant_id, environment, recipient_id, transfer_id, payment_id, type, reversal_id, amount, currency, created_at)
SELECT pm_transfer_entry_id(v.updated_at), t.tenant_id, t.environment, t.recipient_id, t.id, t.payment_id,
  'reversal', v.id, -v.amount, t.currency, v.updated_at
FROM transfer_reversals v JOIN transfers t ON t.id = v.transfer_id
WHERE v.status = 'succeeded' AND t.status IN ('partially_reversed','reversed');
INSERT INTO transfer_entries (id, tenant_id, environment, recipient_id, transfer_id, payment_id, type, amount, currency, created_at)
SELECT pm_transfer_entry_id(x.updated_at), x.tenant_id, x.environment, x.recipient_id, x.id, x.payment_id,
  'reversal', x.taken - x.amount_reversed, x.currency, x.updated_at
FROM (SELECT t.*, coalesce((SELECT sum(v.amount) FROM transfer_reversals v WHERE v.transfer_id = t.id AND v.status = 'succeeded'), 0)::bigint AS taken
  FROM transfers t WHERE t.status IN ('partially_reversed','reversed')) x
WHERE x.amount_reversed > x.taken;
