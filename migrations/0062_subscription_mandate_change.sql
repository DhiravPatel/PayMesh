-- Forward-only.
-- A subscription moving to another mandate: the new one waits here until the customer approves it
-- (until pending_mandate_until), and pending_owns_mandate says whether PayMesh created it for the move.
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS pending_mandate_id text;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS pending_owns_mandate boolean NOT NULL DEFAULT false;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS pending_mandate_until timestamptz;
-- Few rows have one: the index is small and quick to build.
CREATE UNIQUE INDEX IF NOT EXISTS subscriptions_one_per_pending_mandate ON subscriptions (pending_mandate_id)
  WHERE pending_mandate_id IS NOT NULL;
