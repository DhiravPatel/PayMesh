package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: TOTP (RFC 6238) is defined over HMAC-SHA1; authenticator apps require it
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/pepper"
	"github.com/paymesh/paymesh/internal/stamp"
	"github.com/paymesh/paymesh/internal/webauthn"
)

// Argon2id parameters (REQ-SEC-004: memory ≥ 64 MiB, iterations ≥ 3).
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// Password policy. Lengths count characters (ASVS V2.1.1, V2.1.2). maxFailedLogins consecutive
// failures of any factor lock the account for LockoutDuration.
const (
	MinPasswordLength = 12
	MaxPasswordLength = 128
	maxFailedLogins   = 10
	LockoutDuration   = 15 * time.Minute
)

// Session lifetimes and cookie names. The defaults apply when Users.IdleTimeout / Users.MaxAge
// are zero (PAYMESH_SESSION_IDLE_TIMEOUT, PAYMESH_SESSION_MAX_AGE; ASVS V3.3.2: 30 minutes idle,
// 12 hours absolute). The cookie is named SecureCookieName whenever it is Secure: browsers
// accept a __Host- cookie only when it is Secure, host-only and Path=/, so a sibling subdomain
// or a plain-http page cannot plant or shadow it. Plain-http development keeps CookieName.
const (
	DefaultSessionIdle   = 30 * time.Minute
	DefaultSessionMaxAge = 12 * time.Hour
	CookieName           = "paymesh_session"
	SecureCookieName     = "__Host-paymesh_session"
)

// Errors.
var (
	ErrBadCredentials  = errors.New("invalid email or password")
	ErrLocked          = errors.New("account temporarily locked after repeated failures")
	ErrMFARequired     = errors.New("mfa_required")
	ErrBadMFA          = errors.New("invalid MFA code")
	ErrWeakPassword    = fmt.Errorf("password must be %d–%d characters", MinPasswordLength, MaxPasswordLength)
	ErrNoSession       = errors.New("no valid session")
	ErrCSRF            = errors.New("csrf_token_invalid")
	ErrSessionNotFound = errors.New("session not found")
)

// Failure reasons recorded in the audit log (user.login_failed, user.reauth_failed).
const (
	FailBadCredentials = "bad_credentials"
	FailLocked         = "locked"
	FailMFA            = "mfa_failed"
	FailTenantInactive = "tenant_inactive"
	// FailPasskey: a passkey sign-in did not verify (unknown, used or expired challenge, unknown
	// passkey, wrong account handle, bad signature, no user verification, or a cloned counter).
	FailPasskey = "passkey_failed"
	// FailPasskeyCloned: a passkey's signature counter went back, so the credential may be copied.
	FailPasskeyCloned = "passkey_cloned"
)

// AuthFailure is returned for a failed sign-in, re-authentication or MFA confirmation. It wraps
// the error callers map to a response (ErrBadCredentials, ErrLocked, ErrBadMFA) and carries
// what the audit log records about the attempt (09 §9.3).
type AuthFailure struct {
	Err      error
	Reason   string // FailBadCredentials, FailLocked, FailMFA, FailTOTPReused or FailTenantInactive
	UserID   string // empty when the e-mail matches no user
	TenantID string // tenant whose audit log records the attempt; may be empty
	// LockedNow reports that this failure started a lockout.
	LockedNow bool
}

func (f *AuthFailure) Error() string { return f.Err.Error() }
func (f *AuthFailure) Unwrap() error { return f.Err }

// HashPassword returns a PHC-formatted Argon2id hash.
func HashPassword(pw string) (string, error) {
	if l := len([]rune(pw)); l < MinPasswordLength || l > MaxPasswordLength {
		return "", ErrWeakPassword
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// dummyHash makes failed lookups cost the same as real verifications.
var dummyHash, _ = HashPassword("paymesh-dummy-password-for-timing")

// VerifyPassword checks a password against an unpeppered PHC Argon2id hash (a peppered hash
// never verifies here; use Users.verifyPassword).
func VerifyPassword(hash, pw string) bool {
	ok, _ := (&Users{}).verifyPassword(hash, pw)
	return ok
}

// ---------------------------------------------------------------- TOTP (RFC 6238)

// NewTOTPSecret returns a random base32 secret (160 bits).
func NewTOTPSecret() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}

// TOTPURI returns the otpauth:// provisioning URI.
func TOTPURI(secret, account, issuer string) string {
	v := url.Values{}
	v.Set("secret", secret)
	v.Set("issuer", issuer)
	v.Set("algorithm", "SHA1")
	v.Set("digits", "6")
	v.Set("period", "30")
	return "otpauth://totp/" + url.PathEscape(issuer+":"+account) + "?" + v.Encode()
}

func totpAt(secret string, step int64) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	code := (binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff) % 1000000
	return fmt.Sprintf("%06d", code), nil
}

