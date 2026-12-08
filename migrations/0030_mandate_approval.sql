-- The customer can start the approval of a mandate again until approve_by. Mandates from before
-- have none and end with their provider page, as they did. Forward-only.

ALTER TABLE mandates ADD COLUMN approve_by timestamptz;
