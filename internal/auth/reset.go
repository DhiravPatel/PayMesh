package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/jobs"
	"github.com/paymesh/paymesh/internal/notify"
)

// Password reset (ASVS V2.5). A reset link proves control of the mailbox, which replaces the
// password but never the second factor: an account with one must present it too, and an account
// that lost every factor needs the operator (ResetMFA). Only the token's hash is stored. Asking
// for a link answers alike, and takes the same time, whether or not the address has an account:
// the request only queues a job (with the address sealed), and the worker looks the account up.

const (
	// PasswordResetTTL is how long a reset link works.
	PasswordResetTTL = 30 * time.Minute
	// resetInterval is the shortest time between two links e-mailed to one account.
	resetInterval = 2 * time.Minute
	// maxResetAttempts is how many wrong second factors one link takes before it stops working.
	// They also count towards the account's lockout.
	maxResetAttempts = 5
	// ResetJobKind is the job that sends a reset link.
	ResetJobKind = "auth.password_reset"
)

var (
	// ErrEmailUnavailable: the server cannot send e-mail.
	ErrEmailUnavailable = errors.New("e-mail delivery is not configured on this server")
	// ErrResetInvalid is every refused link: unknown, used, expired or worn out.
	ErrResetInvalid = errors.New("the password reset link is invalid or has expired")
)

type resetJob struct {
	ID     string `json:"id"`
	Sealed string `json:"sealed"` // resetRequest
}

type resetRequest struct {
	Email     string `json:"email"`
	IP        string `json:"ip"`
	UserAgent string `json:"user_agent"`
}

// ResetPurpose is what the sealed request of job id is bound to.
func ResetPurpose(id string) string { return "password-reset-request:" + id }

// RequestPasswordReset queues a reset link for the account of email, if there is one.
func (u *Users) RequestPasswordReset(ctx context.Context, email string) error {
	if !u.Mail.Enabled() {
		return ErrEmailUnavailable
	}
	c := clientOf(ctx)
	raw, err := json.Marshal(resetRequest{Email: strings.ToLower(strings.TrimSpace(email)), IP: c.IP, UserAgent: c.UserAgent})
	if err != nil {
		return err
	}
	idb := make([]byte, 16)
	if _, err := rand.Read(idb); err != nil {
		return err
	}
	id := hex.EncodeToString(idb)
	sealed, err := u.Mail.Sealer.SealGlobal(ctx, ResetPurpose(id), raw)
	if err != nil {
		return fmt.Errorf("seal password reset request: %w", err)
	}
	return u.DB.System(ctx, func(tx db.Tx) error {
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: ResetJobKind, MaxAttempts: 8,
			Payload: resetJob{ID: id, Sealed: base64.StdEncoding.EncodeToString(sealed)}})
	})
}

// Register adds the password reset job to the worker.
func (u *Users) Register(r *jobs.Runner) { r.Handle(ResetJobKind, time.Minute, u.handleReset) }

func (u *Users) handleReset(ctx context.Context, j *jobs.Job) error {
	if !u.Mail.Enabled() {
		return nil // turned off since the request
	}
	var p resetJob
	if err := j.Decode(&p); err != nil {
		return &jobs.Permanent{Err: err}
	}
	blob, err := base64.StdEncoding.DecodeString(p.Sealed)
	if err != nil {
		return &jobs.Permanent{Err: err}
	}
	raw, err := u.Mail.Sealer.OpenGlobal(ctx, ResetPurpose(p.ID), blob)
	if err != nil {
		return err
	}
	var req resetRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &jobs.Permanent{Err: err}
	}
	return u.DB.System(ctx, func(tx db.Tx) error {
		userID, tenantID, err := activeUser(ctx, tx, req.Email)
		if errors.Is(err, ErrUserNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		now := u.now()
		var recent bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM password_resets WHERE user_id = $1 AND created_by IS NULL AND created_at > $2)`,
			userID, now.Add(-resetInterval)).Scan(&recent); err != nil {
			return err
		}
		if recent {
			return nil
		}
		token, expires, err := createReset(ctx, tx, userID, req.IP, "", now)
		if err != nil {
			return err
		}
		if err := u.Mail.PasswordReset(ctx, tx, notify.PasswordReset{To: req.Email, Link: u.Mail.Link(ResetPath(token)), ExpiresAt: expires, IP: req.IP}); err != nil {
			return err
		}
		// Last: it holds the audit chain's lock, and sealing the mail can be a request to Vault.
		_, err = audit.Write(ctx, tx, audit.Event{TenantID: tenantID, ActorType: audit.ActorSystem, Action: "user.password_reset_requested",
			ObjectType: "user", ObjectID: userID, IP: req.IP})
		return err
	})
}

// ResetPath is the dashboard path of a reset link. The token travels in the fragment, which
// browsers send neither to servers nor in Referer headers.
func ResetPath(token string) string {
	return "/dashboard/reset-password#token=" + url.QueryEscape(token)
}

// createReset stores a new reset token for userID. One made by an operator (by) ends earlier unused
// ones. One that anybody can ask for does not: a stranger could keep cancelling the owner's links.
func createReset(ctx context.Context, tx db.Tx, userID, ip, by string, now time.Time) (string, time.Time, error) {
	if by != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE user_id = $1 AND used_at IS NULL`, userID); err != nil {
			return "", time.Time{}, err
		}
	}
	token, expires := newToken(), now.Add(PasswordResetTTL)
	_, err := tx.Exec(ctx, `INSERT INTO password_resets (token_hash, user_id, expires_at, requested_ip, created_by, created_at)
		VALUES ($1,$2,$3,NULLIF($4,'')::inet,NULLIF($5,''),$6)`, hashToken(token), userID, expires, ip, by, now)
	return token, expires, err
}

