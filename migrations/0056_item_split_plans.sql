-- Forward-only.

-- An item of a payment page can have a split plan of its own, used for its part of an order in place of the
-- page's.
ALTER TABLE payment_page_items ADD COLUMN IF NOT EXISTS transfer_plan jsonb;
