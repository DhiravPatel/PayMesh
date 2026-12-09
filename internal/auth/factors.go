package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/webauthn"
)

// Second factors (09 §9.4, ASVS V2.7, V2.8, V2.9): an authenticator app (TOTP), security keys
// and passkeys (WebAuthn), and single-use recovery codes. users.mfa_enabled means "the account
// has a second factor" (totp_enabled or at least one security key) and is kept in step by
// syncMFA. Recovery codes exist only while the account has another factor; they are created
// with the first one.
//
// Wherever a factor is needed (sign-in, re-authentication, accepting an invitation to an
// existing account, password reset) the caller passes a Factor. Without one, the flow answers
// with an *MFAChallenge (errors.Is(err, ErrMFARequired)) that lists the account's methods and,
// when it has security keys, a fresh single-use WebAuthn challenge bound to the user and the
// flow. A wrong factor counts towards the account lockout like a wrong password.

// Second-factor methods.
const (
	MethodTOTP         = "totp"
	MethodWebAuthn     = "webauthn"
	MethodRecoveryCode = "recovery_code"
)

// Factor is the second factor a request carries. When several are set, the first of
// WebAuthn, RecoveryCode and TOTP is used (the API refuses requests with more than one).
type Factor struct {
	TOTP         string
	RecoveryCode string
	WebAuthn     *webauthn.AssertionResponse
}

// Empty reports that no factor was given.
func (f Factor) Empty() bool {
	return strings.TrimSpace(f.TOTP) == "" && strings.TrimSpace(f.RecoveryCode) == "" && f.WebAuthn == nil
}

// MFAChallenge is returned when the account has a second factor and none was given. It
// satisfies errors.Is(err, ErrMFARequired).
type MFAChallenge struct {
	Methods  []string                 // webauthn, totp, recovery_code (those the account can use)
	WebAuthn *webauthn.RequestOptions // set when the account has security keys and the server an RP id
}

func (c *MFAChallenge) Error() string        { return ErrMFARequired.Error() }
func (c *MFAChallenge) Is(target error) bool { return target == ErrMFARequired }

// More errors.
var (
	// ErrWebAuthnUnavailable: the server has no WebAuthn RP id (its public URL is an IP address).
	ErrWebAuthnUnavailable = errors.New("security keys are not available on this server: its public URL needs a domain name")
	// ErrFactorRequired: removing the account's last factor while one of its tenants requires one.
	ErrFactorRequired = errors.New("two-step verification is required by an account you belong to")
	// ErrNoFactor: recovery codes asked for an account without a second factor.
	ErrNoFactor = errors.New("turn on two-step verification first")
	// ErrTooManyKeys: the account already has maxSecurityKeys keys.
	ErrTooManyKeys = fmt.Errorf("an account can have at most %d security keys", maxSecurityKeys)
	// ErrKeyRegistered: the security key is already registered (to this or another account).
	ErrKeyRegistered = errors.New("this security key is already registered")
	// ErrBadRegistration: the browser's registration response did not verify.
	ErrBadRegistration = errors.New("the security key registration could not be verified")
)

// WebAuthn challenge purposes (webauthn_challenges.purpose).
const (
	purposeRegister   = "register"
	purposeLogin      = "login"
	purposeReauth     = "reauth"
	purposeInvitation = "invitation"
	purposeReset      = "password_reset"
)

const (
	challengeTTL      = 5 * time.Minute
	maxChallenges     = 5 // outstanding per user and purpose; older ones are dropped
	maxSecurityKeys   = 10
	recoveryCodeCount = 10
)

// ---------------------------------------------------------------- recovery codes

// Recovery codes are 16 Crockford base32 characters (80 random bits), shown as four groups of
// four. Only SHA-256(user id, code) is stored: with 80 bits a database copy cannot be reversed,
// so no pepper is needed (and pepper rotation does not touch them).
const crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newRecoveryCode() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	var s strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			s.WriteByte('-')
		}
		s.WriteByte(crockfordAlphabet[c&31])
	}
	return s.String()
}

// normalizeRecoveryCode drops spaces and hyphens, upper-cases and undoes the usual misreadings
// (O→0, I and L→1). ok is false unless 16 alphabet characters remain.
func normalizeRecoveryCode(s string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch r {
		case ' ', '-', '\t':
			continue
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		if !strings.ContainsRune(crockfordAlphabet, r) {
			return "", false
		}
		b.WriteRune(r)
	}
	return b.String(), b.Len() == 16
}

