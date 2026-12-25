-- Forward-only.
-- When a mandate execution is debited: now, or the later date it was scheduled for. The one debit per
-- frequency period check counts executions by it (created_at before; NULL rows fall back to it).
-- A nullable column without a default: no table rewrite.
ALTER TABLE payments ADD COLUMN IF NOT EXISTS debit_at timestamptz;
