package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/webauthn"
)

// Dashboard authentication (09 §9.5, IMPLEMENTATION_NOTES §2). These endpoints use the session
// cookie only (no API keys) and take no Idempotency-Key.
func (s *Server) authRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/auth/login", s.login)
	httpx.Route(m, "POST /v1/auth/passkey/options", s.passkeyOptions)
	httpx.Route(m, "POST /v1/auth/passkey/login", s.passkeyLogin)
	httpx.Route(m, "POST /v1/auth/logout", s.logout)
	httpx.Route(m, "GET /v1/auth/session", s.session)
	httpx.Route(m, "GET /v1/auth/sessions", s.listSessions)
	httpx.Route(m, "DELETE /v1/auth/sessions/{id}", s.revokeSession)
	httpx.Route(m, "POST /v1/auth/reauth", s.reauth)
	httpx.Route(m, "POST /v1/auth/password", s.changePassword)
	httpx.Route(m, "POST /v1/auth/mfa/setup", s.mfaSetup)
	httpx.Route(m, "POST /v1/auth/mfa/enable", s.mfaEnable)
	httpx.Route(m, "POST /v1/auth/invitations/accept", s.acceptInvitation)
	httpx.Route(m, "POST /v1/auth/password/forgot", s.forgotPassword)
	httpx.Route(m, "POST /v1/auth/password/reset", s.resetPassword)
	httpx.Route(m, "GET /v1/auth/mfa", s.mfaStatus)
	httpx.Route(m, "POST /v1/auth/mfa/disable", s.mfaDisable)
	httpx.Route(m, "POST /v1/auth/mfa/recovery-codes", s.recoveryCodes)
	httpx.Route(m, "POST /v1/auth/webauthn/register/options", s.webauthnOptions)
	httpx.Route(m, "POST /v1/auth/webauthn/register", s.webauthnRegister)
	httpx.Route(m, "DELETE /v1/auth/webauthn/credentials/{id}", s.webauthnDelete)
}

type sessionUser struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	// MFAEnabled: the account has a second factor (an authenticator app or a security key).
	MFAEnabled  bool `json:"mfa_enabled"`
	TOTPEnabled bool `json:"totp_enabled"`
}

type membership struct {
	TenantID   string `json:"tenant_id"`
	TenantName string `json:"tenant_name"`
	Role       string `json:"role"`
}

// sessionOut is the AuthSession schema plus the session's current context.
type sessionOut struct {
	User              sessionUser  `json:"user"`
	Memberships       []membership `json:"memberships"`
	CSRFToken         string       `json:"csrf_token"`
	TenantID          string       `json:"tenant_id,omitempty"`
	Environment       string       `json:"environment"`
	Role              string       `json:"role,omitempty"`
	MFAVerified       bool         `json:"mfa_verified"`
	ReauthenticatedAt *Time        `json:"reauthenticated_at,omitempty"`
	ExpiresAt         *Time        `json:"expires_at,omitempty"`
	// Gates (sessionGate): what the session must do before it may use the rest of the API.
	PasswordChangeRequired bool   `json:"password_change_required"`
	MFAEnrollmentRequired  bool   `json:"mfa_enrollment_required"`
	TenantRequireMFA       string `json:"tenant_require_mfa"`
}

// csrfFor derives the CSRF token of a session: HMAC(page key, session hash). The stored
// session only keeps a hash of its CSRF token, so the token cannot be shown again; binding it
// deterministically to the session lets every tab (and every replica sharing PageKey) obtain
// the same token from GET /v1/auth/session instead of invalidating each other's.
func (s *Server) csrfFor(sessionHash []byte) string {
	m := hmac.New(sha256.New, s.pageKey)
	m.Write([]byte("paymesh-csrf\x00"))
	m.Write(sessionHash)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// bindCSRF stores the derived CSRF token's hash on the session.
// TODO(shared): replace with auth.Users.RotateCSRF once it exists (see package report).
func (s *Server) bindCSRF(r *http.Request, sessionHash []byte) (string, error) {
	tok := s.csrfFor(sessionHash)
	sum := sha256.Sum256([]byte(tok))
	err := s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		_, err := tx.Exec(r.Context(), `UPDATE user_sessions SET csrf_hash = $2 WHERE id_hash = $1 AND csrf_hash <> $2`, sessionHash, sum[:])
		return err
	})
	return tok, err
}