func recoveryHash(userID, norm string) []byte {
	h := sha256.Sum256([]byte("paymesh-recovery-v1\x00" + userID + "\x00" + norm))
	return h[:]
}

// replaceRecoveryCodes deletes the user's codes and stores recoveryCodeCount new ones.
func replaceRecoveryCodes(ctx context.Context, tx db.Tx, userID string) ([]string, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return nil, err
	}
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
		norm, _ := normalizeRecoveryCode(codes[i])
		if _, err := tx.Exec(ctx, `INSERT INTO mfa_recovery_codes (user_id, code_hash) VALUES ($1,$2)`, userID, recoveryHash(userID, norm)); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

// firstRecoveryCodes creates recovery codes when the account has none (its first factor).
func firstRecoveryCodes(ctx context.Context, tx db.Tx, userID string) ([]string, error) {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM mfa_recovery_codes WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, nil
	}
	return replaceRecoveryCodes(ctx, tx, userID)
}

// syncMFA sets users.mfa_enabled from the enrolled factors and drops recovery codes when no
// factor is left. It returns the new value.
func syncMFA(ctx context.Context, tx db.Tx, userID string) (bool, error) {
	var on bool
	err := tx.QueryRow(ctx, `UPDATE users SET mfa_enabled = totp_enabled OR EXISTS (SELECT 1 FROM webauthn_credentials c WHERE c.user_id = users.id)
		WHERE id = $1 RETURNING mfa_enabled`, userID).Scan(&on)
	if err != nil {
		return false, err
	}
	if !on {
		if _, err = tx.Exec(ctx, `DELETE FROM mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
			return false, err
		}
		// A tenant that requires a second factor later must not take these sessions for verified.
		_, err = tx.Exec(ctx, `UPDATE user_sessions SET mfa_verified = false WHERE user_id = $1 AND revoked_at IS NULL`, userID)
	}
	return on, err
}

// RequiresMFA reports whether a tenant's require_mfa setting (off | admins | all) covers role.
func RequiresMFA(setting, role string) bool {
	switch setting {
	case "all":
		return true
	case "admins":
		return role == RoleOwner || role == RoleAdmin
	}
	return false
}

// factorRequired reports whether one of the user's active tenants requires a second factor
// for the user's role there.
func factorRequired(ctx context.Context, tx db.Tx, userID string) (bool, error) {
	var req bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships m JOIN tenants t ON t.id = m.tenant_id
		WHERE m.user_id = $1 AND t.status = 'active'
		  AND (t.settings->>'require_mfa' = 'all' OR (t.settings->>'require_mfa' = 'admins' AND m.role IN ('owner','admin'))))`, userID).Scan(&req)
	return req, err
}

// ---------------------------------------------------------------- challenges and verification

func challengeHash(c []byte) []byte {
	h := sha256.Sum256(c)
	return h[:]
}

// storeChallenge records a WebAuthn challenge for userID and purpose (single use, challengeTTL),
// dropping expired ones and all but the newest maxChallenges-1 of that purpose.
func storeChallenge(ctx context.Context, tx db.Tx, userID, purpose string, c []byte, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM webauthn_challenges WHERE user_id = $1 AND (expires_at <= $2 OR (purpose = $3 AND challenge_hash IN (
			SELECT challenge_hash FROM webauthn_challenges WHERE user_id = $1 AND purpose = $3 ORDER BY created_at DESC OFFSET $4)))`,
		userID, now, purpose, maxChallenges-1); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO webauthn_challenges (challenge_hash, user_id, purpose, expires_at, created_at) VALUES ($1,$2,$3,$4,$5)`,
		challengeHash(c), userID, purpose, now.Add(challengeTTL), now)
	return err
}

// consumeChallenge deletes a stored challenge and reports whether it was valid for userID and
// purpose. A challenge is spent even when the response that carried it then fails.
func consumeChallenge(ctx context.Context, tx db.Tx, userID, purpose string, c []byte, now time.Time) (bool, error) {
	var exp time.Time
	err := tx.QueryRow(ctx, `DELETE FROM webauthn_challenges WHERE challenge_hash = $1 AND user_id = $2 AND purpose = $3 RETURNING expires_at`,
		challengeHash(c), userID, purpose).Scan(&exp)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return exp.After(now), nil
}

type factorState struct {
	totp      bool
	secretEnc []byte
	lastStep  int64
	handle    []byte
}

func loadFactorState(ctx context.Context, tx db.Tx, userID string) (*factorState, error) {
	var st factorState
	err := tx.QueryRow(ctx, `SELECT totp_enabled, mfa_secret_enc, mfa_last_step, webauthn_handle FROM users WHERE id = $1`, userID).
		Scan(&st.totp, &st.secretEnc, &st.lastStep, &st.handle)
	return &st, err
}

