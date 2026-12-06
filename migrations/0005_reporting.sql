-- Reporting: file contents, reconciliation checkpoints and discrepancy subjects, export options,
-- and the indexes used by analytics rollups and the retention job (spec 08 §8.4–8.12,
-- 14 §14.3, 04 §4.11.8, 15 §15.8). Forward-only.

-- ===================== Files =====================

-- File contents (internal/files). Uploaded and generated files live in PostgreSQL as encrypted
-- chunks (vault field encryption; the AAD binds tenant, environment, file id and chunk number),
-- so a self-hosted install needs no object store: files.storage_ref = 'pg:file_chunks'.
-- There is deliberately no foreign key to files: generated files (exports) stream their chunks
-- before the files row is committed. Chunks of abandoned writes are removed by the retention job.
CREATE TABLE file_chunks (
  file_id     text NOT NULL,
  seq         int  NOT NULL CHECK (seq >= 0),
  tenant_id   text NOT NULL,
  environment text NOT NULL,
  data        bytea NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (file_id, seq)
);
CREATE INDEX ON file_chunks (created_at);
CREATE INDEX ON files (expires_at) WHERE expires_at IS NOT NULL;

-- Uploads stay deduplicated by checksum (08 §8.5: re-importing the same file is a no-op), but
-- generated export files may legitimately have identical contents, so the uniqueness no longer
-- covers purpose 'export'.
DO $$
DECLARE c text;
BEGIN
  FOR c IN SELECT conname FROM pg_constraint WHERE conrelid = 'files'::regclass AND contype = 'u' LOOP
    EXECUTE format('ALTER TABLE files DROP CONSTRAINT %I', c);
  END LOOP;
END $$;
CREATE UNIQUE INDEX files_checksum_dedupe ON files (tenant_id, environment, sha256, purpose) WHERE purpose <> 'export';

-- ===================== Reconciliation =====================

-- checkpoint: resumable progress of a run (provider page cursors, phase); origin distinguishes
-- operator-started runs from the daily/weekly schedule (one scheduled run per period).
ALTER TABLE reconciliation_runs
  ADD COLUMN checkpoint jsonb NOT NULL DEFAULT '{}',
  ADD COLUMN origin text NOT NULL DEFAULT 'manual' CHECK (origin IN ('manual','scheduled'));
CREATE UNIQUE INDEX reconciliation_runs_scheduled_period
  ON reconciliation_runs (connection_id, period_start, period_end) WHERE origin = 'scheduled';
CREATE INDEX ON reconciliation_runs (connection_id, status);

-- state: normalized attempt/refund state reported by the source (status_at_source keeps the raw
-- provider status).
ALTER TABLE recon_records
  ADD COLUMN state text,
  ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX ON recon_records (run_id);
CREATE INDEX ON recon_records (connection_id, provider_refund_id) WHERE provider_refund_id IS NOT NULL;
CREATE INDEX ON recon_records (connection_id, settlement_id) WHERE settlement_id IS NOT NULL;
CREATE INDEX ON recon_records (created_at);

-- subject identifies what an item is about (a provider record or a PayMesh attempt), so a later
-- run (weekly re-run, report lag) supersedes the open item of an earlier run instead of
-- duplicating it in the discrepancy queue.
ALTER TABLE reconciliation_items ADD COLUMN subject text;
CREATE INDEX ON reconciliation_items (tenant_id, environment, subject) WHERE status = 'open';
CREATE INDEX ON reconciliation_items (run_id, id);

-- ===================== Exports =====================

ALTER TABLE exports
  ADD COLUMN filters jsonb NOT NULL DEFAULT '{}',
  ADD COLUMN include_pii boolean NOT NULL DEFAULT false;
CREATE INDEX ON exports (expires_at) WHERE status = 'succeeded';

-- ===================== Analytics and retention =====================

-- Incremental rollups read attempts in (completed_at, id) order from analytics_cursor.
-- unknown counts ended attempts that passed through the unknown state (unknown outcome rate,
-- 14 §14.3.1).
ALTER TABLE analytics_rollups ADD COLUMN unknown bigint NOT NULL DEFAULT 0;
CREATE INDEX payment_attempts_completed ON payment_attempts (completed_at, id) WHERE completed_at IS NOT NULL;
CREATE INDEX ON analytics_rollups (granularity, bucket);
CREATE INDEX ON request_logs (created_at);
CREATE INDEX ON sandbox_webhooks (created_at);

-- ===================== Row-level security =====================
SELECT pm_enable_rls('file_chunks', true);