// sessionView renders a user's session in tenantID; mfaVerified is the session's state.
func (s *Server) sessionView(r *http.Request, userID, tenantID, csrf string, mfaVerified bool) (*sessionOut, error) {
	out := &sessionOut{CSRFToken: csrf, Memberships: []membership{}, TenantID: tenantID, MFAVerified: mfaVerified, TenantRequireMFA: "off"}
	err := s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		var name *string
		if err := tx.QueryRow(r.Context(), `SELECT id, email, name, mfa_enabled, totp_enabled, must_change_password FROM users WHERE id = $1`, userID).
			Scan(&out.User.ID, &out.User.Email, &name, &out.User.MFAEnabled, &out.User.TOTPEnabled, &out.PasswordChangeRequired); err != nil {
			return err
		}
		if name != nil {
			out.User.Name = *name
		}
		rows, err := tx.Query(r.Context(), `SELECT m.tenant_id, t.name, m.role, coalesce(t.settings->>'require_mfa', 'off') FROM memberships m JOIN tenants t ON t.id = m.tenant_id
			WHERE m.user_id = $1 AND t.status = 'active' ORDER BY m.created_at, m.tenant_id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m membership
			var require string
			if err := rows.Scan(&m.TenantID, &m.TenantName, &m.Role, &require); err != nil {
				return err
			}
			if m.TenantID == tenantID {
				out.Role, out.TenantRequireMFA = m.Role, require
				out.MFAEnrollmentRequired = !mfaVerified && auth.RequiresMFA(require, m.Role)
			}
			out.Memberships = append(out.Memberships, m)
		}
		return rows.Err()
	})
	return out, err
}

// secureCookies reports whether the session cookie is Secure on this request: https (directly
// or through a trusted proxy), or forced by PAYMESH_SESSION_SECURE_COOKIE.
func (s *Server) secureCookies(r *http.Request) bool { return s.cfg.SecureCookies || s.isHTTPS(r) }

// sessionCookieName is the session cookie's name on this request: auth.SecureCookieName
// (__Host- prefix) when the cookie is Secure, auth.CookieName on plain-http development. Only
// that name is read, so an unprefixed cookie planted over http or by a sibling subdomain is
// ignored on https.
func (s *Server) sessionCookieName(r *http.Request) string {
	if s.secureCookies(r) {
		return auth.SecureCookieName
	}
	return auth.CookieName
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	secure := s.secureCookies(r)
	// A __Host- cookie must be Secure, Path=/ and carry no Domain attribute.
	//nolint:gosec // G124: HttpOnly and SameSite are always set; Secure is set for https (and forced by PAYMESH_SESSION_SECURE_COOKIE), never on plain-http development
	c := &http.Cookie{Name: s.sessionCookieName(r), Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: secure}
	if token == "" {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0)
	} else {
		c.Expires = expires
	}
	http.SetCookie(w, c)
	if secure {
		// Drop the unprefixed cookie an earlier release set over https; it is no longer read.
		http.SetCookie(w, &http.Cookie{Name: auth.CookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
			Secure: true, MaxAge: -1, Expires: time.Unix(0, 0)})
	}
}

// deviceCookieName is the device cookie's name on this request (auth/devices.go).
func (s *Server) deviceCookieName(r *http.Request) string {
	if s.secureCookies(r) {
		return auth.SecureDeviceCookieName
	}
	return auth.DeviceCookieName
}

func (s *Server) setDeviceCookie(w http.ResponseWriter, r *http.Request, token string) {
	//nolint:gosec // G124: HttpOnly and SameSite are always set; Secure follows the session cookie (plain-http development only)
	http.SetCookie(w, &http.Cookie{Name: s.deviceCookieName(r), Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.secureCookies(r), MaxAge: int(auth.DeviceCookieMaxAge.Seconds())})
}

// errAccountLocked answers a signed-in caller whose account is locked after repeated failed
// password or code checks (sign-in itself answers like a wrong password instead).
func errAccountLocked() error {
	e := apierr.New("rate_limited", "too many failed attempts; try again in %d minutes", int(auth.LockoutDuration.Minutes()))
	e.RetryAfter = int(auth.LockoutDuration.Seconds())
	return e
}

// identifierHMAC is a keyed hash of a sign-in address that matched no user, so repeated attempts
// against one address correlate in the audit log without the address being stored.
func (s *Server) identifierHMAC(email string) string {
	m := hmac.New(sha256.New, s.pageKey)
	m.Write([]byte("paymesh-audit-identifier\x00"))
	m.Write([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// auditAuthFailure records a failed sign-in, re-authentication or MFA check (09 §9.3), and
// user.locked when that failure started a lockout. via names the endpoint when the action alone
// does not. Passwords and codes are never recorded; an unknown address only as identifier_hmac.
// The failure is also counted (ASVS V8.1.4), under via or the flow the action names.
func (s *Server) auditAuthFailure(r *http.Request, action string, err error, email, via string) {
	var f *auth.AuthFailure
	if !errors.As(err, &f) {
		return
	}
	kind := via
	if kind == "" {
		kind = strings.TrimSuffix(strings.TrimPrefix(action, "user."), "_failed") // login, reauth
	}
	s.sec.authFailure(kind, f.Reason)
	if f.LockedNow {
		s.sec.lockouts.With(kind).Inc()
	}
	if s.cfg.DB == nil {
		return
	}
	event := func(action string, details map[string]any) audit.Event {
		if via != "" {
			details["via"] = via
		}
		e := auditEvent(r, action, "user", f.UserID, details)
		if httpx.Principal(r) == nil { // sign-in: the actor is the account being signed in to
			e.TenantID, e.Environment, e.ActorType, e.ActorID = f.TenantID, "", audit.ActorUser, f.UserID
		}
		if f.UserID == "" {
			e.ObjectType = ""
		}
		return e
	}
	details := map[string]any{"reason": f.Reason}
	if f.UserID == "" && email != "" {
		details["identifier_hmac"] = s.identifierHMAC(email)
	}
	s.writeAudit(r, event(action, details))
	if f.LockedNow {
		s.writeAudit(r, event("user.locked", map[string]any{"trigger": action, "duration_seconds": int(auth.LockoutDuration.Seconds())}))
	}
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	factorFields
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	ip := httpx.ClientIP(r)
	if err := s.limitLogin(w, "ip|"+clientBlock(r)); err != nil {
		return err
	}
	var req loginRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Email == "" || req.Password == "" {
		return apierr.Invalid("email", "email and password are required")
	}
	if len(req.Password) > 1024 || len(req.Email) > 254 {
		return apierr.New("authentication_failed", "invalid email or password")
	}
	// A second bucket per account slows distributed guessing against one user.
	if err := s.limitAccount(w, r, "email", req.Email); err != nil {
		return err
	}
	f, err := req.factor()
	if err != nil {
		return err
	}
	device := ""
	if c, err := r.Cookie(s.deviceCookieName(r)); err == nil {
		device = c.Value
	}
	res, err := s.cfg.Users.SignIn(r.Context(), auth.SignIn{Email: req.Email, Password: req.Password, Factor: f, IP: ip,
		UserAgent: truncate(r.UserAgent(), 512), Device: device})
	s.auditAuthFailure(r, "user.login_failed", err, req.Email, "")
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrMFARequired):
		return mfaRequired(err)
	case errors.Is(err, auth.ErrBadMFA):
		return apierr.Param("authentication_failed", req.param(), "%s", req.wrongFactor())
	case errors.Is(err, auth.ErrBadCredentials), errors.Is(err, auth.ErrLocked):
		// Lockout is reported like a bad password so the response does not reveal which
		// accounts exist or are being attacked.
		return apierr.New("authentication_failed", "invalid email or password")
	default:
		return err
	}
	return s.signedIn(w, r, res)
}

// signedIn answers a successful sign-in (password or passkey): session and device cookies, the
// session view, and the audit entry.
func (s *Server) signedIn(w http.ResponseWriter, r *http.Request, res *auth.LoginResult) error {
	sum := sha256.Sum256([]byte(res.Session.Token))
	csrf, err := s.bindCSRF(r, sum[:])
	if err != nil {
		return err
	}
	out, err := s.sessionView(r, res.User.ID, res.Session.TenantID, csrf, res.Session.MFAVerified)
	if err != nil {
		return err
	}
	out.Environment = res.Session.Environment
	exp := Time(res.Session.ExpiresAt)
	out.ExpiresAt = &exp
	now := Time(s.cfg.Now())
	out.ReauthenticatedAt = &now
	s.setSessionCookie(w, r, res.Session.Token, res.Session.ExpiresAt)
	s.setDeviceCookie(w, r, res.DeviceToken)
	w.Header().Set("Cache-Control", "no-store")
	e := auditEvent(r, "user.login", "user", res.User.ID, map[string]any{"mfa": res.Session.MFAVerified,
		"method": res.Method, "new_device": res.NewDevice})
	e.TenantID, e.Environment, e.ActorType, e.ActorID = res.Session.TenantID, "", audit.ActorUser, res.User.ID
	s.writeAudit(r, e)
	if res.Method == auth.MethodRecoveryCode {
		e.Action, e.Details = "user.recovery_code_used", map[string]any{"via": "login"}
		s.writeAudit(r, e)
	}
	httpx.OK(w, out)
	return nil
}

// passkeyOptions starts a passkey sign-in (no address, no password).
func (s *Server) passkeyOptions(w http.ResponseWriter, r *http.Request) error {
	if err := s.limitLogin(w, "ip|"+clientBlock(r)); err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	opts, err := s.cfg.Users.PasskeyOptions(r.Context(), clientBlock(r))
	switch {
	case errors.Is(err, auth.ErrWebAuthnUnavailable):
		return apierr.New("service_unavailable", "%s", err.Error())
	case err != nil:
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, map[string]any{"publicKey": opts})
	return nil
}

type passkeyLoginRequest struct {
	Credential *webauthn.AssertionResponse `json:"credential"`
}

// passkeyLogin signs in with a passkey. Failures answer like a wrong password, without telling
// whether the passkey is known.
func (s *Server) passkeyLogin(w http.ResponseWriter, r *http.Request) error {
	if err := s.limitLogin(w, "ip|"+clientBlock(r)); err != nil {
		return err
	}
	var req passkeyLoginRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Credential == nil {
		return apierr.Invalid("credential", "credential is required")
	}
	device := ""
	if c, err := r.Cookie(s.deviceCookieName(r)); err == nil {
		device = c.Value
	}
	res, err := s.cfg.Users.SignInWithPasskey(r.Context(), auth.PasskeySignIn{Credential: req.Credential, IP: httpx.ClientIP(r),
		UserAgent: truncate(r.UserAgent(), 512), Device: device})
	s.auditAuthFailure(r, "user.login_failed", err, "", "passkey")
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrWebAuthnUnavailable):
		return apierr.New("service_unavailable", "%s", err.Error())
	case errors.Is(err, auth.ErrBadCredentials):
		return apierr.New("authentication_failed", "this passkey could not sign you in")
	default:
		return err
	}
	return s.signedIn(w, r, res)
}

// writeAudit writes a prepared event in its own transaction (failures are logged). The write
// outlives a client that disconnects, so an abandoned attempt is still recorded.
func (s *Server) writeAudit(r *http.Request, e audit.Event) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	err := s.cfg.DB.System(ctx, func(tx db.Tx) error {
		_, err := audit.Write(ctx, tx, e)
		return err
	})
	if err != nil {
		httpx.Logger(r.Context()).Error("audit write failed", "action", e.Action, "error", err)
	}
}

// logout revokes the session when the request carries a valid session and CSRF token, and
// always clears the cookie.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if p := httpx.Principal(r); p != nil && p.Kind == auth.KindUser && len(p.SessionHash) > 0 {
		if err := s.cfg.Users.Logout(r.Context(), p.SessionHash); err != nil {
			return err
		}
		s.audit(r, "user.logout", "user", p.UserID, nil)
	}
	s.setSessionCookie(w, r, "", time.Time{})
	httpx.NoContent(w)
	return nil
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) error {
	p, err := principal(r)
	if err != nil {
		return err
	}
	csrf, err := s.bindCSRF(r, p.SessionHash)
	if err != nil {
		return err
	}
	out, err := s.sessionView(r, p.UserID, p.TenantID, csrf, p.MFAVerified)
	if err != nil {
		return err
	}
	out.Environment, out.Role = p.Environment, p.Role
	out.ReauthenticatedAt = tptr(p.ReauthAt)
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, out)
	return nil
}

// dashboardSession is one of the caller's sessions (DashboardSession in api/openapi.yaml).
type dashboardSession struct {
	ID         string `json:"id"`
	Object     string `json:"object"`
	CreatedAt  Time   `json:"created_at"`
	LastSeenAt Time   `json:"last_seen_at"`
	ExpiresAt  Time   `json:"expires_at"`
	IP         string `json:"ip,omitempty"`
	UserAgent  string `json:"user_agent,omitempty"`
	Current    bool   `json:"current"`
}

// listSessions lists the caller's own active dashboard sessions, newest first (at most 100),
// so a user can spot and end a session they do not recognise.
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	p, err := principal(r)
	if err != nil {
		return err
	}
	list, err := s.cfg.Users.ListSessions(r.Context(), p)
	if err != nil {
		return err
	}
	out := make([]dashboardSession, 0, len(list))
	for _, x := range list {
		out = append(out, dashboardSession{ID: x.ID, Object: "dashboard_session", CreatedAt: Time(x.CreatedAt),
			LastSeenAt: Time(x.LastSeenAt), ExpiresAt: Time(x.ExpiresAt), IP: x.IP, UserAgent: x.UserAgent, Current: x.Current})
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.List(w, out, false, "")
	return nil
}

// revokeSession ends one of the caller's own sessions. Any other id, including another user's
// session, is 404. Revoking the current session also clears its cookie (like logout); ending a
// different one needs a recent re-authentication (ASVS V3.3.4), so a stolen cookie alone cannot
// sign the owner out.
func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	p, err := principal(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	if !ids.Valid(id, ids.Session) {
		return apierr.Missing("session", id)
	}
	if id != auth.SessionID(p.SessionHash) {
		if err := httpx.RequireReauth(r, s.cfg.Now()); err != nil {
			return err
		}
	}
	current, err := s.cfg.Users.RevokeSession(r.Context(), p, id)
	if errors.Is(err, auth.ErrSessionNotFound) {
		return apierr.Missing("session", id)
	}
	if err != nil {
		return err
	}
	s.audit(r, "user.session_revoked", "user", p.UserID, map[string]any{"session_id": id, "current": current})
	if current {
		s.setSessionCookie(w, r, "", time.Time{})
	}
	httpx.NoContent(w)
	return nil
}

type reauthRequest struct {
	Password string `json:"password"`
	factorFields
}

func (s *Server) reauth(w http.ResponseWriter, r *http.Request) error {
	p, err := principal(r)
	if err != nil {
		return err
	}
	if err := s.limitLogin(w, "reauth|"+p.UserID); err != nil {
		return err
	}
	var req reauthRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Password == "" {
		return apierr.Invalid("password", "password is required")
	}
	f, err := req.factor()
	if err != nil {
		return err
	}
	method, err := s.cfg.Users.ReauthenticateWith(r.Context(), p, req.Password, f)
	s.auditAuthFailure(r, "user.reauth_failed", err, "", "")
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrLocked):
		return errAccountLocked()
	case errors.Is(err, auth.ErrMFARequired):
		return mfaRequired(err)
	case errors.Is(err, auth.ErrBadCredentials):
		return apierr.Param("authentication_failed", "password", "incorrect password")
	case errors.Is(err, auth.ErrBadMFA):
		return apierr.Param("authentication_failed", req.param(), "%s", req.wrongFactor())
	default:
		return err
	}
	s.audit(r, "user.reauthenticated", "user", p.UserID, map[string]any{"method": method})
	if method == auth.MethodRecoveryCode {
		s.audit(r, "user.recovery_code_used", "user", p.UserID, map[string]any{"via": "reauth"})
	}
	httpx.OK(w, map[string]any{"reauthenticated_at": Time(s.cfg.Now())})
	return nil
}

type passwordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	p, err := principal(r)
	if err != nil {
		return err
	}
	if err := s.limitLogin(w, "reauth|"+p.UserID); err != nil {
		return err
	}
	var req passwordRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	err = s.cfg.Users.ChangePassword(r.Context(), p, req.CurrentPassword, req.NewPassword)
	s.auditAuthFailure(r, "user.reauth_failed", err, "", "password_change")
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrWeakPassword):
		return passwordRefused(err, "new_password")
	case errors.Is(err, auth.ErrLocked):
		return errAccountLocked()
	case errors.Is(err, auth.ErrBadCredentials):
		// 400, not 401: a wrong current password must not end the dashboard session.
		return apierr.Invalid("current_password", "the current password is incorrect")
	default:
		return err
	}
	s.audit(r, "user.password_changed", "user", p.UserID, nil)
	httpx.NoContent(w)
	return nil
}

func (s *Server) mfaSetup(w http.ResponseWriter, r *http.Request) error {
	if s.cfg.Users.EncryptMFA == nil || s.cfg.Users.DecryptMFA == nil {
		return apierr.New("service_unavailable", "MFA is not configured on this server")
	}
	// Enrolling a second factor on a hijacked session would lock the owner out: require a
	// fresh password confirmation.
	p, err := s.requireFactorReauth(r)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	secret, uri, err := s.cfg.Users.SetupMFA(r.Context(), p)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, map[string]string{"secret": secret, "otpauth_url": uri})
	return nil
}

type mfaEnableRequest struct {
	TOTPCode string `json:"totp_code"`
}

func (s *Server) mfaEnable(w http.ResponseWriter, r *http.Request) error {
	p, err := principal(r)
	if err != nil {
		return err
	}
	if s.cfg.Users.DecryptMFA == nil {
		return apierr.New("service_unavailable", "MFA is not configured on this server")
	}
	if err := s.limitLogin(w, "reauth|"+p.UserID); err != nil {
		return err
	}
	var req mfaEnableRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.TOTPCode) == "" {
		return apierr.Invalid("totp_code", "totp_code is required")
	}
	codes, err := s.cfg.Users.EnableTOTP(r.Context(), p, req.TOTPCode)
	s.auditAuthFailure(r, "user.mfa_failed", err, "", "mfa_enable")
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrLocked):
		return errAccountLocked()
	case errors.Is(err, auth.ErrBadMFA):
		return apierr.Invalid("totp_code", "invalid authentication code")
	case strings.Contains(err.Error(), "setup first"):
		return apierr.Transition("start MFA setup first (POST /v1/auth/mfa/setup)")
	default:
		return err
	}
	s.audit(r, "user.mfa_enabled", "user", p.UserID, map[string]any{"method": auth.MethodTOTP})
	if len(codes) > 0 {
		s.audit(r, "user.recovery_codes_generated", "user", p.UserID, nil)
	}
	httpx.OK(w, recoveryCodesOut(w, map[string]any{}, codes))
	return nil
}

// passwordRefused is the invalid_request for a new password the policy refuses (ASVS V2.1.7),
// with the policy's message.
func passwordRefused(err error, param string) error {
	var pe *auth.PasswordError
	if errors.As(err, &pe) {
		return apierr.Invalid(param, "%s", pe.Message)
	}
	return apierr.Invalid(param, "%s", auth.ErrWeakPassword.Error())
}

type acceptInvitationRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
	factorFields
}

// acceptInvitation completes an invitation; the token comes from the invitation link. An
// invitation is bound to one (user, tenant, role) membership. Its token sets the password only
// on a never-activated account that the inviting tenant created; for any other account,
// accepting needs the account's current password (and a second factor when it has one). Not in the
// OpenAPI contract: invitations need an unauthenticated completion step.
func (s *Server) acceptInvitation(w http.ResponseWriter, r *http.Request) error {
	if err := s.limitLogin(w, "ip|"+clientBlock(r)); err != nil {
		return err
	}
	var req acceptInvitationRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Token == "" || len(req.Token) > 256 {
		return apierr.Invalid("token", "the invitation link is invalid or has expired")
	}
	var userID, tenantID string
	sum := sha256.Sum256([]byte(req.Token))
	_ = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT user_id, tenant_id FROM user_invitations WHERE token_hash = $1`, sum[:]).Scan(&userID, &tenantID)
	})
	f, err := req.factor()
	if err != nil {
		return err
	}
	err = s.cfg.Users.AcceptInvitationWith(r.Context(), req.Token, req.Password, f)
	var fail *auth.AuthFailure
	switch {
	case errors.Is(err, auth.ErrBadMFA):
		s.auditAuthFailure(r, "user.mfa_failed", err, "", "invitation")
	case errors.As(err, &fail):
		s.auditAuthFailure(r, "user.login_failed", err, "", "invitation")
	case errors.Is(err, auth.ErrInvitationInvalid):
		s.sec.authFailure("invitation", "invalid_token")
	}
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrInvitationInvalid):
		return apierr.Invalid("token", "this invitation is invalid or has expired, or the password does not match your existing account")
	case errors.Is(err, auth.ErrWeakPassword):
		return passwordRefused(err, "password")
	case errors.Is(err, auth.ErrMFARequired):
		return mfaRequired(err)
	case errors.Is(err, auth.ErrBadMFA):
		return apierr.Invalid(req.param(), "%s", req.wrongFactor())
	default:
		return err
	}
	e := auditEvent(r, "user.invitation_accepted", "user", userID, nil)
	e.TenantID, e.ActorType, e.ActorID = tenantID, audit.ActorUser, userID
	s.writeAudit(r, e)
	httpx.NoContent(w)
	return nil
}
