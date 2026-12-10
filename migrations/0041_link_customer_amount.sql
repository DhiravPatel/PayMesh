-- Forward-only.

-- Payment links where the customer chooses the amount (internal/checkout/linkpay.go): `amount` is the
-- suggestion, within optional bounds, with up to four preset amounts on the page.
ALTER TABLE payment_links
  ADD COLUMN amount_type text NOT NULL DEFAULT 'fixed' CHECK (amount_type IN ('fixed','customer_choice')),
  ADD COLUMN min_amount  bigint CHECK (min_amount > 0),
  ADD COLUMN max_amount  bigint CHECK (max_amount > 0),
  ADD COLUMN presets     bigint[],
  ADD CONSTRAINT payment_links_choice_check CHECK (
    amount_type = 'customer_choice'
    OR (min_amount IS NULL AND max_amount IS NULL AND presets IS NULL)),
  ADD CONSTRAINT payment_links_choice_partial_check CHECK (amount_type = 'fixed' OR NOT accept_partial),
  ADD CONSTRAINT payment_links_choice_bounds_check CHECK (
    min_amount IS NULL OR max_amount IS NULL OR min_amount <= max_amount);
