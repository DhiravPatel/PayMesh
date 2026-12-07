-- Invitations bound to one membership (09 §9.4). Forward-only.
--
-- An invitation token grants exactly one (user, tenant, role) membership. It chooses the
-- password only of an account that this tenant's invitation created and that was never
-- activated; for any other account (active, or invited by another tenant) accepting needs the
-- account's current password, and the membership is created only then.
--
--   role             the role the invitation grants on acceptance.
--   refund_limit     the support role's per-refund maximum for that membership (minor units).
--   name             the name the inviter typed, shown to the inviting tenant instead of the
--                    profile of an account that already existed.
--   public_id        the usr_ id the inviting tenant sees until acceptance: the account's own id
--                    when this invitation created it, otherwise a fresh one, so the answer does
--                    not tell whether (or since when) the address had an account.
--   sets_password    the token may choose the password (see above).
--   failed_attempts  wrong passwords given with this token; it stops working after 5.
--
-- Existing rows: role and refund_limit come from the membership the earlier flow created with
-- every invitation, and public_id is the user id. Of the tenants that invited a never-activated
-- account, only the first keeps a password-choosing token; memberships that later tenants added
-- to such an account become pending invitations again (their rows stay), so no token can open an
-- account that belongs to another tenant's invitation.
ALTER TABLE user_invitations
  ADD COLUMN role text CHECK (role IN ('owner','admin','developer','finance','support','read_only','auditor')),
  ADD COLUMN refund_limit bigint CHECK (refund_limit >= 0),
  ADD COLUMN name text,
  ADD COLUMN public_id text,
  ADD COLUMN sets_password boolean NOT NULL DEFAULT false,
  ADD COLUMN failed_attempts integer NOT NULL DEFAULT 0;

UPDATE user_invitations i SET role = m.role, refund_limit = m.refund_limit
  FROM memberships m WHERE m.user_id = i.user_id AND m.tenant_id = i.tenant_id;

UPDATE user_invitations SET public_id = user_id;
ALTER TABLE user_invitations ALTER COLUMN public_id SET NOT NULL;

UPDATE user_invitations i SET sets_password = true
  FROM users u
  WHERE u.id = i.user_id AND u.status = 'invited' AND u.password_hash IS NULL AND i.used_at IS NULL
    AND i.tenant_id = (SELECT f.tenant_id FROM user_invitations f WHERE f.user_id = i.user_id
                       ORDER BY f.created_at, f.token_hash LIMIT 1);

DELETE FROM memberships m USING users u
  WHERE u.id = m.user_id AND u.status = 'invited' AND u.password_hash IS NULL
    AND m.tenant_id <> (SELECT f.tenant_id FROM user_invitations f WHERE f.user_id = u.id
                        ORDER BY f.created_at, f.token_hash LIMIT 1)
    AND EXISTS (SELECT 1 FROM user_invitations i WHERE i.user_id = m.user_id AND i.tenant_id = m.tenant_id
                AND i.used_at IS NULL AND i.role IS NOT NULL);

CREATE INDEX ON user_invitations (user_id);
CREATE INDEX ON user_invitations (tenant_id, public_id);
