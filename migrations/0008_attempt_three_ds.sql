-- 3-D Secure re-attempt after an authentication_required soft decline (06 §6.9.5, 10 §10.3).
-- Forward-only.
--
-- three_ds_requested: the attempt was sent with CreatePaymentRequest.RequestThreeDS.
-- reattempt_reason:   why a same-connection re-attempt exists. It is deliberately separate from
--                     failover_reason: a 3DS re-attempt is not a failover, so it must not count
--                     in failover budgets, analytics or events, which key on failover_reason.
-- Both are written once when the attempt is created; existing rows keep the defaults.
ALTER TABLE payment_attempts
  ADD COLUMN three_ds_requested boolean NOT NULL DEFAULT false,
  ADD COLUMN reattempt_reason   text CHECK (reattempt_reason IN ('authentication_required')),
  ADD CONSTRAINT payment_attempts_reattempt_not_failover CHECK (reattempt_reason IS NULL OR failover_reason IS NULL);
