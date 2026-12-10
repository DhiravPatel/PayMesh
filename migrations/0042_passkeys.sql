-- Forward-only.

-- Passkeys: WebAuthn credentials registered as discoverable, with user verification, that sign in
-- without a password (internal/auth/passkeys.go). They also remain a second factor like any
-- security key.
ALTER TABLE webauthn_credentials ADD COLUMN passkey boolean NOT NULL DEFAULT false;

-- The passkey a session was opened with (webauthn_credentials.id, no foreign key: removing the
-- passkey revokes its sessions first, internal/auth/mfa.go RemoveSecurityKey).
ALTER TABLE user_sessions ADD COLUMN passkey_id text;

-- Challenges of passkey sign-in. The account is not known until the browser answers, so they
-- belong to no user; each is single use and expires after five minutes. client is the address (or
-- IPv6 /64) that asked: each client keeps only its newest few, and no bound on the whole table
-- lets some clients refuse everyone else's sign-in.
CREATE TABLE webauthn_login_challenges (
  challenge_hash bytea PRIMARY KEY,                 -- SHA-256 of the challenge
  client         text NOT NULL DEFAULT '',
  expires_at     timestamptz NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON webauthn_login_challenges (expires_at);
CREATE INDEX ON webauthn_login_challenges (client, created_at);
