-- Forward-only.

-- A portal link can let the customer change their own contact and billing details. Off unless the merchant asks for
-- it when creating the link: the customer's e-mail address may be how the merchant's own app signs them in.
ALTER TABLE customer_portal_sessions ADD COLUMN IF NOT EXISTS allow_details_update boolean NOT NULL DEFAULT false;
