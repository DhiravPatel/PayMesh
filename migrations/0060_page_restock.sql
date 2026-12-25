-- Forward-only.

-- How many of an order line were put back into the item's stock (POST /v1/payment_page_orders/{id}/restock).
ALTER TABLE payment_page_order_lines ADD COLUMN IF NOT EXISTS restocked int NOT NULL DEFAULT 0;
ALTER TABLE payment_page_order_lines DROP CONSTRAINT IF EXISTS payment_page_order_lines_restocked;
ALTER TABLE payment_page_order_lines ADD CONSTRAINT payment_page_order_lines_restocked CHECK (restocked >= 0 AND restocked <= quantity);
