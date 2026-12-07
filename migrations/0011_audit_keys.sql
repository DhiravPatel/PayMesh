-- Keyed audit chain (09 §9.4, threat model T23). Forward-only.
--
-- The SHA-256 chain of audit_events can be recomputed by whoever can write the table (its
-- owner can disable the append-only trigger), so a rewritten chain still verified. Each new
-- row now also carries a MAC of its chain hash under the audit key, which is wrapped by the
-- KEK and therefore cannot be used from the database alone (internal/audit/key.go):
--
-- audit_events.mac  0x01 | audit key version (uint32) | HMAC-SHA256(audit key, row hash and seq),
--                   37 bytes. NULL for rows written before this migration ("legacy" rows) or by
--                   a process without the KEK; a later signed row authenticates them.
-- audit_keys        256 random bits per version, wrapped by the KEK like a DEK. Created by the
--                   first signed write; re-wrapped by `paymesh keys rewrap`.
--
-- No data migration: existing rows stay unsigned and verify as legacy rows. Adding a nullable
-- column without a default rewrites nothing; the CHECK is NOT VALID because every existing row
-- is NULL (it applies to every new row).
ALTER TABLE audit_events ADD COLUMN mac bytea;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_mac_len CHECK (mac IS NULL OR octet_length(mac) = 37) NOT VALID;

-- No RLS, like audit_events: the table holds no tenant data, and audit.Write reads it inside
-- tenant-scoped transactions.
CREATE TABLE audit_keys (
  version     int   PRIMARY KEY CHECK (version > 0),
  wrapped_key bytea NOT NULL,
  kek_id      text  NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);

-- Deleting a key makes every row signed with it unverifiable, so keys are never deleted
-- (re-wrapping updates them in place).
CREATE FUNCTION audit_keys_no_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'audit_keys rows are never deleted';
END $$;
CREATE TRIGGER trg_audit_keys_no_delete BEFORE DELETE ON audit_keys
  FOR EACH ROW EXECUTE FUNCTION audit_keys_no_delete();
CREATE TRIGGER trg_audit_keys_no_truncate BEFORE TRUNCATE ON audit_keys
  FOR EACH STATEMENT EXECUTE FUNCTION audit_keys_no_delete();
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'paymesh_app') THEN
    EXECUTE 'REVOKE DELETE, TRUNCATE ON audit_keys FROM paymesh_app';
  END IF;
END $$;