// TOTPCode returns the current code (tests, CLI).
func TOTPCode(secret string, now time.Time) string {
	c, _ := totpAt(secret, now.Unix()/30)
	return c
}

// VerifyTOTP checks a code within ±1 step, rejecting steps ≤ lastStep (replay). Returns the
// matched step.
func VerifyTOTP(secret, code string, now time.Time, lastStep int64) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return 0, false
	}
	cur := now.Unix() / 30
	for _, s := range []int64{cur - 1, cur, cur + 1} {
		if s <= lastStep {
			continue
		}
		want, err := totpAt(secret, s)
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return s, true
		}
	}
	return 0, false
}

// ---------------------------------------------------------------- users and sessions

// User is a dashboard user.
type User struct {
	ID          string      `json:"id"`
	Object      string      `json:"object"`
	Email       string      `json:"email"`
	Name        string      `json:"name,omitempty"`
	Role        string      `json:"role,omitempty"`
	Status      string      `json:"status"`
	MFAEnabled  bool        `json:"mfa_enabled"`
	LastLoginAt *stamp.Time `json:"last_login_at,omitempty"`
	CreatedAt   stamp.Time  `json:"created_at"`
}

// Session is an authenticated dashboard session.
type Session struct {
	Token       string // cookie value (only on creation)
	CSRF        string // CSRF token (only on creation / rotation)
	UserID      string
	TenantID    string
	Environment string
	MFAVerified bool
	ExpiresAt   time.Time
}

// Users manages dashboard users and sessions.
type Users struct {
	DB *db.DB
	// DecryptMFA / EncryptMFA protect TOTP secrets at rest (wired to the vault with a
	// deployment-level key; users are not tenant-owned).
	EncryptMFA func(ctx context.Context, tx db.Tx, userID string, secret []byte) ([]byte, error)
	DecryptMFA func(ctx context.Context, tx db.Tx, userID string, blob []byte) ([]byte, error)
	Now        func() time.Time
	// IdleTimeout ends a session unused for this long; MaxAge ends any session this long after
	// sign-in. Zero means DefaultSessionIdle / DefaultSessionMaxAge.
	IdleTimeout time.Duration
	MaxAge      time.Duration
	// Pepper (PAYMESH_SECRET_PEPPER) keys new password hashes; see password.go. Without one,
	// hashes keep the unpeppered format.
	Pepper []byte
	// PepperPrevious (PAYMESH_SECRET_PEPPER_PREVIOUS) still verifies password hashes keyed by the
	// pepper being rotated away from; they are rewritten under Pepper at the next sign-in.
	PepperPrevious []byte
	// Breach, when set, refuses new passwords found in a breach corpus (CheckNewPassword).
	Breach BreachChecker
	// Mail queues security notices and password reset links. With a nil or disabled Mailer
	// nothing is sent and password reset by e-mail is unavailable.
	Mail *notify.Mailer
	// WebAuthn is the relying party for security keys; nil when the server has no RP id.
	WebAuthn *webauthn.RelyingParty
	Log      *slog.Logger
}

func (u *Users) log() *slog.Logger {
	if u.Log != nil {
		return u.Log
	}
	return slog.Default()
}

// pepperID is the fingerprint stored in users.password_pepper_id next to a password hash
// written now (NULL without a pepper: the hash is then unpeppered).
func (u *Users) pepperID() any {
	if len(u.Pepper) == 0 {
		return nil
	}
	return pepper.ID(u.Pepper)
}

func (u *Users) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

func (u *Users) idle() time.Duration {
	if u.IdleTimeout > 0 {
		return u.IdleTimeout
	}
	return DefaultSessionIdle
}

func (u *Users) maxAge() time.Duration {
	if u.MaxAge > 0 {
		return u.MaxAge
	}
	return DefaultSessionMaxAge
}

