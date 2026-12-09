package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
)

// Invitations (09 §9.4). Users are not tenant-owned: one account may belong to several
// tenants. An invitation token is therefore bound to one (user, tenant, role) membership and
// can only ever grant that membership:
//
//   - A new address gets an invited account (no password) with the membership, and its token
//     chooses the password.
//   - An address that already has an account (active, or invited by another tenant) gets a
//     pending invitation and no membership. Accepting it needs the account's current password;
//     the membership is created then. The inviting tenant learns nothing about the account.
//   - A token chooses a password only while the account is invited and has none, so a stale
//     or foreign token can never reset the password of an account in use.

var (
	// ErrInvitationInvalid is every refused acceptance: unknown, used or expired token, too
	// many wrong passwords, or a password that does not open the existing account. One error
	// for all of them, so the answer adds nothing to what the token holder must know. The
	// text keeps "invalid or expired" for callers that match on it.
	ErrInvitationInvalid = errors.New("invitation invalid or expired, or the password does not match the existing account")
	// ErrAlreadyInvited: the address is already a member of the tenant or has a pending
	// invitation to it. One error for both, since a new address becomes a member at once.
	ErrAlreadyInvited = errors.New("already a member of the tenant or invited to it")
)

// maxInviteAttempts is how many wrong passwords one invitation token takes before it stops
// working. Wrong current passwords also count towards the account's sign-in lockout.
const maxInviteAttempts = 5

// Invitation is an invitation to join one tenant with one role.
type Invitation struct {
	Token string // secret of the invitation link; returned once
	// PublicID is the usr_ id the inviting tenant sees until acceptance: the account's id when
	// the invitation created the account, otherwise a fresh one (an existing account's id would
	// tell, through its timestamp, that the address already had an account).
	PublicID    string
	UserID      string
	TenantID    string
	Email       string
	Name        string
	Role        string
	RefundLimit *int64
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// InviteRequest asks to invite an e-mail address to a tenant.
type InviteRequest struct {
	Email     string
	Name      string // as typed by the inviter
	TenantID  string
	Role      string
	CreatedBy string // inviting user or API key id
	TTL       time.Duration
}

// InviteByEmail invites an address to a tenant inside tx and returns the invitation; the
// result has the same shape whether or not the address had an account. It returns
// ErrAlreadyInvited when the address is already a member of the tenant or invited to it.
func InviteByEmail(ctx context.Context, tx db.Tx, req InviteRequest) (*Invitation, error) {
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if !strings.Contains(email, "@") || len(email) > 254 {
		return nil, errors.New("invalid email")
	}
	if !ValidRole(req.Role) {
		return nil, fmt.Errorf("unknown role %q", req.Role)
	}
	spec := invitationSpec{tenantID: req.TenantID, role: req.Role, name: req.Name, by: req.CreatedBy, ttl: req.TTL}
	// A new address: the invitation creates the account and its membership. ON CONFLICT
	// waits for a concurrent invitation of the same address and then finds its account below.
	newID := ids.New(ids.User)
	err := tx.QueryRow(ctx, `INSERT INTO users (id, email, name, status) VALUES ($1,$2,NULLIF($3,''),'invited')
		ON CONFLICT (email) DO NOTHING RETURNING id`, newID, email, req.Name).Scan(&spec.userID)
	switch {
	case err == nil:
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1,$2,$3)`, spec.userID, req.TenantID, req.Role); err != nil {
			return nil, err
		}
		spec.publicID, spec.setsPassword = spec.userID, true
		return createInvitation(ctx, tx, email, spec)
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	// An existing account: a pending invitation only (no membership until its owner accepts).
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&spec.userID); err != nil {
		return nil, err
	}
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships WHERE user_id = $1 AND tenant_id = $2)
		OR EXISTS (SELECT 1 FROM user_invitations WHERE user_id = $1 AND tenant_id = $2 AND used_at IS NULL)`,
		spec.userID, req.TenantID).Scan(&taken); err != nil {
		return nil, err
	}
	if taken {
		return nil, ErrAlreadyInvited
	}
	if spec.setsPassword, err = choosesPassword(ctx, tx, spec.userID, req.TenantID); err != nil {
		return nil, err
	}
	spec.publicID = ids.New(ids.User)
	return createInvitation(ctx, tx, email, spec)
}

// Invite issues a new invitation link for userID's existing membership of tenantID (bootstrap
// and tests; the API invites with InviteByEmail). The token chooses the password only as
// choosesPassword allows.
func Invite(ctx context.Context, tx db.Tx, userID, tenantID, by string, ttl time.Duration) (string, error) {
	spec := invitationSpec{userID: userID, tenantID: tenantID, publicID: userID, by: by, ttl: ttl}
	var email string
	err := tx.QueryRow(ctx, `SELECT u.email, m.role, m.refund_limit FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.user_id = $1 AND m.tenant_id = $2 FOR UPDATE OF u`, userID, tenantID).Scan(&email, &spec.role, &spec.refundLimit)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("the user is not a member of this tenant")
	}
	if err != nil {
		return "", err
	}
	if spec.setsPassword, err = choosesPassword(ctx, tx, userID, tenantID); err != nil {
		return "", err
	}
	inv, err := createInvitation(ctx, tx, email, spec)
	if err != nil {
		return "", err
	}
	return inv.Token, nil
}

