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

// Password policy.
const (
	MinPasswordLength = 12
	MaxPasswordLength = 256
	maxFailedLogins   = 10
	lockoutDuration   = 15 * time.Minute
)

// Session lifetimes.
const (
	SessionIdle     = 12 * time.Hour
	SessionAbsolute = 7 * 24 * time.Hour
	CookieName      = "paymesh_session"
)

// Errors.
var (
	ErrBadCredentials = errors.New("invalid email or password")
	ErrLocked         = errors.New("account temporarily locked after repeated failures")
	ErrMFARequired    = errors.New("mfa_required")
	ErrBadMFA         = errors.New("invalid MFA code")
	ErrWeakPassword   = fmt.Errorf("password must be %d–%d characters", MinPasswordLength, MaxPasswordLength)
	ErrNoSession      = errors.New("no valid session")
	ErrCSRF           = errors.New("csrf_token_invalid")
)

// HashPassword returns a PHC-formatted Argon2id hash.
func HashPassword(pw string) (string, error) {
	if l := len([]rune(pw)); l < MinPasswordLength || len(pw) > MaxPasswordLength {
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

// VerifyPassword checks a password against a PHC Argon2id hash.
func VerifyPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || m > 1<<21 || t > 20 {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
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
}

func (u *Users) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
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

// Login verifies credentials (and TOTP when enabled) and creates a session. A missing code for an
// MFA user returns ErrMFARequired without creating a session.
func (u *Users) Login(ctx context.Context, email, password, totp string, ip netip.Addr, ua string) (*LoginResult, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var (
		id, status string
		hash       *string
		mfaEnabled bool
		mfaEnc     []byte
		lastStep   int64
		failed     int
		locked     *time.Time
		name       *string
		created    time.Time
	)
	var res *LoginResult
	var loginErr error
	err := u.DB.System(ctx, func(tx db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT id, status, password_hash, mfa_enabled, mfa_secret_enc, mfa_last_step, failed_logins, locked_until, name, created_at
			FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&id, &status, &hash, &mfaEnabled, &mfaEnc, &lastStep, &failed, &locked, &name, &created)
		if errors.Is(err, pgx.ErrNoRows) {
			VerifyPassword(dummyHash, password)
			return ErrBadCredentials
		}
		if err != nil {
			return err
		}
		now := u.now()
		if locked != nil && locked.After(now) {
			return ErrLocked
		}
		if status != "active" || hash == nil || !VerifyPassword(*hash, password) {
			failed++
			var lockUntil *time.Time
			if failed >= maxFailedLogins {
				t := now.Add(lockoutDuration)
				lockUntil, failed = &t, 0
			}
			if _, err := tx.Exec(ctx, `UPDATE users SET failed_logins = $2, locked_until = $3 WHERE id = $1`, id, failed, lockUntil); err != nil {
				return err
			}
			loginErr = ErrBadCredentials
			return nil // commit the failure counter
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
				failed++
				if _, err := tx.Exec(ctx, `UPDATE users SET failed_logins = $2 WHERE id = $1`, id, failed); err != nil {
					return err
				}
				loginErr = ErrBadMFA
				return nil
			}
			lastStep = step
		}
		var tenantID string
		_ = tx.QueryRow(ctx, `SELECT tenant_id FROM memberships WHERE user_id = $1 ORDER BY created_at LIMIT 1`, id).Scan(&tenantID)
		s, err := createSession(ctx, tx, id, tenantID, "test", mfaEnabled, ip, ua, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = NULL, last_login_at = now(), mfa_last_step = $2 WHERE id = $1`, id, lastStep); err != nil {
			return err
		}
		usr := &User{ID: id, Object: "user", Email: email, Status: status, MFAEnabled: mfaEnabled, CreatedAt: created}
		if name != nil {
			usr.Name = *name
		}
		res = &LoginResult{Session: s, User: usr}
		return nil
	})
	if err == nil && loginErr != nil {
		return nil, loginErr
	}
	return res, err
}

func createSession(ctx context.Context, tx db.Tx, userID, tenantID, env string, mfa bool, ip netip.Addr, ua string, now time.Time) (*Session, error) {
	tok, csrf := newToken(), newToken()
	exp := now.Add(SessionAbsolute)
	var ipv any
	if ip.IsValid() {
		ipv = ip
	}
	if len(ua) > 512 {
		ua = ua[:512]
	}
	_, err := tx.Exec(ctx, `INSERT INTO user_sessions (id_hash, user_id, tenant_id, environment, csrf_hash, mfa_verified, reauth_at, ip, user_agent, expires_at)
		VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8,$9,$10)`,
		hashToken(tok), userID, tenantID, env, hashToken(csrf), mfa, now, ipv, ua, exp)
	if err != nil {
		return nil, err
	}
	return &Session{Token: tok, CSRF: csrf, UserID: userID, TenantID: tenantID, Environment: env, MFAVerified: mfa, ExpiresAt: exp}, nil
}

// Authenticate resolves a session cookie. For unsafe methods the CSRF token must match.
func (u *Users) Authenticate(ctx context.Context, token, csrf string, unsafe bool) (*Principal, error) {
	if token == "" {
		return nil, ErrNoSession
	}
	var p Principal
	var csrfHash []byte
	var lastSeen, expires time.Time
	var tenantID *string
	var role *string
	var limit *int64
	err := u.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT s.user_id, u.email, s.tenant_id, s.environment, s.csrf_hash, s.mfa_verified, s.reauth_at, s.last_seen_at, s.expires_at,
				m.role, m.refund_limit
			FROM user_sessions s JOIN users u ON u.id = s.user_id
			LEFT JOIN memberships m ON m.user_id = s.user_id AND m.tenant_id = s.tenant_id
			WHERE s.id_hash = $1 AND s.revoked_at IS NULL AND u.status = 'active'`, hashToken(token)).
			Scan(&p.UserID, &p.Email, &tenantID, &p.Environment, &csrfHash, &p.MFAVerified, &p.ReauthAt, &lastSeen, &expires, &role, &limit)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, err
	}
	now := u.now()
	if now.After(expires) || now.Sub(lastSeen) > SessionIdle {
		return nil, ErrNoSession
	}
	if unsafe && (csrf == "" || subtle.ConstantTimeCompare(hashToken(csrf), csrfHash) != 1) {
		return nil, ErrCSRF
	}
	p.Kind = KindUser
	p.SessionHash = hashToken(token)
	if tenantID != nil {
		p.TenantID = *tenantID
	}
	if role != nil {
		p.Role = *role
	}
	p.RefundLimit = limit
	if now.Sub(lastSeen) > time.Minute {
		_ = u.DB.System(ctx, func(tx db.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE user_sessions SET last_seen_at = now() WHERE id_hash = $1`, p.SessionHash)
			return err
		})
	}
	return &p, nil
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
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships WHERE user_id = $1 AND tenant_id = $2)`, p.UserID, tenantID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("not a member of this tenant")
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET tenant_id = $2, environment = $3 WHERE id_hash = $1`, p.SessionHash, tenantID, env)
		return err
	})
}

// Reauthenticate confirms the password (and TOTP) and stamps reauth_at.
func (u *Users) Reauthenticate(ctx context.Context, p *Principal, password, totp string) error {
	return u.DB.System(ctx, func(tx db.Tx) error {
		var hash *string
		var mfa bool
		var enc []byte
		var last int64
		if err := tx.QueryRow(ctx, `SELECT password_hash, mfa_enabled, mfa_secret_enc, mfa_last_step FROM users WHERE id = $1 FOR UPDATE`, p.UserID).
			Scan(&hash, &mfa, &enc, &last); err != nil {
			return err
		}
		if hash == nil || !VerifyPassword(*hash, password) {
			return ErrBadCredentials
		}
		if mfa {
			secret, err := u.DecryptMFA(ctx, tx, p.UserID, enc)
			if err != nil {
				return err
			}
			step, ok := VerifyTOTP(string(secret), totp, u.now(), last)
			if !ok {
				return ErrBadMFA
			}
			if _, err := tx.Exec(ctx, `UPDATE users SET mfa_last_step = $2 WHERE id = $1`, p.UserID, step); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET reauth_at = now() WHERE id_hash = $1`, p.SessionHash)
		return err
	})
}

