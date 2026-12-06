-- Lookup keys (spec 09 §9.1.4). Forward-only.
--
-- Customer email/phone lookup hashes (customers.email_hash, phone_hash) were HMACs keyed with
-- the tenant's DEK version 1, so DEK v1 could never be destroyed after a DEK rotation. They now
-- use a dedicated per-tenant lookup key, wrapped by the KEK like a DEK but independent of every
-- DEK version: created on first use, replaced only by an explicit re-index
-- (`paymesh keys reindex-lookups --rotate`). New hashes carry the lookup key version
-- (0x01 | version | HMAC, 37 bytes).
--
-- No data migration happens here (SQL cannot reach the KEK). Existing 32-byte hashes keep
-- matching: searches also try the DEK v1 form while DEK v1 exists. `paymesh keys rotate-dek`
-- re-hashes them under the lookup key before it destroys retired DEKs, and keeps DEK v1 while
-- any remains (`paymesh keys reindex-lookups` does the re-hash alone).
CREATE TABLE lookup_keys (
  tenant_id   text NOT NULL REFERENCES tenants(id),
  version     int  NOT NULL CHECK (version > 0),
  wrapped_key bytea NOT NULL,                -- empty once destroyed
  kek_id      text NOT NULL,
  status      text NOT NULL CHECK (status IN ('active','retiring','destroyed')),
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, version)
);
CREATE UNIQUE INDEX lookup_keys_one_active ON lookup_keys (tenant_id) WHERE status = 'active';
SELECT pm_enable_rls('lookup_keys', false);