// abandoned is true for an account u that was never activated and that no tenant but the one given
// can still activate: no usable password-choosing token of another tenant, and no membership
// elsewhere except those of invitations that ended unused. %s is the tenant, %s maxInviteAttempts.
const abandoned = `(u.status = 'invited' AND u.password_hash IS NULL
	AND NOT EXISTS (SELECT 1 FROM memberships m WHERE m.user_id = u.id AND m.tenant_id <> %[1]s
		AND NOT EXISTS (SELECT 1 FROM user_invitations o WHERE o.user_id = u.id AND o.tenant_id = m.tenant_id AND o.used_at IS NULL))
	AND NOT EXISTS (SELECT 1 FROM user_invitations o WHERE o.user_id = u.id AND o.tenant_id <> %[1]s AND o.sets_password
		AND o.used_at IS NULL AND o.expires_at > now() AND o.failed_attempts < %[2]s))`

// choosesPassword reports whether an invitation of tenantID may choose the password of an existing
// account (locked by the caller): only of an abandoned one. The memberships that other tenants gave
// it in vain end then; their invitations stay listed as expired.
func choosesPassword(ctx context.Context, tx db.Tx, userID, tenantID string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT `+fmt.Sprintf(abandoned, "$2", "$3")+` FROM users u WHERE u.id = $1`, userID, tenantID, maxInviteAttempts).Scan(&ok)
	if err != nil || !ok {
		return false, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM memberships WHERE user_id = $1 AND tenant_id <> $2`, userID, tenantID)
	return err == nil, err
}

type invitationSpec struct {
	userID, tenantID, publicID, role, name, by string
	refundLimit                                *int64
	setsPassword                               bool
	ttl                                        time.Duration
}

func createInvitation(ctx context.Context, tx db.Tx, email string, s invitationSpec) (*Invitation, error) {
	inv := &Invitation{Token: newToken(), PublicID: s.publicID, UserID: s.userID, TenantID: s.tenantID, Email: email,
		Name: s.name, Role: s.role, RefundLimit: s.refundLimit, ExpiresAt: time.Now().Add(s.ttl)}
	err := tx.QueryRow(ctx, `INSERT INTO user_invitations (token_hash, user_id, tenant_id, expires_at, created_by, role, refund_limit,
			name, public_id, sets_password)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,NULLIF($8,''),$9,$10) RETURNING created_at`,
		hashToken(inv.Token), s.userID, s.tenantID, inv.ExpiresAt, s.by, s.role, s.refundLimit, s.name, s.publicID, s.setsPassword).
		Scan(&inv.CreatedAt)
	if err != nil {
		return nil, err
	}
	return inv, nil
}

// AcceptInvite is AcceptInvitationWith without a second factor.
func (u *Users) AcceptInvite(ctx context.Context, token, password string) error {
	return u.AcceptInvitationWith(ctx, token, password, Factor{})
}

// AcceptInvitation is AcceptInvitationWith with an optional TOTP code.
func (u *Users) AcceptInvitation(ctx context.Context, token, password, totp string) error {
	return u.AcceptInvitationWith(ctx, token, password, Factor{TOTP: totp})
}

// AcceptInvitationWith completes an invitation and creates the membership its token is bound to. A
// token that may choose the password activates the invited account with password, which must
// pass the password policy (a *PasswordError otherwise); any other token needs password to be
// the account's current password, and f a second factor when the account has one (an account
// that exists apart from this invitation joins a tenant only with its owner's consent). Every
// other refusal is ErrInvitationInvalid, ErrWeakPassword for a password no account can have,
// an *MFAChallenge when the factor is missing (not counted) or ErrBadMFA when it is wrong. Wrong
// passwords and factors count against the token and the account's sign-in lockout. A refusal about
// a known account is wrapped in an *AuthFailure. Afterwards
// the user's other unused invitations to the same tenant stop working.
func (u *Users) AcceptInvitationWith(ctx context.Context, token, password string, f Factor) error {
	return again(func() error { return u.acceptInvitation(ctx, token, password, f) })
}

