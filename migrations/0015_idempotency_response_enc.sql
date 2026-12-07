-- Encrypted idempotency replays (09 §9.2, ASVS V6.1.1). Forward-only.
--
-- A stored response is replayed verbatim for the retention period (30 days by default), and
-- responses can carry customer data (name, e-mail, phone, addresses). response_enc holds the
-- response encrypted with the tenant's data key (field encryption, AAD bound to the tenant,
-- environment, key and column); response_body is then NULL. Rows written before this
-- migration keep their plaintext body until they expire.
ALTER TABLE idempotency_records ADD COLUMN response_enc bytea;
