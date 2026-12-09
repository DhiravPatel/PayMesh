-- Tax invoices and credit notes. Forward-only.

-- Tax number and address of a customer, for their invoices.
ALTER TABLE customers ADD COLUMN billing_enc bytea;

-- The last number of each series. The row is locked while a number is given out and a rolled-back
-- document gives it back, so a series has no gaps.
CREATE TABLE invoice_counters (
  tenant_id   text NOT NULL REFERENCES tenants(id),
  environment text NOT NULL CHECK (environment IN ('test','live')),
  series      text NOT NULL,                   -- e.g. INV-2627-
  last        bigint NOT NULL,
  PRIMARY KEY (tenant_id, environment, series)
);
SELECT pm_enable_rls('invoice_counters', true);

CREATE TABLE invoices (
  id           text PRIMARY KEY,
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  kind         text NOT NULL CHECK (kind IN ('invoice','credit_note')),
  status       text NOT NULL CHECK (status IN ('draft','issued')),
  draft_reason text,                           -- what a draft still needs
  number       text,
  title        text,
  issued_at    timestamptz,
  issue_date   date,                           -- in the account's time zone
  payment_id   text NOT NULL,
  order_id     text,
  customer_id  text,
  invoice_id   text REFERENCES invoices(id),   -- the invoice a credit note belongs to
  refund_id    text,
  currency     char(3) NOT NULL,
  amount       bigint NOT NULL CHECK (amount > 0), -- with tax
  taxable_amount bigint NOT NULL DEFAULT 0,
  tax_amount   bigint NOT NULL DEFAULT 0,
  amount_credited bigint NOT NULL DEFAULT 0,
  lines        jsonb NOT NULL DEFAULT '[]',
  taxes        jsonb NOT NULL DEFAULT '[]',
  seller       jsonb NOT NULL DEFAULT '{}',
  place_of_supply text,
  buyer_name_enc    bytea,
  buyer_tax_id_enc  bytea,
  buyer_address_enc bytea,
  reason       text,
  note         text,
  created_by   text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  CHECK (status = 'draft' OR (number IS NOT NULL AND issued_at IS NOT NULL AND issue_date IS NOT NULL)),
  CHECK (amount_credited BETWEEN 0 AND amount),
  CHECK (taxable_amount + tax_amount = amount OR status = 'draft')
);
CREATE UNIQUE INDEX invoices_payment ON invoices (payment_id) WHERE kind = 'invoice';
CREATE UNIQUE INDEX invoices_refund ON invoices (refund_id) WHERE refund_id IS NOT NULL;
CREATE UNIQUE INDEX invoices_number ON invoices (tenant_id, environment, number) WHERE number IS NOT NULL;
CREATE INDEX invoices_list ON invoices (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX invoices_customer ON invoices (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX invoices_credit_notes ON invoices (invoice_id) WHERE invoice_id IS NOT NULL;
SELECT pm_enable_rls('invoices', true);

-- An issued document never changes. Only what was credited is counted on it.
CREATE FUNCTION pm_invoice_issued() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.status = 'issued' AND (TG_OP = 'DELETE' OR
      to_jsonb(NEW) - ARRAY['amount_credited','buyer_name_enc','buyer_tax_id_enc','buyer_address_enc']
        IS DISTINCT FROM to_jsonb(OLD) - ARRAY['amount_credited','buyer_name_enc','buyer_tax_id_enc','buyer_address_enc']) THEN
    RAISE EXCEPTION 'issued invoice % cannot be changed', OLD.id;
  END IF;
  RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
END $$;
CREATE TRIGGER trg_invoices_issued BEFORE UPDATE OR DELETE ON invoices FOR EACH ROW EXECUTE FUNCTION pm_invoice_issued();
