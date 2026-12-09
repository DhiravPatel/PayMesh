-- Forward-only.

-- Reconciliation runs started by a report the provider announced and PayMesh downloaded
-- (internal/recon/reports.go). The new check is added NOT VALID and validated separately, so the
-- table is not locked against writes while existing rows are checked.
ALTER TABLE reconciliation_runs DROP CONSTRAINT reconciliation_runs_origin_check;
ALTER TABLE reconciliation_runs ADD CONSTRAINT reconciliation_runs_origin_check
  CHECK (origin IN ('manual','scheduled','provider_report')) NOT VALID;
ALTER TABLE reconciliation_runs VALIDATE CONSTRAINT reconciliation_runs_origin_check;