func (u *Users) acceptInvitation(ctx context.Context, token, password string, f Factor) error {
	// Checked first and alike for both kinds of token, so it tells the holder nothing.
	if l := len([]rune(password)); l < MinPasswordLength || l > MaxPasswordLength {
		return ErrWeakPassword
	}
	th := hashToken(token)
	// The policy (with its optional network lookup) runs outside the transaction, and only for a
	// token that chooses the password: a current password is verified, not judged.
	var account, email string
	var choosing bool
	err := u.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT u.id, u.email, i.sets_password AND u.status = 'invited' AND u.password_hash IS NULL OR `+fmt.Sprintf(abandoned, "i.tenant_id", "$2")+`
			FROM user_invitations i JOIN users u ON u.id = i.user_id
			WHERE i.token_hash = $1 AND i.used_at IS NULL AND i.expires_at > now() AND i.failed_attempts < $2 AND i.role IS NOT NULL`,
			th, maxInviteAttempts).Scan(&account, &email, &choosing)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if choosing {
		if err := u.CheckNewPassword(ctx, password, email); err != nil {
			return err
		}
	}
	// One Argon2id in every case, before the transaction.
	var newHash string
	var check passwordCheck
	if choosing {
		newHash, err = u.newHash(ctx, password)
	} else {
		check, err = u.checkPassword(ctx, "id = $1", account, password)
	}
	if err != nil {
		return err
	}
	var refusal error
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var userID, tenantID, role string
		var limit *int64
		var setsPassword bool
		err := tx.QueryRow(ctx, `SELECT user_id, tenant_id, role, refund_limit, sets_password FROM user_invitations
			WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now() AND failed_attempts < $2 AND role IS NOT NULL
			FOR UPDATE`, th, maxInviteAttempts).Scan(&userID, &tenantID, &role, &limit, &setsPassword)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvitationInvalid
		}
		if err != nil {
			return err
		}
		var status string
		var hash *string
		var locked *time.Time
		var mfa bool
		if err := tx.QueryRow(ctx, `SELECT status, password_hash, locked_until, mfa_enabled
			FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&status, &hash, &locked, &mfa); err != nil {
			return err
		}
		now := u.now()
		if locked, err = lockedUntil(ctx, tx, userID, locked); err != nil {
			return err
		}
		refuse := func(why error, reason string, countAccount bool) error {
			if _, err := tx.Exec(ctx, `UPDATE user_invitations SET failed_attempts = failed_attempts + 1 WHERE token_hash = $1`, th); err != nil {
				return err
			}
			// Audited like a failed sign-in, in the account's own tenant: the inviting tenant must not
			// learn about an account that exists apart from its invitation.
			home, _, err := loginTenant(ctx, tx, userID)
			if err != nil {
				return err
			}
			fail, err := u.failure(ctx, tx, why, reason, userID, home, countAccount, now)
			if err != nil {
				return err
			}
			refusal = fail
			return nil // commit the counters
		}
		if status == "invited" && hash == nil && !setsPassword {
			// The invitation that could have chosen the password has ended unused since.
			if setsPassword, err = choosesPassword(ctx, tx, userID, tenantID); err != nil {
				return err
			}
		}
		if setsPassword && status == "invited" && hash == nil {
			if newHash == "" {
				return errHashChanged
			}
			tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_pepper_id = $3, status = 'active', password_changed_at = now()
				WHERE id = $1 AND status = 'invited' AND password_hash IS NULL`, userID, newHash, u.pepperID())
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrInvitationInvalid
			}
		} else {
			if isLocked := locked != nil && locked.After(now); isLocked || status != "active" || hash == nil {
				reason := FailBadCredentials
				if isLocked {
					reason = FailLocked
				}
				return refuse(ErrInvitationInvalid, reason, false)
			}
			ok, upgraded, err := check.result(hash)
			if err != nil {
				return err
			}
			if !ok {
				return refuse(ErrInvitationInvalid, FailBadCredentials, true)
			}
			if mfa {
				// As at sign-in: a missing factor is not counted, a wrong one is.
				if f.Empty() {
					chal, err := u.challenge(ctx, tx, userID, purposeInvitation, now)
					if err != nil {
						return err
					}
					refusal = chal
					return nil // commit the stored WebAuthn challenge
				}
				if _, err := u.verifyFactor(ctx, tx, userID, email, purposeInvitation, f, now); errors.Is(err, ErrBadMFA) {
					return refuse(err, MFAFailReason(err), true)
				} else if err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = COALESCE(NULLIF($2::text, ''), password_hash),
				password_pepper_id = CASE WHEN $2::text <> '' THEN $3::text ELSE password_pepper_id END WHERE id = $1`, userID, upgraded, u.pepperID()); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role, refund_limit) VALUES ($1,$2,$3,$4)
			ON CONFLICT (user_id, tenant_id) DO NOTHING`, userID, tenantID, role, limit); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE user_invitations SET used_at = now() WHERE token_hash = $1`, th); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM user_invitations WHERE user_id = $1 AND tenant_id = $2 AND used_at IS NULL`, userID, tenantID)
		return err
	})
	if err == nil && refusal != nil {
		return refusal
	}
	return err
}