// live reports whether a session is within its absolute, configured maximum and idle limits.
// The maximum is checked against created_at too, so lowering PAYMESH_SESSION_MAX_AGE also
// shortens sessions issued before the change.
func (u *Users) live(now, created, lastSeen, expires time.Time) bool {
	return !now.After(expires) && now.Sub(created) <= u.maxAge() && now.Sub(lastSeen) <= u.idle()
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

var sessionIDEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// SessionID is the public id (ses_ + 26 Crockford base32 characters) of the session whose
// cookie hashes to sessionHash. It is a second, domain-separated hash, so listing sessions never
// exposes the stored cookie hash.
func SessionID(sessionHash []byte) string {
	m := sha256.New()
	m.Write([]byte("paymesh-session-id\x00"))
	m.Write(sessionHash)
	return ids.Session + sessionIDEncoding.EncodeToString(m.Sum(nil)[:16])
}

// countFailure records a failed password or second-factor check. maxFailedLogins consecutive
// failures lock the account whichever factor failed: a correct password alone must not leave
// the 6-digit code open to unlimited guessing. It reports whether this failure started a lockout.
// A browser the account signed in from before has its own counter and lockout (lockedUntil).
func countFailure(ctx context.Context, tx db.Tx, userID string, now time.Time) (bool, error) {
	var n int
	if cookie := clientOf(ctx).Device; cookie != "" {
		var locked bool
		err := tx.QueryRow(ctx, `UPDATE user_known_devices SET failed_logins = CASE WHEN failed_logins + 1 >= $3 THEN 0 ELSE failed_logins + 1 END,
				locked_until = CASE WHEN failed_logins + 1 >= $3 THEN $4 ELSE locked_until END
			WHERE user_id = $1 AND device_hash = $2 RETURNING failed_logins = 0`, userID, deviceHash(cookie), maxFailedLogins, now.Add(LockoutDuration)).Scan(&locked)
		if !errors.Is(err, pgx.ErrNoRows) {
			return locked, err
		}
	}
	if err := tx.QueryRow(ctx, `UPDATE users SET failed_logins = failed_logins + 1 WHERE id = $1 RETURNING failed_logins`, userID).Scan(&n); err != nil {
		return false, err
	}
	if n < maxFailedLogins {
		return false, nil
	}
	_, err := tx.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = $2 WHERE id = $1`, userID, now.Add(LockoutDuration))
	return err == nil, err
}

// countFailure is the package function plus the lockout notice to the account owner.
func (u *Users) countFailure(ctx context.Context, tx db.Tx, userID string, now time.Time) (bool, error) {
	locked, err := countFailure(ctx, tx, userID, now)
	if err != nil || !locked {
		return locked, err
	}
	// The lockout stands even when the notice cannot be queued.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return locked, err
	}
	if nerr := u.notice(ctx, sp, userID, "", notify.EventAccountLocked, ""); nerr != nil {
		u.log().Error("lockout notice not sent", "user_id", userID, "error", nerr)
		return locked, sp.Rollback(ctx)
	}
	return locked, sp.Commit(ctx)
}

// failure builds the AuthFailure for userID, counting it towards the lockout when count is set.
func (u *Users) failure(ctx context.Context, tx db.Tx, err error, reason, userID, tenantID string, count bool, now time.Time) (*AuthFailure, error) {
	f := &AuthFailure{Err: err, Reason: reason, UserID: userID, TenantID: tenantID}
	if count {
		locked, err := u.countFailure(ctx, tx, userID, now)
		if err != nil {
			return nil, err
		}
		f.LockedNow = locked
	}
	return f, nil
}

// loginTenant is the tenant a new session opens in: the user's oldest membership of an active
// tenant. When no member tenant is active it returns the oldest membership and active=false
// (sign-in is refused; the attempt is still audited in that tenant).
func loginTenant(ctx context.Context, tx db.Tx, userID string) (tenantID string, active bool, err error) {
	err = tx.QueryRow(ctx, `SELECT m.tenant_id, t.status = 'active' FROM memberships m JOIN tenants t ON t.id = m.tenant_id
		WHERE m.user_id = $1 ORDER BY t.status = 'active' DESC, m.created_at, m.tenant_id LIMIT 1`, userID).Scan(&tenantID, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return tenantID, active, err
}

// CreateUser inserts a user (and membership when tenantID is set) inside tx.
func CreateUser(ctx context.Context, tx db.Tx, email, name, password, tenantID, role string) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !strings.Contains(email, "@") || len(email) > 254 {
		return nil, errors.New("invalid email")
	}
	var hash *string
	status := "invited"
	if password != "" {
		h, err := HashPassword(password)
		if err != nil {
			return nil, err
		}
		hash, status = &h, "active"
	}
	if tenantID != "" && !ValidRole(role) {
		return nil, fmt.Errorf("unknown role %q", role)
	}
	id := ids.New(ids.User)
	var created time.Time
	err := tx.QueryRow(ctx, `INSERT INTO users (id, email, name, password_hash, status, password_changed_at)
		VALUES ($1,$2,NULLIF($3,''),$4,$5, CASE WHEN $4::text IS NULL THEN NULL ELSE now() END) RETURNING created_at`,
		id, email, name, hash, status).Scan(&created)
	if err != nil {
		if db.IsUniqueViolation(err) {
			return nil, errors.New("a user with this email already exists")
		}
		return nil, err
	}
	if tenantID != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1,$2,$3)`, id, tenantID, role); err != nil {
			return nil, err
		}
	}
	return &User{ID: id, Object: "user", Email: email, Name: name, Role: role, Status: status, CreatedAt: stamp.At(created)}, nil
}

