-- Forward-only.

-- Days in the account's time zone (internal/analytics). NOT VALID first: checking every existing row
-- must not lock the table for writes.
ALTER TABLE analytics_rollups DROP CONSTRAINT IF EXISTS analytics_rollups_granularity_check;
ALTER TABLE analytics_rollups ADD CONSTRAINT analytics_rollups_granularity_check
  CHECK (granularity IN ('minute','hour','day','local_day')) NOT VALID;
ALTER TABLE analytics_rollups VALIDATE CONSTRAINT analytics_rollups_granularity_check;

-- The invoices export reads issued documents by the time they were issued.
CREATE INDEX invoices_issued ON invoices (tenant_id, environment, issued_at) WHERE status = 'issued';
