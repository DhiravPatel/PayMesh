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
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/ids"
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
)

// AuthFailure is returned for a failed sign-in, re-authentication or MFA confirmation. It wraps
// the error callers map to a response (ErrBadCredentials, ErrLocked, ErrBadMFA) and carries
// what the audit log records about the attempt (09 §9.3).
type AuthFailure struct {
	Err      error
	Reason   string // FailBadCredentials, FailLocked, FailMFA or FailTenantInactive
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
	ID          string     `json:"id"`
	Object      string     `json:"object"`
	Email       string     `json:"email"`
	Name        string     `json:"name,omitempty"`
	Role        string     `json:"role,omitempty"`
	Status      string     `json:"status"`
	MFAEnabled  bool       `json:"mfa_enabled"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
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
	// Breach, when set, refuses new passwords found in a breach corpus (CheckNewPassword).
	Breach BreachChecker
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
func countFailure(ctx context.Context, tx db.Tx, userID string, now time.Time) (bool, error) {
	var n int
	if err := tx.QueryRow(ctx, `UPDATE users SET failed_logins = failed_logins + 1 WHERE id = $1 RETURNING failed_logins`, userID).Scan(&n); err != nil {
		return false, err
	}
	if n < maxFailedLogins {
		return false, nil
	}
	_, err := tx.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = $2 WHERE id = $1`, userID, now.Add(LockoutDuration))
	return err == nil, err
}