// SignIn is a sign-in attempt.
type SignIn struct {
	Email, Password string
	Factor          Factor
	IP              netip.Addr
	UserAgent       string
	// Device is the long-lived device cookie the browser sent (devices.go); empty when none.
	Device string
}

// LoginResult is returned by SignIn.
type LoginResult struct {
	Session *Session
	User    *User
	// Method is the second factor used (MethodTOTP, MethodWebAuthn, MethodRecoveryCode) or "".
	Method string
	// NewDevice reports a browser the account was not used from before (the owner is notified).
	NewDevice bool
	// DeviceToken is the device cookie the caller must set.
	DeviceToken string
}

// Login is SignIn with an optional TOTP code.
func (u *Users) Login(ctx context.Context, email, password, totp string, ip netip.Addr, ua string) (*LoginResult, error) {
	return u.SignIn(ctx, SignIn{Email: email, Password: password, Factor: Factor{TOTP: totp}, IP: ip, UserAgent: ua})
}

// SignIn verifies credentials (and a second factor when the account has one) and creates a
// session in the user's oldest active tenant. A missing factor returns an *MFAChallenge
// (ErrMFARequired) without creating a session. Every other failure is an *AuthFailure wrapping
// ErrBadCredentials, ErrLocked or ErrBadMFA; a user with no active tenant gets
// ErrBadCredentials like a wrong password.
func (u *Users) SignIn(ctx context.Context, in SignIn) (res *LoginResult, err error) {
	err = again(func() (err error) {
		res, err = u.signIn(ctx, in)
		return err
	})
	return res, err
}