// PasswordResetLink creates a reset token for an operator to hand over (`paymesh users
// password-reset-link`), for servers without e-mail. The caller records the audit event in tx.
func (u *Users) PasswordResetLink(ctx context.Context, tx db.Tx, email, by string) (token string, expires time.Time, userID, tenantID string, err error) {
	if userID, tenantID, err = activeUser(ctx, tx, email); err != nil {
		return "", time.Time{}, "", "", err
	}
	token, expires, err = createReset(ctx, tx, userID, "", by, u.now())
	return token, expires, userID, tenantID, err
}

// ResetResult describes a completed password reset (for the audit log).
type ResetResult struct {
	UserID, TenantID string
	Method           string // second factor used, "" for none
}

// ResetPassword sets a new password with a reset token (and a second factor when the account
// has one). It ends every session, lifts a lockout, forgets the account's known browsers and
// notifies the owner. Refusals: ErrWeakPassword (a *PasswordError with the policy's reason),
// ErrResetInvalid, an *MFAChallenge when the factor is missing, or an *AuthFailure wrapping
// ErrBadMFA or ErrLocked.
func (u *Users) ResetPassword(ctx context.Context, token, password string, f Factor) (*ResetResult, error) {
	if l := len([]rune(password)); l < MinPasswordLength || l > MaxPasswordLength {
		return nil, ErrWeakPassword
	}
	th := hashToken(token)
	const usable = `r.token_hash = $1 AND r.used_at IS NULL AND r.expires_at > $2 AND r.failed_attempts < $3
		AND u.status = 'active' AND u.password_hash IS NOT NULL`
	now := u.now()
	var email string
	err := u.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT u.email FROM password_resets r JOIN users u ON u.id = r.user_id WHERE `+usable, th, now, maxResetAttempts).Scan(&email)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrResetInvalid
	}
	if err != nil {
		return nil, err
	}
	// The policy (with its optional network lookup) and Argon2id run outside the transaction.
	if err := u.CheckNewPassword(ctx, password, email); err != nil {
		return nil, err
	}
	newHash, err := u.newHash(ctx, password)
	if err != nil {
		return nil, err
	}
	res := &ResetResult{}
	var chal *MFAChallenge
	var fail *AuthFailure
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var mfa bool
		var locked *time.Time
		// The account row is locked first, as every other flow does.
		err := tx.QueryRow(ctx, `SELECT u.id, u.mfa_enabled, u.locked_until FROM users u WHERE u.id = (SELECT user_id FROM password_resets WHERE token_hash = $1) FOR UPDATE`, th).
			Scan(&res.UserID, &mfa, &locked)
		if err == nil {
			var one int
			err = tx.QueryRow(ctx, `SELECT 1 FROM password_resets r JOIN users u ON u.id = r.user_id WHERE `+usable+` FOR UPDATE OF r`, th, now, maxResetAttempts).Scan(&one)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrResetInvalid
		}
		if err != nil {
			return err
		}
		if res.TenantID, _, err = loginTenant(ctx, tx, res.UserID); err != nil {
			return err
		}
		if locked, err = lockedUntil(ctx, tx, res.UserID, locked); err != nil {
			return err
		}
		if mfa {
			if f.Empty() {
				chal, err = u.challenge(ctx, tx, res.UserID, purposeReset, now)
				return err // nil commits the stored WebAuthn challenge
			}
			if locked != nil && locked.After(now) {
				// The lockout also protects the second factor from a stolen mailbox.
				fail = &AuthFailure{Err: ErrLocked, Reason: FailLocked, UserID: res.UserID, TenantID: res.TenantID}
				return nil
			}
			if res.Method, err = u.verifyFactor(ctx, tx, res.UserID, email, purposeReset, f, now); errors.Is(err, ErrBadMFA) {
				if _, err := tx.Exec(ctx, `UPDATE password_resets SET failed_attempts = failed_attempts + 1 WHERE token_hash = $1`, th); err != nil {
					return err
				}
				fail, err = u.failure(ctx, tx, ErrBadMFA, MFAFailReason(err), res.UserID, res.TenantID, true, now)
				return err // nil commits the counters
			} else if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_pepper_id = $3, password_changed_at = now(), must_change_password = false,
			failed_logins = 0, locked_until = NULL WHERE id = $1`, res.UserID, newHash, u.pepperID()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE password_resets SET used_at = $2 WHERE token_hash = $1`, th, now); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM password_resets WHERE user_id = $1 AND used_at IS NULL`,
			`DELETE FROM user_known_devices WHERE user_id = $1`,
			`UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`,
		} {
			if _, err := tx.Exec(ctx, q, res.UserID); err != nil {
				return err
			}
		}
		return u.notice(ctx, tx, res.UserID, email, notify.EventPasswordReset, "")
	})
	switch {
	case err != nil:
		return nil, err
	case fail != nil:
		return nil, fail
	case chal != nil:
		return nil, chal
	}
	return res, nil
}

// purgeRecovery deletes expired challenges and old reset tokens (PurgeSessions runs it).
func purgeRecovery(ctx context.Context, tx db.Tx) error {
	if _, err := tx.Exec(ctx, `DELETE FROM webauthn_challenges WHERE expires_at < now()`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webauthn_login_challenges WHERE expires_at < now()`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE expires_at < now() - interval '1 day'`)
	return err
}
