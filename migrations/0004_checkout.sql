-- Checkout sessions and payment links (13 §13.4). Forward-only. The tables themselves are in
-- 0001_init.sql (RLS already enabled and forced there); this adds what the checkout service
-- needs on top.

-- Payment link notification contacts: customer_notify keeps the masked values shown in the
-- API; the original email/phone is encrypted with the tenant data key (vault field encryption,
-- AAD = table/id/column) for the notifier.
ALTER TABLE payment_links ADD COLUMN customer_notify_enc bytea;

-- The session hook and the expiry job look up payments by session; payment-link sessions are
-- listed per link.
CREATE INDEX payments_checkout_session_idx ON payments (tenant_id, environment, checkout_session_id)
  WHERE checkout_session_id IS NOT NULL;
CREATE INDEX checkout_sessions_payment_link_idx ON checkout_sessions (tenant_id, environment, payment_link_id)
  WHERE payment_link_id IS NOT NULL;