func (u *Users) signIn(ctx context.Context, in SignIn) (*LoginResult, error) {
	email := strings.ToLower(strings.TrimSpace(in.Email))
	client := clientOf(ctx)
	client.Device = in.Device
	ctx = WithClient(ctx, client)
	var res *LoginResult
	var fail *AuthFailure
	var chal *MFAChallenge
	// Every path costs this one Argon2id verification, so the response time does not tell an unknown
	// address from a locked, invited or disabled account. Its result counts only under the account's
	// lock below: guesses sent at the same time cannot get past the lockout.
	check, err := u.checkPassword(ctx, "email = $1", email, in.Password)
	if err != nil {
		return nil, err
	}
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var (
			id, status string
			hash, name *string
			mfaEnabled bool
			locked     *time.Time
			lastLogin  *time.Time
			created    time.Time
		)
		err := tx.QueryRow(ctx, `SELECT id, status, password_hash, mfa_enabled, locked_until, name, created_at, last_login_at
			FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&id, &status, &hash, &mfaEnabled, &locked, &name, &created, &lastLogin)
		if errors.Is(err, pgx.ErrNoRows) {
			fail = &AuthFailure{Err: ErrBadCredentials, Reason: FailBadCredentials}
			return nil
		}
		if err != nil {
			return err
		}
		now := u.now()
		if locked, err = lockedUntil(ctx, tx, id, locked); err != nil {
			return err
		}
		tenantID, tenantActive, err := loginTenant(ctx, tx, id)
		if err != nil {
			return err
		}
		fails := func(e error, reason string, count bool) error {
			f, ferr := u.failure(ctx, tx, e, reason, id, tenantID, count, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if locked != nil && locked.After(now) {
			return fails(ErrLocked, FailLocked, false)
		}
		ok, upgraded, err := check.result(hash)
		if err != nil {
			return err
		}
		if status != "active" || !ok {
			return fails(ErrBadCredentials, FailBadCredentials, true)
		}
		if !tenantActive {
			// Suspended or closed tenants: no dashboard access, like their API keys.
			return fails(ErrBadCredentials, FailTenantInactive, false)
		}
		out := &LoginResult{}
		if mfaEnabled {
			if in.Factor.Empty() {
				chal, err = u.challenge(ctx, tx, id, purposeLogin, now)
				return err // nil commits the stored WebAuthn challenge
			}
			method, err := u.verifyFactor(ctx, tx, id, email, purposeLogin, in.Factor, now)
			if errors.Is(err, ErrBadMFA) {
				return fails(ErrBadMFA, MFAFailReason(err), true)
			}
			if err != nil {
				return err
			}
			out.Method = method
		}
		if out.Session, err = u.createSession(ctx, tx, id, tenantID, "test", mfaEnabled, in.IP, in.UserAgent, now); err != nil {
			return err
		}
		// A hash that is unpeppered or keyed by the previous pepper is rewritten (password.go).
		if _, err := tx.Exec(ctx, `UPDATE users SET last_login_at = now(),
			password_hash = COALESCE(NULLIF($2::text, ''), password_hash),
			password_pepper_id = CASE WHEN $2::text <> '' THEN $3::text ELSE password_pepper_id END WHERE id = $1`, id, upgraded, u.pepperID()); err != nil {
			return err
		}
		if err := clearFailures(ctx, tx, id); err != nil {
			return err
		}
		if out.DeviceToken, out.NewDevice, err = recordDevice(ctx, tx, id, in.Device, lastLogin != nil, now); err != nil {
			return err
		}
		if out.NewDevice {
			if err := u.notice(ctx, tx, id, email, notify.EventNewDevice, ""); err != nil {
				return err
			}
		}
		out.User = &User{ID: id, Object: "user", Email: email, Status: status, MFAEnabled: mfaEnabled, CreatedAt: stamp.At(created)}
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
	case chal != nil:
		return nil, chal
	}
	return res, nil
}

func (u *Users) createSession(ctx context.Context, tx db.Tx, userID, tenantID, env string, mfa bool, ip netip.Addr, ua string, now time.Time) (*Session, error) {
	tok, csrf := newToken(), newToken()
	exp := now.Add(u.maxAge())
	var ipv any
	if ip.IsValid() {
		ipv = ip
	}
	if len(ua) > 512 {
		ua = ua[:512]
	}
	ua = strings.ToValidUTF8(ua, "")
	_, err := tx.Exec(ctx, `INSERT INTO user_sessions (id_hash, user_id, tenant_id, environment, csrf_hash, mfa_verified, reauth_at, ip, user_agent, created_at, last_seen_at, expires_at)
		VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8,$9,$7,$7,$10)`,
		hashToken(tok), userID, tenantID, env, hashToken(csrf), mfa, now, ipv, ua, exp)
	if err != nil {
		return nil, err
	}
	return &Session{Token: tok, CSRF: csrf, UserID: userID, TenantID: tenantID, Environment: env, MFAVerified: mfa, ExpiresAt: exp}, nil
}

// Authenticate resolves a session cookie. For unsafe methods the CSRF token must match. The
// session's tenant must still be active and the user still a member of it: suspending a tenant
// ends its dashboard sessions as it does its API keys.
func (u *Users) Authenticate(ctx context.Context, token, csrf string, unsafe bool) (*Principal, error) {
	if token == "" {
		return nil, ErrNoSession
	}
	var p Principal
	var csrfHash []byte
	var created, lastSeen, expires time.Time
	err := u.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT s.user_id, u.email, s.tenant_id, s.environment, s.csrf_hash, s.mfa_verified, s.reauth_at,
				s.created_at, s.last_seen_at, s.expires_at, m.role, m.refund_limit,
				u.must_change_password, u.mfa_enabled, coalesce(t.settings->>'require_mfa', '')
			FROM user_sessions s JOIN users u ON u.id = s.user_id
			JOIN memberships m ON m.user_id = s.user_id AND m.tenant_id = s.tenant_id
			JOIN tenants t ON t.id = s.tenant_id
			WHERE s.id_hash = $1 AND s.revoked_at IS NULL AND u.status = 'active' AND t.status = 'active'`, hashToken(token)).
			Scan(&p.UserID, &p.Email, &p.TenantID, &p.Environment, &csrfHash, &p.MFAVerified, &p.ReauthAt, &created, &lastSeen, &expires, &p.Role, &p.RefundLimit,
				&p.PasswordChangeRequired, &p.HasMFA, &p.TenantRequireMFA)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, err
	}
	now := u.now()
	if !u.live(now, created, lastSeen, expires) {
		return nil, ErrNoSession
	}
	if unsafe && (csrf == "" || subtle.ConstantTimeCompare(hashToken(csrf), csrfHash) != 1) {
		return nil, ErrCSRF
	}
	p.Kind = KindUser
	p.SessionHash = hashToken(token)
	if now.Sub(lastSeen) > time.Minute {
		_ = u.DB.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE user_sessions SET last_seen_at = $2 WHERE id_hash = $1`, p.SessionHash, now)
			return err
		})
	}
	return &p, nil
}

// SessionInfo describes one of a user's active dashboard sessions.
type SessionInfo struct {
	ID         string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
	Current    bool
}

// maxListedSessions bounds ListSessions (newest first).
const maxListedSessions = 100

// ListSessions returns the caller's own unexpired, unrevoked sessions, newest first.
func (u *Users) ListSessions(ctx context.Context, p *Principal) ([]SessionInfo, error) {
	now := u.now()
	out := []SessionInfo{}
	err := u.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id_hash, created_at, last_seen_at, expires_at, COALESCE(host(ip), ''), COALESCE(user_agent, '')
			FROM user_sessions WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2
			ORDER BY created_at DESC LIMIT $3`, p.UserID, now, maxListedSessions)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h []byte
			var s SessionInfo
			if err := rows.Scan(&h, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt, &s.IP, &s.UserAgent); err != nil {
				return err
			}
			if !u.live(now, s.CreatedAt, s.LastSeenAt, s.ExpiresAt) {
				continue
			}
			if e := s.CreatedAt.Add(u.maxAge()); e.Before(s.ExpiresAt) {
				s.ExpiresAt = e // the configured maximum is now shorter than at sign-in
			}
			s.ID, s.Current = SessionID(h), subtle.ConstantTimeCompare(h, p.SessionHash) == 1
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// RevokeSession revokes one of the caller's own sessions by its public id. Another user's
// session, an unknown id and an already revoked session all return ErrSessionNotFound.
// current reports that the caller revoked the session it is using.
func (u *Users) RevokeSession(ctx context.Context, p *Principal, id string) (current bool, err error) {
	err = u.DB.System(ctx, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id_hash FROM user_sessions WHERE user_id = $1 AND revoked_at IS NULL`, p.UserID)
		if err != nil {
			return err
		}
		var target []byte
		for rows.Next() {
			var h []byte
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return err
			}
			if SessionID(h) == id {
				target = h
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if target == nil {
			return ErrSessionNotFound
		}
		current = subtle.ConstantTimeCompare(target, p.SessionHash) == 1
		_, err = tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE id_hash = $1 AND user_id = $2`, target, p.UserID)
		return err
	})
	return current, err
}

