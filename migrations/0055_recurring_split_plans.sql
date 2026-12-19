-- Forward-only.

-- Split plans on subscriptions and payment pages: each payment of a subscription (its debits, and a failed
-- charge the customer pays themselves) and each order of a page takes the plan on, as a payment link's do.
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS transfer_plan jsonb;
ALTER TABLE payment_pages ADD COLUMN IF NOT EXISTS transfer_plan jsonb;