// challenge builds the MFAChallenge for a user with a second factor, storing a WebAuthn
// challenge for purpose when the user has security keys.
func (u *Users) challenge(ctx context.Context, tx db.Tx, userID, purpose string, now time.Time) (*MFAChallenge, error) {
	st, err := loadFactorState(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	c := &MFAChallenge{}
	allow, err := credentialDescriptors(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if len(allow) > 0 && u.WebAuthn != nil {
		ch := webauthn.NewChallenge()
		if err := storeChallenge(ctx, tx, userID, purpose, ch, now); err != nil {
			return nil, err
		}
		opts := u.WebAuthn.RequestOptions(ch, allow)
		c.WebAuthn = &opts
		c.Methods = append(c.Methods, MethodWebAuthn)
	}
	if st.totp {
		c.Methods = append(c.Methods, MethodTOTP)
	}
	c.Methods = append(c.Methods, MethodRecoveryCode)
	return c, nil
}

func credentialDescriptors(ctx context.Context, tx db.Tx, userID string) ([]webauthn.CredentialDescriptor, error) {
	rows, err := tx.Query(ctx, `SELECT credential_id, transports FROM webauthn_credentials WHERE user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []webauthn.CredentialDescriptor
	for rows.Next() {
		var id []byte
		var tr []string
		if err := rows.Scan(&id, &tr); err != nil {
			return nil, err
		}
		out = append(out, webauthn.CredentialDescriptor{Type: "public-key", ID: base64.RawURLEncoding.EncodeToString(id), Transports: tr})
	}
	return out, rows.Err()
}

// verifyFactor checks f for userID (whose users row the caller has locked) inside tx. A wrong,
// expired or replayed factor returns ErrBadMFA (the caller counts it); other errors are
// internal. It records what a success consumes: the TOTP step, the recovery code, the WebAuthn
// challenge and signature counter. A recovery code use is notified. It returns the method used.
func (u *Users) verifyFactor(ctx context.Context, tx db.Tx, userID, email, purpose string, f Factor, now time.Time) (string, error) {
	st, err := loadFactorState(ctx, tx, userID)
	if err != nil {
		return "", err
	}
	switch {
	case f.WebAuthn != nil:
		return u.verifyAssertion(ctx, tx, userID, st, purpose, f.WebAuthn, now)
	case strings.TrimSpace(f.RecoveryCode) != "":
		norm, ok := normalizeRecoveryCode(f.RecoveryCode)
		if !ok {
			return "", ErrBadMFA
		}
		tag, err := tx.Exec(ctx, `UPDATE mfa_recovery_codes SET used_at = $3 WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`,
			userID, recoveryHash(userID, norm), now)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() != 1 {
			return "", ErrBadMFA
		}
		var left int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM mfa_recovery_codes WHERE user_id = $1 AND used_at IS NULL`, userID).Scan(&left); err != nil {
			return "", err
		}
		return MethodRecoveryCode, u.notice(ctx, tx, userID, email, notify.EventRecoveryCodeUsed, strconv.Itoa(left))
	default:
		if !st.totp || len(st.secretEnc) == 0 {
			return "", ErrBadMFA
		}
		if u.DecryptMFA == nil {
			return "", errors.New("MFA decryption not configured")
		}
		secret, err := u.DecryptMFA(ctx, tx, userID, st.secretEnc)
		if err != nil {
			return "", err
		}
		step, ok := VerifyTOTP(string(secret), f.TOTP, now, st.lastStep)
		if !ok && totpReused(string(secret), f.TOTP, now, st.lastStep) {
			// Someone else may hold the code: the owner is told (ASVS V2.8.5). Every caller counts
			// the failure towards the lockout, which bounds the notices.
			u.log().Warn("authentication code used again", "user_id", userID, "purpose", purpose)
			if err := u.notice(ctx, tx, userID, email, notify.EventTOTPReused, ""); err != nil {
				return "", err
			}
			return "", errTOTPReused
		}
		if !ok {
			return "", ErrBadMFA
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET mfa_last_step = $2 WHERE id = $1`, userID, step); err != nil {
			return "", err
		}
		return MethodTOTP, nil
	}
}

// FailTOTPReused is the failure reason of an authentication code whose time step was already
// used (ASVS V2.8.5).
const FailTOTPReused = "totp_reused"

// errTOTPReused is the ErrBadMFA verifyFactor returns for a reused code.
var errTOTPReused = fmt.Errorf("%w: the code was already used", ErrBadMFA)

// MFAFailReason is the audit reason of an ErrBadMFA error: FailTOTPReused or FailMFA.
func MFAFailReason(err error) string {
	if errors.Is(err, errTOTPReused) {
		return FailTOTPReused
	}
	return FailMFA
}

// totpReused reports a code VerifyTOTP refused that is right for a step at or before lastStep,
// the newest one used. An older step may never have been used itself; it is reported too, because
// only the newest is stored.
func totpReused(secret, code string, now time.Time, lastStep int64) bool {
	code = strings.TrimSpace(code)
	cur := now.Unix() / 30
	for s := cur - 1; s <= min(cur+1, lastStep); s++ {
		want, err := totpAt(secret, s)
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

func (u *Users) verifyAssertion(ctx context.Context, tx db.Tx, userID string, st *factorState, purpose string, resp *webauthn.AssertionResponse,
	now time.Time) (string, error) {
	if u.WebAuthn == nil {
		return "", ErrBadMFA
	}
	a, err := webauthn.ParseAssertion(resp)
	if err != nil {
		return "", ErrBadMFA
	}
	ok, err := consumeChallenge(ctx, tx, userID, purpose, a.Challenge, now)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrBadMFA
	}
	var id string
	var pub []byte
	var count int64
	err = tx.QueryRow(ctx, `SELECT id, public_key, sign_count FROM webauthn_credentials WHERE credential_id = $1 AND user_id = $2 FOR UPDATE`,
		a.CredentialID, userID).Scan(&id, &pub, &count)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrBadMFA
	}
	if err != nil {
		return "", err
	}
	// The user handle, when the authenticator returns one, must be this account's.
	if len(a.UserHandle) > 0 && !bytes.Equal(a.UserHandle, st.handle) {
		return "", ErrBadMFA
	}
	res, err := u.WebAuthn.VerifyAssertion(a, a.Challenge, pub, uint32(count)) // sign_count is stored from a uint32
	if err != nil {
		if errors.Is(err, webauthn.ErrCloned) {
			u.log().Warn("security key signature counter did not increase: possible cloned authenticator; sign-in refused",
				"user_id", userID, "security_key_id", id)
		}
		return "", ErrBadMFA
	}
	if _, err := tx.Exec(ctx, `UPDATE webauthn_credentials SET sign_count = $2, last_used_at = $3, backed_up = $4 WHERE id = $1`,
		id, int64(res.SignCount), now, res.BackedUp); err != nil {
		return "", err
	}
	return MethodWebAuthn, nil
}

// ---------------------------------------------------------------- notices

// notice queues a security notice for userID (ASVS V2.2.3, V2.5.5) with the request's client
// (WithClient). email may be empty: it is read then. Without e-mail delivery it does nothing.
func (u *Users) notice(ctx context.Context, tx db.Tx, userID, email, event, detail string) error {
	if !u.Mail.Enabled() {
		return nil
	}
	if email == "" {
		if err := tx.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
			return err
		}
	}
	c := clientOf(ctx)
	err := u.Mail.Security(ctx, tx, notify.SecurityNotice{To: email, Event: event, At: u.now(), IP: c.IP, UserAgent: c.UserAgent, Detail: detail})
	if errors.Is(err, notify.ErrRecipient) {
		return nil // an address no mail can reach must not block signing in or changing a password
	}
	return err
}

// Client describes the browser a request comes from, for security notices and the lockout.
type Client struct {
	IP        string
	UserAgent string
	Device    string // device cookie (devices.go)
}

type clientKey struct{}

// WithClient attaches the request's client to ctx (the API does this for every request).
func WithClient(ctx context.Context, c Client) context.Context {
	return context.WithValue(ctx, clientKey{}, c)
}

func clientOf(ctx context.Context) Client {
	c, _ := ctx.Value(clientKey{}).(Client)
	return c
}

// ---------------------------------------------------------------- JSON helpers

// clientDataChallenge reads the challenge from a base64url clientDataJSON (registration: the
// stored challenge is looked up by it before the response is verified against it).
func clientDataChallenge(clientDataJSON string) ([]byte, bool) {
	raw, err := decodeB64(clientDataJSON)
	if err != nil || len(raw) > 4096 {
		return nil, false
	}
	var cd struct {
		Challenge string `json:"challenge"`
	}
	if json.Unmarshal(raw, &cd) != nil || cd.Challenge == "" {
		return nil, false
	}
	c, err := decodeB64(cd.Challenge)
	return c, err == nil && len(c) >= 16
}

func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}
