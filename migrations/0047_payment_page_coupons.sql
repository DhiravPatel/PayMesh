-- Forward-only.

-- Discount codes on payment pages (internal/checkout/pagecoupon.go). A coupon says where it can be used;
-- the coupons made before were for subscriptions only.
ALTER TABLE coupons ADD COLUMN applies_to text[] NOT NULL DEFAULT '{subscriptions}',
  ADD CONSTRAINT coupons_applies_to_check CHECK (cardinality(applies_to) > 0 AND applies_to <@ ARRAY['subscriptions','payment_pages']::text[]);

-- Whether a page asks for a discount code.
ALTER TABLE payment_pages ADD COLUMN allow_coupons boolean NOT NULL DEFAULT false;

-- The coupon of an order and what it took off. The order's amount is after the discount.
ALTER TABLE payment_page_orders ADD COLUMN coupon_id text REFERENCES coupons(id),
  ADD COLUMN discount bigint NOT NULL DEFAULT 0 CHECK (discount >= 0);
CREATE INDEX payment_page_orders_coupon_reserved ON payment_page_orders (tenant_id, environment, coupon_id) WHERE reserved AND coupon_id IS NOT NULL;
