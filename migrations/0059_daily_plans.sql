-- Forward-only.

-- Daily subscription plans. The check is replaced in one statement; plans is small.
ALTER TABLE plans DROP CONSTRAINT IF EXISTS plans_frequency_check,
  ADD CONSTRAINT plans_frequency_check CHECK (frequency IN ('daily','weekly','monthly','quarterly','half_yearly','yearly'));