// ChangePassword sets a new password (requires the current one) and revokes other sessions.
func (u *Users) ChangePassword(ctx context.Context, p *Principal, current, next string) error {
	newHash, err := HashPassword(next)
	if err != nil {
		return err
	}
	return u.DB.System(ctx, func(tx db.Tx) error {
		var hash *string
		if err := tx.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&hash); err != nil {
			return err
		}
		if hash == nil || !VerifyPassword(*hash, current) {
			return ErrBadCredentials
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, password_changed_at = now() WHERE id = $1`, p.UserID, newHash); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now() WHERE user_id = $1 AND id_hash <> $2 AND revoked_at IS NULL`, p.UserID, p.SessionHash)
		return err
	})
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

// EnableMFA confirms a code for the pending secret and enables MFA.
func (u *Users) EnableMFA(ctx context.Context, p *Principal, code string) error {
	return u.DB.System(ctx, func(tx db.Tx) error {
		var enc []byte
		var last int64
		if err := tx.QueryRow(ctx, `SELECT mfa_secret_enc, mfa_last_step FROM users WHERE id = $1 FOR UPDATE`, p.UserID).Scan(&enc, &last); err != nil {
			return err
		}
		if enc == nil {
			return errors.New("call MFA setup first")
		}
		secret, err := u.DecryptMFA(ctx, tx, p.UserID, enc)
		if err != nil {
			return err
		}
		step, ok := VerifyTOTP(string(secret), code, u.now(), last)
		if !ok {
			return ErrBadMFA
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET mfa_enabled = true, mfa_last_step = $2 WHERE id = $1`, p.UserID, step); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE user_sessions SET mfa_verified = true WHERE id_hash = $1`, p.SessionHash)
		return err
	})
}

// Invite creates an invitation token for an invited user (returned once).
func Invite(ctx context.Context, tx db.Tx, userID, tenantID, by string, ttl time.Duration) (string, error) {
	tok := newToken()
	_, err := tx.Exec(ctx, `INSERT INTO user_invitations (token_hash, user_id, tenant_id, expires_at, created_by) VALUES ($1,$2,$3,$4,NULLIF($5,''))`,
		hashToken(tok), userID, tenantID, time.Now().Add(ttl), by)
	return tok, err
}

// AcceptInvite sets the password of an invited user.
func (u *Users) AcceptInvite(ctx context.Context, token, password string) error {
	h, err := HashPassword(password)
	if err != nil {
		return err
	}
	return u.DB.System(ctx, func(tx db.Tx) error {
		var userID string
		err := tx.QueryRow(ctx, `UPDATE user_invitations SET used_at = now() WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now() RETURNING user_id`,
			hashToken(token)).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("invitation invalid or expired")
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE users SET password_hash = $2, status = 'active', password_changed_at = now() WHERE id = $1`, userID, h)
		return err
	})
}

// PurgeSessions deletes expired sessions (maintenance).
func PurgeSessions(ctx context.Context, d *db.DB) error {
	return d.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM user_sessions WHERE expires_at < now() - interval '1 day' OR revoked_at < now() - interval '1 day'`)
		return err
	})
}

// FormatStep is exposed for tests.
func FormatStep(s int64) string { return strconv.FormatInt(s, 10) }