// failure builds the AuthFailure for userID, counting it towards the lockout when count is set.
func failure(ctx context.Context, tx db.Tx, err error, reason, userID, tenantID string, count bool, now time.Time) (*AuthFailure, error) {
	f := &AuthFailure{Err: err, Reason: reason, UserID: userID, TenantID: tenantID}
	if count {
		locked, err := countFailure(ctx, tx, userID, now)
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
	return &User{ID: id, Object: "user", Email: email, Name: name, Role: role, Status: status, CreatedAt: created}, nil
}

// LoginResult is returned by Login.
type LoginResult struct {
	Session *Session
	User    *User
}

// Login verifies credentials (and TOTP when enabled) and creates a session in the user's oldest
// active tenant. A missing code for an MFA user returns ErrMFARequired without creating a
// session. Every other failure is an *AuthFailure wrapping ErrBadCredentials, ErrLocked or
// ErrBadMFA; a user with no active tenant gets ErrBadCredentials like a wrong password.
func (u *Users) Login(ctx context.Context, email, password, totp string, ip netip.Addr, ua string) (*LoginResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var (
		id, status string
		hash       *string
		mfaEnabled bool
		mfaEnc     []byte
		lastStep   int64
		locked     *time.Time
		name       *string
		created    time.Time
	)
	var res *LoginResult
	var fail *AuthFailure
	err := u.DB.System(ctx, func(tx db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id, status, password_hash, mfa_enabled, mfa_secret_enc, mfa_last_step, locked_until, name, created_at
			FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&id, &status, &hash, &mfaEnabled, &mfaEnc, &lastStep, &locked, &name, &created)
		if errors.Is(err, pgx.ErrNoRows) {
			u.dummyVerify(password)
			fail = &AuthFailure{Err: ErrBadCredentials, Reason: FailBadCredentials}
			return nil
		}
		if err != nil {
			return err
		}
		now := u.now()
		tenantID, tenantActive, err := loginTenant(ctx, tx, id)
		if err != nil {
			return err
		}
		fails := func(e error, reason string, count bool) error {
			f, ferr := failure(ctx, tx, e, reason, id, tenantID, count, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		// Every failure path runs one Argon2id verification, so the response time does not tell
		// an unknown address from a locked, invited or disabled account.
		if locked != nil && locked.After(now) {
			u.dummyVerify(password)
			return fails(ErrLocked, FailLocked, false)
		}
		if status != "active" || hash == nil {
			u.dummyVerify(password)
			return fails(ErrBadCredentials, FailBadCredentials, true)
		}
		ok, upgraded := u.verifyPassword(*hash, password)
		if !ok {
			return fails(ErrBadCredentials, FailBadCredentials, true)
		}
		if !tenantActive {
			// Suspended or closed tenants: no dashboard access, like their API keys.
			return fails(ErrBadCredentials, FailTenantInactive, false)
		}
		if mfaEnabled {
			if strings.TrimSpace(totp) == "" {
				return ErrMFARequired
			}
			if u.DecryptMFA == nil {
				return errors.New("MFA decryption not configured")
			}
			secret, err := u.DecryptMFA(ctx, tx, id, mfaEnc)
			if err != nil {
				return err
			}
			step, ok := VerifyTOTP(string(secret), totp, now, lastStep)
			if !ok {
				return fails(ErrBadMFA, FailMFA, true)
			}
			lastStep = step
		}
		s, err := u.createSession(ctx, tx, id, tenantID, "test", mfaEnabled, ip, ua, now)
		if err != nil {
			return err
		}
		// A legacy hash is rewritten in the peppered format (password.go).
		if _, err := tx.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = NULL, last_login_at = now(), mfa_last_step = $2,
			password_hash = COALESCE(NULLIF($3, ''), password_hash) WHERE id = $1`, id, lastStep, upgraded); err != nil {
			return err
		}
		usr := &User{ID: id, Object: "user", Email: email, Status: status, MFAEnabled: mfaEnabled, CreatedAt: created}
		if name != nil {
			usr.Name = *name
		}
		res = &LoginResult{Session: s, User: usr}
		return nil
	})
	if err == nil && fail != nil {
		return nil, fail
	}
	return res, err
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
				s.created_at, s.last_seen_at, s.expires_at, m.role, m.refund_limit
			FROM user_sessions s JOIN users u ON u.id = s.user_id
			JOIN memberships m ON m.user_id = s.user_id AND m.tenant_id = s.tenant_id
			JOIN tenants t ON t.id = s.tenant_id
			WHERE s.id_hash = $1 AND s.revoked_at IS NULL AND u.status = 'active' AND t.status = 'active'`, hashToken(token)).
			Scan(&p.UserID, &p.Email, &p.TenantID, &p.Environment, &csrfHash, &p.MFAVerified, &p.ReauthAt, &created, &lastSeen, &expires, &p.Role, &p.RefundLimit)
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

// Reauthenticate confirms the password (and TOTP) and stamps reauth_at. Wrong passwords and
// codes count towards the lockout like failed sign-ins (an *AuthFailure is returned), and a
// locked account cannot re-authenticate. A missing code for an MFA user returns ErrMFARequired
// and is not counted.
func (u *Users) Reauthenticate(ctx context.Context, p *Principal, password, totp string) error {
	var fail *AuthFailure
	err := u.DB.System(ctx, func(tx db.Tx) error {
		var hash *string
		var mfa bool
		var enc []byte
		var last int64
		var locked *time.Time
		if err := tx.QueryRow(ctx, `SELECT password_hash, mfa_enabled, mfa_secret_enc, mfa_last_step, locked_until FROM users WHERE id = $1 FOR UPDATE`, p.UserID).
			Scan(&hash, &mfa, &enc, &last, &locked); err != nil {
			return err
		}
		now := u.now()
		fails := func(e error, reason string, count bool) error {
			f, ferr := failure(ctx, tx, e, reason, p.UserID, p.TenantID, count, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if locked != nil && locked.After(now) {
			return fails(ErrLocked, FailLocked, false)
		}
		if hash == nil {
			u.dummyVerify(password)
			return fails(ErrBadCredentials, FailBadCredentials, true)
		}
		ok, upgraded := u.verifyPassword(*hash, password)
		if !ok {
			return fails(ErrBadCredentials, FailBadCredentials, true)
		}
		if mfa {
			if strings.TrimSpace(totp) == "" {
				return ErrMFARequired
			}
			if u.DecryptMFA == nil {
				return errors.New("MFA decryption not configured")
			}
			secret, err := u.DecryptMFA(ctx, tx, p.UserID, enc)
			if err != nil {
				return err
			}
			step, ok := VerifyTOTP(string(secret), totp, now, last)
			if !ok {
				return fails(ErrBadMFA, FailMFA, true)
			}
			last = step
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET failed_logins = 0, mfa_last_step = $2, password_hash = COALESCE(NULLIF($3, ''), password_hash)
			WHERE id = $1`, p.UserID, last, upgraded); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET reauth_at = now() WHERE id_hash = $1`, p.SessionHash)
		return err
	})
	if err == nil && fail != nil {
		return fail
	}
	return err
}

// ChangePassword sets a new password (requires the current one) and revokes other sessions. A
// wrong current password counts towards the lockout (an *AuthFailure is returned): otherwise it
// would be a guessing oracle that bypasses it. A new password the policy refuses returns a
// *PasswordError (CheckNewPassword).
func (u *Users) ChangePassword(ctx context.Context, p *Principal, current, next string) error {
	if err := u.CheckNewPassword(ctx, next, p.Email); err != nil {
		return err
	}
	newHash, err := u.HashPassword(next)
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
		if locked != nil && locked.After(now) {
			fail = &AuthFailure{Err: ErrLocked, Reason: FailLocked, UserID: p.UserID, TenantID: p.TenantID}
			return nil
		}
		stored := dummyHash // no password yet: still one verification, which fails
		if hash != nil {
			stored = *hash
		}
		if ok, _ := u.verifyPassword(stored, current); !ok || hash == nil {
			f, ferr := failure(ctx, tx, ErrBadCredentials, FailBadCredentials, p.UserID, p.TenantID, true, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_changed_at = now() WHERE id = $1`, p.UserID, newHash); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND id_hash <> $2 AND revoked_at IS NULL`, p.UserID, p.SessionHash)
		return err
	})
	if err == nil && fail != nil {
		return fail
	}
	return err
}

// SetupMFA generates and stores a pending TOTP secret (enabled only after EnableMFA).
func (u *Users) SetupMFA(ctx context.Context, p *Principal) (secret, uri string, err error) {
	secret = NewTOTPSecret()
	err = u.DB.System(ctx, func(tx db.Tx) error {
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT mfa_enabled FROM users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&enabled); err != nil {
			return err
		}
		if enabled {
			return errors.New("MFA is already enabled")
		}
		enc, err := u.EncryptMFA(ctx, tx, p.UserID, []byte(secret))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE users SET mfa_secret_enc = $2 WHERE id = $1`, p.UserID, enc)
		return err
	})
	return secret, TOTPURI(secret, p.Email, "PayMesh"), err
}

// EnableMFA confirms a code for the pending secret and enables MFA. A wrong code counts towards
// the lockout (an *AuthFailure is returned); a locked account cannot enable MFA.
func (u *Users) EnableMFA(ctx context.Context, p *Principal, code string) error {
	var fail *AuthFailure
	err := u.DB.System(ctx, func(tx db.Tx) error {
		var enc []byte
		var last int64
		var locked *time.Time
		if err := tx.QueryRow(ctx, `SELECT mfa_secret_enc, mfa_last_step, locked_until FROM users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&enc, &last, &locked); err != nil {
			return err
		}
		now := u.now()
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
		step, ok := VerifyTOTP(string(secret), code, now, last)
		if !ok {
			f, ferr := failure(ctx, tx, ErrBadMFA, FailMFA, p.UserID, p.TenantID, true, now)
			fail = f
			return ferr // nil commits the failure counter
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET mfa_enabled = true, mfa_last_step = $2 WHERE id = $1`, p.UserID, step); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE user_sessions SET mfa_verified = true WHERE id_hash = $1`, p.SessionHash)
		return err
	})
	if err == nil && fail != nil {
		return fail
	}
	return err
}

// Invite and AcceptInvite: see invitations.go.

// PurgeSessions deletes expired sessions (maintenance).
func PurgeSessions(ctx context.Context, d *db.DB) error {
	return d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE expires_at < now() - interval '1 day' OR revoked_at < now() - interval '1 day'`)
		return err
	})
}

// FormatStep is exposed for tests.
func FormatStep(s int64) string { return strconv.FormatInt(s, 10) }
