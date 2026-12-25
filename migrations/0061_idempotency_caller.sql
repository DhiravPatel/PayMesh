-- Forward-only.
-- The API key or user that first sent a request with an Idempotency-Key. Its stored response is
-- replayed only to that caller (or a key rolled from the same key): other callers of the tenant
-- may hold fewer scopes. Records made before this column have none and replay as before.
ALTER TABLE idempotency_records ADD COLUMN IF NOT EXISTS caller text;
