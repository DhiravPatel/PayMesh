package auth

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/webauthn"
)

// Managing second factors. The API requires a recent re-authentication (with the second factor
// when the account has one) before every change here.

// SecurityKey is a registered security key or passkey.
type SecurityKey struct {
	ID         string
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	// BackedUp: a passkey synced by its provider, not bound to one device.
	BackedUp   bool
	Transports []string
	// Passkey: registered as a discoverable credential with user verification; it also signs in
	// without a password (passkeys.go).
	Passkey bool
}

// MFAStatus lists an account's second factors.
type MFAStatus struct {
	TOTPEnabled       bool
	RecoveryCodesLeft int
	SecurityKeys      []SecurityKey
	WebAuthnAvailable bool
}

const securityKeyCols = `id, name, created_at, last_used_at, backed_up, transports, passkey`

// MFAStatus returns the caller's second factors.
func (u *Users) MFAStatus(ctx context.Context, p *Principal) (*MFAStatus, error) {
	st := &MFAStatus{SecurityKeys: []SecurityKey{}, WebAuthnAvailable: u.WebAuthn != nil}
	err := u.DB.System(ctx, func(tx db.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT totp_enabled, (SELECT count(*) FROM mfa_recovery_codes c WHERE c.user_id = users.id AND c.used_at IS NULL)
			FROM users WHERE id = $1`, p.UserID).Scan(&st.TOTPEnabled, &st.RecoveryCodesLeft); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+securityKeyCols+` FROM webauthn_credentials WHERE user_id = $1 ORDER BY created_at, id`, p.UserID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k SecurityKey
			if err := rows.Scan(&k.ID, &k.Name, &k.CreatedAt, &k.LastUsedAt, &k.BackedUp, &k.Transports, &k.Passkey); err != nil {
				return err
			}
			st.SecurityKeys = append(st.SecurityKeys, k)
		}
		return rows.Err()
	})
	return st, err
}

// factorAdded runs after a factor was enrolled in the caller's session: the session counts as
// verified (it just used the factor), and the account's first factor brings recovery codes.
func (u *Users) factorAdded(ctx context.Context, tx db.Tx, p *Principal) ([]string, error) {
	if _, err := tx.Exec(ctx, `UPDATE user_sessions SET mfa_verified = true WHERE id_hash = $1`, p.SessionHash); err != nil {
		return nil, err
	}
	return firstRecoveryCodes(ctx, tx, p.UserID)
}

// factorRemoved updates mfa_enabled after a factor was deleted. Removing the last one is
// refused (ErrFactorRequired, which rolls the caller's transaction back) while a tenant of the
// user requires a second factor for the user's role.
func factorRemoved(ctx context.Context, tx db.Tx, userID string) error {
	on, err := syncMFA(ctx, tx, userID)
	if err != nil || on {
		return err
	}
	req, err := factorRequired(ctx, tx, userID)
	if err != nil {
		return err
	}
	if req {
		return ErrFactorRequired
	}
	return nil
}

// DisableTOTP removes the authenticator app. It returns ErrNoFactor when there is none.
func (u *Users) DisableTOTP(ctx context.Context, p *Principal) error {
	return u.DB.System(ctx, func(tx db.Tx) error {
		// mfa_last_step restarts with the next secret: codes of the deleted one verify nothing.
		tag, err := tx.Exec(ctx, `UPDATE users SET totp_enabled = false, mfa_secret_enc = NULL, mfa_pending_enc = NULL, mfa_last_step = 0 WHERE id = $1 AND totp_enabled`, p.UserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNoFactor
		}
		if err := factorRemoved(ctx, tx, p.UserID); err != nil {
			return err
		}
		return u.notice(ctx, tx, p.UserID, p.Email, notify.EventTOTPDisabled, "")
	})
}

// RegenerateRecoveryCodes replaces the caller's recovery codes and returns the new ones (shown
// once). It returns ErrNoFactor for an account without a second factor.
func (u *Users) RegenerateRecoveryCodes(ctx context.Context, p *Principal) ([]string, error) {
	var codes []string
	err := u.DB.System(ctx, func(tx db.Tx) error {
		var on bool
		if err := tx.QueryRow(ctx, `SELECT mfa_enabled FROM users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&on); err != nil {
			return err
		}
		if !on {
			return ErrNoFactor
		}
		var err error
		if codes, err = replaceRecoveryCodes(ctx, tx, p.UserID); err != nil {
			return err
		}
		return u.notice(ctx, tx, p.UserID, p.Email, notify.EventRecoveryCodesGenerated, "")
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// SecurityKeyOptions starts the registration of a security key: the options for
// navigator.credentials.create, with a stored single-use challenge.
//
// With passkey the authenticator is asked for a discoverable credential with user verification,
// which can then sign in without a password.
func (u *Users) SecurityKeyOptions(ctx context.Context, p *Principal, passkey bool) (*webauthn.CreationOptions, error) {
	if u.WebAuthn == nil {
		return nil, ErrWebAuthnUnavailable
	}
	var out webauthn.CreationOptions
	err := u.DB.System(ctx, func(tx db.Tx) error {
		// The user handle is random, so a security key reveals no PayMesh identifier.
		var handle []byte
		if err := tx.QueryRow(ctx, `UPDATE users SET webauthn_handle = COALESCE(webauthn_handle, $2) WHERE id = $1 RETURNING webauthn_handle`,
			p.UserID, webauthn.NewUserHandle()).Scan(&handle); err != nil {
			return err
		}
		have, err := credentialDescriptors(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		if len(have) >= maxSecurityKeys {
			return ErrTooManyKeys
		}
		ch := webauthn.NewChallenge()
		if err := storeChallenge(ctx, tx, p.UserID, purposeRegister, ch, u.now()); err != nil {
			return err
		}
		user := webauthn.User{Handle: handle, Name: p.Email, DisplayName: p.Email}
		if passkey {
			out = u.WebAuthn.PasskeyCreationOptions(ch, user, have)
		} else {
			out = u.WebAuthn.CreationOptions(ch, user, have)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ValidSecurityKeyName trims a key's label and reports whether it is 1–100 printable characters.
func ValidSecurityKeyName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	n := len([]rune(name))
	return name, n >= 1 && n <= 100 && !strings.ContainsFunc(name, unicode.IsControl)
}

// RegisterSecurityKey verifies the browser's registration response and stores the key. With
// the account's first factor it also returns recovery codes (shown once). A response that does
// not verify, or whose challenge is unknown, used or expired, is ErrBadRegistration.
//
// A passkey must have verified the user and must not be reported as non-discoverable, or the
// registration is ErrNotPasskey (the key can be added as a plain security key instead).
func (u *Users) RegisterSecurityKey(ctx context.Context, p *Principal, name string, resp *webauthn.RegistrationResponse, passkey bool) (*SecurityKey, []string, error) {
	if u.WebAuthn == nil {
		return nil, nil, ErrWebAuthnUnavailable
	}
	ch, ok := clientDataChallenge(resp.Response.ClientDataJSON)
	if !ok {
		return nil, nil, ErrBadRegistration
	}
	now := u.now()
	// The challenge is spent in its own transaction, so a response that fails cannot be retried.
	err := u.DB.System(ctx, func(tx db.Tx) (err error) {
		ok, err = consumeChallenge(ctx, tx, p.UserID, purposeRegister, ch, now)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, ErrBadRegistration
	}
	cred, err := u.WebAuthn.VerifyRegistration(resp, ch)
	if err != nil {
		u.log().Info("security key registration refused", "user_id", p.UserID, "error", err)
		return nil, nil, ErrBadRegistration
	}
	if passkey && (!cred.UserVerified || !resp.Discoverable()) {
		u.log().Info("passkey registration refused", "user_id", p.UserID, "user_verified", cred.UserVerified, "discoverable", resp.Discoverable())
		return nil, nil, ErrNotPasskey
	}
	key := &SecurityKey{ID: ids.New(ids.SecurityKey), Name: name, BackedUp: cred.BackedUp, Transports: cred.Transports, Passkey: passkey}
	if key.Transports == nil {
		key.Transports = []string{}
	}
	var codes []string
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var n int
		// Locks the account row, so two registrations cannot both pass the limit.
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM webauthn_credentials c WHERE c.user_id = users.id) FROM users WHERE id = $1 FOR UPDATE`,
			p.UserID).Scan(&n); err != nil {
			return err
		}
		if n >= maxSecurityKeys {
			return ErrTooManyKeys
		}
		if err := tx.QueryRow(ctx, `INSERT INTO webauthn_credentials (id, user_id, credential_id, public_key, algorithm, sign_count, aaguid, transports,
				backup_eligible, backed_up, name, created_at, passkey)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING created_at`, key.ID, p.UserID, cred.ID, cred.PublicKey, cred.Algorithm,
			int64(cred.SignCount), cred.AAGUID, key.Transports, cred.BackupEligible, cred.BackedUp, name, now, passkey).Scan(&key.CreatedAt); err != nil {
			if db.IsUniqueViolation(err) {
				return ErrKeyRegistered
			}
			return err
		}
		if _, err := syncMFA(ctx, tx, p.UserID); err != nil {
			return err
		}
		var err error
		if codes, err = u.factorAdded(ctx, tx, p); err != nil {
			return err
		}
		event := notify.EventSecurityKeyAdded
		if passkey {
			event = notify.EventPasskeyAdded
		}
		return u.notice(ctx, tx, p.UserID, p.Email, event, name)
	})
	if err != nil {
		return nil, nil, err
	}
	return key, codes, nil
}

// ErrKeyNotFound: no such security key of the caller.
var ErrKeyNotFound = errors.New("security key not found")

// RemoveSecurityKey deletes one of the caller's security keys. Another user's key and an
// unknown id are both ErrKeyNotFound. The other sessions a passkey opened end with it, as other
// sessions end with a password change: whoever used a lost passkey is signed out.
func (u *Users) RemoveSecurityKey(ctx context.Context, p *Principal, id string) error {
	return u.DB.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, p.UserID); err != nil {
			return err
		}
		var name string
		err := tx.QueryRow(ctx, `DELETE FROM webauthn_credentials WHERE id = $1 AND user_id = $2 RETURNING name`, id, p.UserID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND passkey_id = $2 AND revoked_at IS NULL AND id_hash <> $3`,
			p.UserID, id, p.SessionHash); err != nil {
			return err
		}
		if err := factorRemoved(ctx, tx, p.UserID); err != nil {
			return err
		}
		return u.notice(ctx, tx, p.UserID, p.Email, notify.EventSecurityKeyRemoved, name)
	})
}

// ErrUserNotFound: no active user has the address (operator commands).
var ErrUserNotFound = errors.New("no active user with this email address")

// activeUser locks the active account of email and returns its id and sign-in tenant.
func activeUser(ctx context.Context, tx db.Tx, email string) (userID, tenantID string, err error) {
	err = tx.QueryRow(ctx, `SELECT id FROM users WHERE email = $1 AND status = 'active' AND password_hash IS NOT NULL FOR UPDATE`,
		strings.ToLower(strings.TrimSpace(email))).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrUserNotFound
	}
	if err != nil {
		return "", "", err
	}
	tenantID, _, err = loginTenant(ctx, tx, userID)
	return userID, tenantID, err
}

// ResetMFA removes every second factor of an account and signs it out everywhere, for a user
// who lost them all (`paymesh users reset-mfa`). The operator has checked who is asking (ASVS
// V2.5.7). The caller records the audit event inside tx.
func (u *Users) ResetMFA(ctx context.Context, tx db.Tx, email string) (userID, tenantID string, err error) {
	if userID, tenantID, err = activeUser(ctx, tx, email); err != nil {
		return "", "", err
	}
	for _, q := range []string{
		`DELETE FROM webauthn_credentials WHERE user_id = $1`,
		`DELETE FROM webauthn_challenges WHERE user_id = $1`,
		`DELETE FROM mfa_recovery_codes WHERE user_id = $1`,
		`DELETE FROM user_known_devices WHERE user_id = $1`,
		`UPDATE users SET totp_enabled = false, mfa_enabled = false, mfa_secret_enc = NULL, mfa_pending_enc = NULL, mfa_last_step = 0 WHERE id = $1`,
		`UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`,
	} {
		if _, err := tx.Exec(ctx, q, userID); err != nil {
			return "", "", err
		}
	}
	return userID, tenantID, u.notice(ctx, tx, userID, "", notify.EventMFAReset, "")
}
