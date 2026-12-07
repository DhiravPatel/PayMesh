-- Rolling 24-hour refund limits per actor (09 §9.3 "refund limits per day per key", 09 §9.4
-- support "≤ limit"). Forward-only.
--
-- api_keys.daily_refund_limit  most a key may refund over any 24 hours, per currency, in minor
--                              units; NULL (every existing key) means no limit.
--
-- The limits add up refunds by refunds.created_by (the user id or API key id that created
-- them), which every merchant refund already records. The partial index serves that sum
-- (tenant, environment, creator, last 24 hours); refunds PayMesh creates itself (duplicate
-- captures, provider-initiated) have no creator and stay out of it.
ALTER TABLE api_keys
  ADD COLUMN daily_refund_limit bigint CHECK (daily_refund_limit >= 0);

CREATE INDEX refunds_creator_window_idx ON refunds (tenant_id, environment, created_by, created_at)
  WHERE created_by IS NOT NULL;
