package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/webauthn"
)

// Passkey sign-in (no address, no password). The browser offers the passkeys it holds for this
// site; the one the user picks proves both possession and, through user verification, a PIN or
// biometric, so the session counts as two-step verified. The password lockout does not apply: a
// passkey cannot be guessed, and others must not be able to keep the owner out by typing wrong
// passwords against the address.

// MethodPasskey is the sign-in method of a passkey sign-in (LoginResult.Method).
const MethodPasskey = "passkey"

// ErrNotPasskey: a registration asked for a passkey, but the authenticator did not verify the user
// or did not keep the credential.
var ErrNotPasskey = errors.New("this authenticator cannot hold a passkey: it did not verify you, or it does not keep the sign-in; add it as a security key instead")

// maxClientChallenges bounds the open passkey sign-in challenges of one client (its address, or
// IPv6 /64): they are created before anyone is known, so the table must not grow with what one
// client asks for. A newer challenge drops the client's oldest. There is no bound for the whole
// table: one full table would refuse everybody's sign-in, and enough addresses to fill any bound
// are cheap. The login rate limit per client and the five-minute expiry bound the rest.
const maxClientChallenges = 20

// PasskeyOptions starts a passkey sign-in: a single-use challenge and the options for
// navigator.credentials.get. client identifies the requester's address (see maxClientChallenges).
func (u *Users) PasskeyOptions(ctx context.Context, client string) (*webauthn.RequestOptions, error) {
	if u.WebAuthn == nil {
		return nil, ErrWebAuthnUnavailable
	}
	ch := webauthn.NewChallenge()
	now := u.now()
	err := u.DB.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM webauthn_login_challenges WHERE expires_at <= $1`, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM webauthn_login_challenges WHERE client = $1 AND challenge_hash IN (
				SELECT challenge_hash FROM webauthn_login_challenges WHERE client = $1 ORDER BY created_at DESC, challenge_hash OFFSET $2)`,
			client, maxClientChallenges-1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO webauthn_login_challenges (challenge_hash, client, expires_at, created_at) VALUES ($1,$2,$3,$4)`,
			challengeHash(ch), client, now.Add(challengeTTL), now)
		return err
	})
	if err != nil {
		return nil, err
	}
	o := u.WebAuthn.PasskeyRequestOptions(ch)
	return &o, nil
}

// PasskeySignIn is a passkey sign-in attempt.
type PasskeySignIn struct {
	Credential *webauthn.AssertionResponse
	IP         netip.Addr
	UserAgent  string
	Device     string // the device cookie the browser sent (devices.go)
}

// SignInWithPasskey verifies a passkey assertion and opens a session in the user's oldest active
// tenant. Every failure is an *AuthFailure wrapping ErrBadCredentials; UserID is set when the
// credential was found. The challenge is spent whatever the outcome.
func (u *Users) SignInWithPasskey(ctx context.Context, in PasskeySignIn) (res *LoginResult, err error) {
	if u.WebAuthn == nil {
		return nil, ErrWebAuthnUnavailable
	}
	bad := func(reason, userID, tenantID string) error {
		return &AuthFailure{Err: ErrBadCredentials, Reason: reason, UserID: userID, TenantID: tenantID}
	}
	a, err := webauthn.ParseAssertion(in.Credential)
	if err != nil {
		return nil, bad(FailPasskey, "", "")
	}
	now := u.now()
	var valid bool
	if err := u.DB.System(ctx, func(tx db.Tx) error {
		var exp time.Time
		err := tx.QueryRow(ctx, `DELETE FROM webauthn_login_challenges WHERE challenge_hash = $1 RETURNING expires_at`, challengeHash(a.Challenge)).Scan(&exp)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		valid = err == nil && exp.After(now)
		return err
	}); err != nil {
		return nil, err
	}
	if !valid {
		return nil, bad(FailPasskey, "", "")
	}
	client := clientOf(ctx)
	client.Device = in.Device
	ctx = WithClient(ctx, client)
	err = again(func() error {
		res, err = u.passkeySignIn(ctx, in, a, now)
		return err
	})
	return res, err
}

func (u *Users) passkeySignIn(ctx context.Context, in PasskeySignIn, a *webauthn.Assertion, now time.Time) (*LoginResult, error) {
	var res *LoginResult
	var fail *AuthFailure
	err := u.DB.System(ctx, func(tx db.Tx) error {
		var (
			keyID, userID, email, status string
			publicKey, handle            []byte
			count                        int64
			name                         *string
			created                      time.Time
			lastLogin                    *time.Time
		)
		err := tx.QueryRow(ctx, `SELECT c.id, c.public_key, c.sign_count, u.id, u.email, u.status, u.webauthn_handle, u.name, u.created_at, u.last_login_at
			FROM webauthn_credentials c JOIN users u ON u.id = c.user_id WHERE c.credential_id = $1 AND c.passkey FOR UPDATE OF u, c`, a.CredentialID).
			Scan(&keyID, &publicKey, &count, &userID, &email, &status, &handle, &name, &created, &lastLogin)
		if errors.Is(err, pgx.ErrNoRows) {
			fail = &AuthFailure{Err: ErrBadCredentials, Reason: FailPasskey}
			return nil
		}
		if err != nil {
			return err
		}
		tenantID, tenantActive, err := loginTenant(ctx, tx, userID)
		if err != nil {
			return err
		}
		refuse := func(reason string) error {
			fail = &AuthFailure{Err: ErrBadCredentials, Reason: reason, UserID: userID, TenantID: tenantID}
			return nil
		}
		// WebAuthn §7.2 step 6: the user handle the authenticator returned names this account.
		if len(a.UserHandle) == 0 || len(handle) == 0 || subtle.ConstantTimeCompare(a.UserHandle, handle) != 1 {
			return refuse(FailPasskey)
		}
		r, err := u.WebAuthn.VerifyAssertion(a, a.Challenge, publicKey, uint32(min(max(count, 0), int64(^uint32(0)))))
		if errors.Is(err, webauthn.ErrCloned) {
			u.log().Warn("passkey signature counter went back: the credential may be cloned", "user_id", userID, "security_key_id", keyID)
			return refuse(FailPasskeyCloned)
		}
		if err != nil || !r.UserVerified {
			return refuse(FailPasskey)
		}
		if status != "active" {
			return refuse(FailBadCredentials)
		}
		if !tenantActive {
			return refuse(FailTenantInactive)
		}
		if _, err := tx.Exec(ctx, `UPDATE webauthn_credentials SET sign_count = $2, last_used_at = $3, backed_up = $4 WHERE id = $1`,
			keyID, int64(r.SignCount), now, r.BackedUp); err != nil {
			return err
		}
		out := &LoginResult{Method: MethodPasskey}
		if out.Session, err = u.createSession(ctx, tx, userID, tenantID, "test", true, in.IP, in.UserAgent, now); err != nil {
			return err
		}
		// Removing the passkey ends the session (RemoveSecurityKey).
		if _, err := tx.Exec(ctx, `UPDATE user_sessions SET passkey_id = $2 WHERE id_hash = $1`, hashToken(out.Session.Token), keyID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, userID); err != nil {
			return err
		}
		if out.DeviceToken, out.NewDevice, err = recordDevice(ctx, tx, userID, in.Device, lastLogin != nil, now); err != nil {
			return err
		}
		if out.NewDevice {
			if err := u.notice(ctx, tx, userID, email, notify.EventNewDevice, ""); err != nil {
				return err
			}
		}
		out.User = &User{ID: userID, Object: "user", Email: email, Status: status, MFAEnabled: true, CreatedAt: stamp.At(created)}
		if name != nil {
			out.User.Name = *name
		}
		res = out
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case fail != nil:
		return nil, fail
	}
	return res, nil
}