// Logout revokes a session.
func (u *Users) Logout(ctx context.Context, sessionHash []byte) error {
	return u.DB.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE id_hash = $1`, sessionHash)
		return err
	})
}

// SwitchContext changes the session's active tenant/environment (must be a member).
func (u *Users) SwitchContext(ctx context.Context, p *Principal, tenantID, env string) error {
	if env != "test" && env != "live" {
		return errors.New("environment must be test or live")
	}
	return u.DB.System(ctx, func(tx db.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships m JOIN tenants t ON t.id = m.tenant_id
			WHERE m.user_id = $1 AND m.tenant_id = $2 AND t.status = 'active')`, p.UserID, tenantID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("not a member of this tenant")
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET tenant_id = $2, environment = $3 WHERE id_hash = $1`, p.SessionHash, tenantID, env)
		return err
	})
}

// Reauthenticate is ReauthenticateWith with an optional TOTP code.
func (u *Users) Reauthenticate(ctx context.Context, p *Principal, password, totp string) error {
	_, err := u.ReauthenticateWith(ctx, p, password, Factor{TOTP: totp})
	return err
}

// ReauthenticateWith confirms the password (and a second factor when the account has one),
// stamps reauth_at and returns the factor method used ("" for none). A verified factor also
// marks the session mfa_verified: that is how a session older than the account's factor passes
// a tenant's MFA requirement. Wrong passwords and factors count towards the lockout like failed
// sign-ins (an *AuthFailure is returned), and a locked account cannot re-authenticate. A missing
// factor returns an *MFAChallenge and is not counted.
func (u *Users) ReauthenticateWith(ctx context.Context, p *Principal, password string, f Factor) (method string, err error) {
	err = again(func() (err error) {
		method, err = u.reauthenticate(ctx, p, password, f)
		return err
	})
	return method, err
}

func (u *Users) reauthenticate(ctx context.Context, p *Principal, password string, f Factor) (string, error) {
	var fail *AuthFailure
	var chal *MFAChallenge
	method := ""
	check, err := u.checkPassword(ctx, "id = $1", p.UserID, password)
	if err != nil {
		return "", err
	}
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var hash *string
		var mfa bool
		var locked *time.Time
		if err := tx.QueryRow(ctx, `SELECT password_hash, mfa_enabled, locked_until FROM users WHERE id = $1 FOR UPDATE`, p.UserID).
			Scan(&hash, &mfa, &locked); err != nil {
			return err
		}
		now := u.now()
		locked, err := lockedUntil(ctx, tx, p.UserID, locked)
		if err != nil {
			return err
		}
		fails := func(e error, reason string, count bool) error {
			f, ferr := u.failure(ctx, tx, e, reason, p.UserID, p.TenantID, count, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if locked != nil && locked.After(now) {
			return fails(ErrLocked, FailLocked, false)
		}
		ok, upgraded, err := check.result(hash)
		if err != nil {
			return err
		}
		if !ok {
			return fails(ErrBadCredentials, FailBadCredentials, true)
		}
		if mfa {
			var err error
			if f.Empty() {
				chal, err = u.challenge(ctx, tx, p.UserID, purposeReauth, now)
				return err // nil commits the stored WebAuthn challenge
			}
			if method, err = u.verifyFactor(ctx, tx, p.UserID, p.Email, purposeReauth, f, now); errors.Is(err, ErrBadMFA) {
				return fails(ErrBadMFA, MFAFailReason(err), true)
			} else if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = COALESCE(NULLIF($2::text, ''), password_hash),
			password_pepper_id = CASE WHEN $2::text <> '' THEN $3::text ELSE password_pepper_id END WHERE id = $1`, p.UserID, upgraded, u.pepperID()); err != nil {
			return err
		}
		if err := clearFailures(ctx, tx, p.UserID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE user_sessions SET reauth_at = now(), mfa_verified = mfa_verified OR $2 WHERE id_hash = $1`, p.SessionHash, method != "")
		return err
	})
	switch {
	case err != nil:
		return "", err
	case fail != nil:
		return "", fail
	case chal != nil:
		return "", chal
	}
	return method, nil
}

// ChangePassword sets a new password (requires the current one) and revokes other sessions. A
// wrong current password counts towards the lockout (an *AuthFailure is returned): otherwise it
// would be a guessing oracle that bypasses it. A new password the policy refuses returns a
// *PasswordError (CheckNewPassword).
func (u *Users) ChangePassword(ctx context.Context, p *Principal, current, next string) error {
	if next == current {
		return &PasswordError{Message: "choose a password that differs from the current one"}
	}
	if err := u.CheckNewPassword(ctx, next, p.Email); err != nil {
		return err
	}
	newHash, err := u.newHash(ctx, next)
	if err != nil {
		return err
	}
	return again(func() error { return u.changePassword(ctx, p, current, newHash) })
}

func (u *Users) changePassword(ctx context.Context, p *Principal, current, newHash string) error {
	check, err := u.checkPassword(ctx, "id = $1", p.UserID, current)
	if err != nil {
		return err
	}
	var fail *AuthFailure
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var hash *string
		var locked *time.Time
		if err := tx.QueryRow(ctx, `SELECT password_hash, locked_until FROM users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&hash, &locked); err != nil {
			return err
		}
		now := u.now()
		locked, err := lockedUntil(ctx, tx, p.UserID, locked)
		if err != nil {
			return err
		}
		if locked != nil && locked.After(now) {
			fail = &AuthFailure{Err: ErrLocked, Reason: FailLocked, UserID: p.UserID, TenantID: p.TenantID}
			return nil
		}
		ok, _, err := check.result(hash)
		if err != nil {
			return err
		}
		if !ok {
			f, ferr := u.failure(ctx, tx, ErrBadCredentials, FailBadCredentials, p.UserID, p.TenantID, true, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_pepper_id = $3, password_changed_at = now(),
			must_change_password = false WHERE id = $1`, p.UserID, newHash, u.pepperID()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND id_hash <> $2 AND revoked_at IS NULL`,
			p.UserID, p.SessionHash); err != nil {
			return err
		}
		// Reset links issued before the change must not undo it.
		if _, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE user_id = $1 AND used_at IS NULL`, p.UserID); err != nil {
			return err
		}
		return u.notice(ctx, tx, p.UserID, p.Email, notify.EventPasswordChanged, "")
	})
	if err == nil && fail != nil {
		return fail
	}
	return err
}

// SetupMFA generates and stores a pending TOTP secret (enabled only after EnableTOTP).
// An account with security keys may add an authenticator app too, and one with an app may replace
// it: the old one works until the new one is confirmed.
func (u *Users) SetupMFA(ctx context.Context, p *Principal) (secret, uri string, err error) {
	secret = NewTOTPSecret()
	err = u.DB.System(ctx, func(tx db.Tx) error {
		enc, err := u.EncryptMFA(ctx, tx, p.UserID, []byte(secret))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE users SET mfa_pending_enc = $2 WHERE id = $1`, p.UserID, enc)
		return err
	})
	return secret, TOTPURI(secret, p.Email, "PayMesh"), err
}

