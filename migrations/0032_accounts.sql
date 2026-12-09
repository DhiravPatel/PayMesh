-- Forward-only.

-- The secret of an authenticator app that is being set up. The one in use keeps working until the
-- new one is confirmed, so a lost app can be replaced.
ALTER TABLE users ADD COLUMN mfa_pending_enc bytea;

-- Someone who was disabled and then removed could never be invited again. Without a membership the
-- account opens nothing.
UPDATE users SET status = 'active' WHERE status = 'disabled' AND password_hash IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM memberships m WHERE m.user_id = users.id);
