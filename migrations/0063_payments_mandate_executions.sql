-- Forward-only.
-- One debit per frequency period: the check before each mandate debit looks up the mandate's earlier
-- executions in the period. Large installations can build it beforehand (docs/guides/upgrading.md).
CREATE INDEX IF NOT EXISTS payments_mandate_executions ON payments (tenant_id, environment, mandate_id, created_at)
  WHERE mandate_role = 'execution';
