-- Forward-only.

-- A customer's personal data as one JSON document (internal/exports/customerdata.go): the answer to
-- a data subject's access request. Stored as an export of the object customer_data in format json.
ALTER TABLE exports DROP CONSTRAINT exports_format_check;
ALTER TABLE exports ADD CONSTRAINT exports_format_check CHECK (format IN ('csv','jsonl','json'));
