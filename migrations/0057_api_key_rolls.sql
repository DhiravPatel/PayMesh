-- Forward-only.

-- A key and the keys it was rolled from share one refund budget: the walk along rolled_to goes backwards as well as
-- forwards.
CREATE INDEX IF NOT EXISTS api_keys_rolled_to_idx ON api_keys (rolled_to) WHERE rolled_to IS NOT NULL;

-- A batch carries on with the key that replaced its creator only if the roll handed over: it left the old key an
-- overlap (a routine rotation) and the old key was not revoked since. A roll with no overlap, the step for a leaked
-- key, stops the batches of the old key as revoking does. Keys rolled before this migration do not hand over.
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS roll_handover boolean NOT NULL DEFAULT false;
