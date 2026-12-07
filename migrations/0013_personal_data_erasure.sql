-- Personal data erasure (09 §9.6). Forward-only.
--
-- 1. Blocklist entries without personal data in clear. Entries of the personal kinds (email,
--    phone, vpa) are matched on value_hash, a keyed HMAC of the normalised value
--    (risk.ListValueHash: HMAC-SHA256 with the deployment secret pepper, bound to tenant,
--    environment and list kind), like the velocity counters. `value` then holds only a masked
--    display form (e.g. `fr***@example.com`, `*******3210`), and becomes empty once a customer
--    with that identifier is erased; the hash stays, so the merchant's fraud block keeps
--    working (legitimate interest).
--
--    No data migration happens here (SQL cannot reach the pepper): rows written before this
--    migration keep their plaintext value and a NULL value_hash, and matching still accepts
--    them. The worker's risk.blocklist_backfill job (risk.BackfillListHashes) hashes and masks
--    them, after which no plaintext is left.
--
--    Masked display values are not unique (two addresses can mask alike), so uniqueness moves
--    to the hash for hashed entries and stays on the value for the other kinds.
ALTER TABLE blocklist_entries ADD COLUMN value_hash bytea;
ALTER TABLE blocklist_entries DROP CONSTRAINT IF EXISTS blocklist_entries_list_id_value_key;
CREATE UNIQUE INDEX blocklist_entries_list_value ON blocklist_entries (list_id, value) WHERE value_hash IS NULL;
CREATE UNIQUE INDEX blocklist_entries_list_hash ON blocklist_entries (list_id, value_hash) WHERE value_hash IS NOT NULL;

-- 2. Lookups a customer erasure makes (DELETE /v1/customers/{id}): the stored idempotent
--    responses of the customer's resources, and its mandates.
CREATE INDEX idempotency_records_resource ON idempotency_records (tenant_id, environment, resource_id) WHERE resource_id IS NOT NULL;
CREATE INDEX mandates_customer ON mandates (tenant_id, environment, customer_id);