// EnableMFA is EnableTOTP without returning the recovery codes.
func (u *Users) EnableMFA(ctx context.Context, p *Principal, code string) error {
	_, err := u.EnableTOTP(ctx, p, code)
	return err
}

// EnableTOTP confirms a code for the pending secret and turns the authenticator app on, in place of
// the one the account had. With
// the account's first factor, recovery codes are created and returned (shown once). The session
// becomes mfa_verified. A wrong code counts towards the lockout (an *AuthFailure is returned);
// a locked account cannot enable MFA.
func (u *Users) EnableTOTP(ctx context.Context, p *Principal, code string) ([]string, error) {
	var fail *AuthFailure
	var codes []string
	err := u.DB.System(ctx, func(tx db.Tx) error {
		var enc []byte
		var locked *time.Time
		if err := tx.QueryRow(ctx, `SELECT CASE WHEN totp_enabled THEN mfa_pending_enc ELSE coalesce(mfa_pending_enc, mfa_secret_enc) END,
			locked_until FROM users WHERE id = $1 FOR UPDATE`, p.UserID).
			Scan(&enc, &locked); err != nil {
			return err
		}
		now := u.now()
		locked, err := lockedUntil(ctx, tx, p.UserID, locked)
		if err != nil {
			return err
		}
		if locked != nil && locked.After(now) {
			fail = &AuthFailure{Err: ErrLocked, Reason: FailLocked, UserID: p.UserID, TenantID: p.TenantID}
			return nil
		}
		if enc == nil {
			return errors.New("call MFA setup first")
		}
		secret, err := u.DecryptMFA(ctx, tx, p.UserID, enc)
		if err != nil {
			return err
		}
		step, ok := VerifyTOTP(string(secret), code, now, 0) // a new secret: no code of it was used yet
		if !ok {
			f, ferr := u.failure(ctx, tx, ErrBadMFA, FailMFA, p.UserID, p.TenantID, true, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET totp_enabled = true, mfa_enabled = true, mfa_secret_enc = $3, mfa_pending_enc = NULL,
			mfa_last_step = $2 WHERE id = $1`, p.UserID, step, enc); err != nil {
			return err
		}
		if codes, err = u.factorAdded(ctx, tx, p); err != nil {
			return err
		}
		return u.notice(ctx, tx, p.UserID, p.Email, notify.EventTOTPEnabled, "")
	})
	if err != nil {
		return nil, err
	}
	if fail != nil {
		return nil, fail
	}
	return codes, nil
}

// Invite and AcceptInvite: see invitations.go.

// PurgeSessions deletes expired sessions, WebAuthn challenges and password reset tokens
// (maintenance).
func PurgeSessions(ctx context.Context, d *db.DB) error {
	return d.System(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE expires_at < now() - interval '1 day' OR revoked_at < now() - interval '1 day'`); err != nil {
			return err
		}
		return purgeRecovery(ctx, tx)
	})
}

// FormatStep is exposed for tests.
func FormatStep(s int64) string { return strconv.FormatInt(s, 10) }
