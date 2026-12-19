-- Forward-only.

-- Refunds that take transfers back: a refund created with reverse_transfers reverses each transfer of its
-- payment in proportion, once the refund has succeeded. Its reversals carry the refund's id.
ALTER TABLE transfer_reversals ADD COLUMN IF NOT EXISTS refund_id text;
CREATE INDEX IF NOT EXISTS transfer_reversals_refund ON transfer_reversals (refund_id) WHERE refund_id IS NOT NULL;

CREATE TABLE refund_transfer_reversals (
  refund_id       text PRIMARY KEY,
  tenant_id       text NOT NULL REFERENCES tenants(id),
  environment     text NOT NULL CHECK (environment IN ('test','live')),
  payment_id      text NOT NULL,
  -- pending: waiting for the refund (and for transfers still being made); reversing: its reversals were
  -- stored and are being made; done: every one succeeded; failed: some could not be made (why in
  -- failure_message); skipped: the refund did not succeed.
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','reversing','done','failed','skipped')),
  failure_message text,
  reversal_ids    text[],
  check_at        timestamptz,
  version         int NOT NULL DEFAULT 1,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX refund_transfer_reversals_payment ON refund_transfer_reversals (payment_id);
CREATE INDEX refund_transfer_reversals_check ON refund_transfer_reversals (check_at) WHERE status IN ('pending','reversing');
CREATE TRIGGER trg_refund_transfer_reversals_touch BEFORE UPDATE ON refund_transfer_reversals FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('refund_transfer_reversals', true);
