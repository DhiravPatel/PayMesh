package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// Dashboard authentication (09 §9.5, IMPLEMENTATION_NOTES §2). These endpoints use the session
// cookie only (no API keys) and take no Idempotency-Key.
func (s *Server) authRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/auth/login", s.login)
	httpx.Route(m, "POST /v1/auth/logout", s.logout)
	httpx.Route(m, "GET /v1/auth/session", s.session)
	httpx.Route(m, "POST /v1/auth/reauth", s.reauth)
	httpx.Route(m, "POST /v1/auth/password", s.changePassword)
	httpx.Route(m, "POST /v1/auth/mfa/setup", s.mfaSetup)
	httpx.Route(m, "POST /v1/auth/mfa/enable", s.mfaEnable)
	httpx.Route(m, "POST /v1/auth/invitations/accept", s.acceptInvitation)
}

type sessionUser struct {
	ID         string `json:"id"`
	Email      string `json:"email"`
	Name       string `json:"name,omitempty"`
	MFAEnabled bool   `json:"mfa_enabled"`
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

func (s *Server) sessionView(r *http.Request, userID, csrf string) (*sessionOut, error) {
	out := &sessionOut{CSRFToken: csrf, Memberships: []membership{}}
	err := s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		var name *string
		if err := tx.QueryRow(r.Context(), `SELECT id, email, name, mfa_enabled FROM users WHERE id = $1`, userID).
			Scan(&out.User.ID, &out.User.Email, &name, &out.User.MFAEnabled); err != nil {
			return err
		}
		if name != nil {
			out.User.Name = *name
		}
		rows, err := tx.Query(r.Context(), `SELECT m.tenant_id, t.name, m.role FROM memberships m JOIN tenants t ON t.id = m.tenant_id
			WHERE m.user_id = $1 AND t.status = 'active' ORDER BY m.created_at, m.tenant_id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m membership
			if err := rows.Scan(&m.TenantID, &m.TenantName, &m.Role); err != nil {
				return err
			}
			out.Memberships = append(out.Memberships, m)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	//nolint:gosec // G124: HttpOnly and SameSite are always set; Secure is set for https (and forced by PAYMESH_SESSION_SECURE_COOKIE), never on plain-http development
	c := &http.Cookie{Name: auth.CookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: s.cfg.SecureCookies || s.isHTTPS(r)}
	if token == "" {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0)
	} else {
		c.Expires = expires
	}
	http.SetCookie(w, c)
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	TOTPCode string `json:"totp_code"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	ip := httpx.ClientIP(r)
	if err := s.limitLogin(w, "ip|"+ip.String()); err != nil {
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
	if err := s.limitLogin(w, "email|"+strings.ToLower(strings.TrimSpace(req.Email))); err != nil {
		return err
	}
	res, err := s.cfg.Users.Login(r.Context(), req.Email, req.Password, req.TOTPCode, ip, truncate(r.UserAgent(), 512))
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrMFARequired):
		return apierr.Param("mfa_required", "totp_code", "enter the code from your authenticator app")
	case errors.Is(err, auth.ErrBadMFA):
		return apierr.Param("authentication_failed", "totp_code", "invalid authentication code")
	case errors.Is(err, auth.ErrBadCredentials), errors.Is(err, auth.ErrLocked):
		// Lockout is reported like a bad password so the response does not reveal which
		// accounts exist or are being attacked.
		return apierr.New("authentication_failed", "invalid email or password")
	default:
		return err
	}
	sum := sha256.Sum256([]byte(res.Session.Token))
	csrf, err := s.bindCSRF(r, sum[:])
	if err != nil {
		return err
	}
	out, err := s.sessionView(r, res.User.ID, csrf)
	if err != nil {
		return err
	}
	out.TenantID, out.Environment, out.MFAVerified = res.Session.TenantID, res.Session.Environment, res.Session.MFAVerified
	for _, m := range out.Memberships {
		if m.TenantID == out.TenantID {
			out.Role = m.Role
		}
	}
	exp := Time(res.Session.ExpiresAt)
	out.ExpiresAt = &exp
	now := Time(s.cfg.Now())
	out.ReauthenticatedAt = &now
	s.setSessionCookie(w, r, res.Session.Token, res.Session.ExpiresAt)
	w.Header().Set("Cache-Control", "no-store")
	e := auditEvent(r, "user.login", "user", res.User.ID, map[string]any{"mfa": res.Session.MFAVerified})
	e.TenantID, e.Environment, e.ActorType, e.ActorID = res.Session.TenantID, "", audit.ActorUser, res.User.ID
	s.writeAudit(r, e)
	httpx.OK(w, out)
	return nil
}

// writeAudit writes a prepared event in its own transaction (failures are logged).
func (s *Server) writeAudit(r *http.Request, e audit.Event) {
	err := s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		_, err := audit.Write(r.Context(), tx, e)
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
	out, err := s.sessionView(r, p.UserID, csrf)
	if err != nil {
		return err
	}
	out.TenantID, out.Environment, out.Role, out.MFAVerified = p.TenantID, p.Environment, p.Role, p.MFAVerified
	out.ReauthenticatedAt = tptr(p.ReauthAt)
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, out)
	return nil
}

type reauthRequest struct {
	Password string `json:"password"`
	TOTPCode string `json:"totp_code"`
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
	err = s.cfg.Users.Reauthenticate(r.Context(), p, req.Password, req.TOTPCode)
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrBadCredentials):
		return apierr.Param("authentication_failed", "password", "incorrect password")
	case errors.Is(err, auth.ErrBadMFA):
		if strings.TrimSpace(req.TOTPCode) == "" {
			return apierr.Param("mfa_required", "totp_code", "enter the code from your authenticator app")
		}
		return apierr.Param("authentication_failed", "totp_code", "invalid authentication code")
	default:
		return err
	}
	s.audit(r, "user.reauthenticated", "user", p.UserID, nil)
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
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrWeakPassword):
		return apierr.Invalid("new_password", "%s", auth.ErrWeakPassword.Error())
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
	p, err := principal(r)
	if err != nil {
		return err
	}
	if s.cfg.Users.EncryptMFA == nil || s.cfg.Users.DecryptMFA == nil {
		return apierr.New("service_unavailable", "MFA is not configured on this server")
	}
	// Enrolling a second factor on a hijacked session would lock the owner out: require a
	// fresh password confirmation.
	if err := httpx.RequireReauth(r, s.cfg.Now()); err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	secret, uri, err := s.cfg.Users.SetupMFA(r.Context(), p)
	if err != nil {
		if strings.Contains(err.Error(), "already enabled") {
			return apierr.Transition("MFA is already enabled for this account")
		}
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
	err = s.cfg.Users.EnableMFA(r.Context(), p, req.TOTPCode)
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrBadMFA):
		return apierr.Invalid("totp_code", "invalid authentication code")
	case strings.Contains(err.Error(), "setup first"):
		return apierr.Transition("start MFA setup first (POST /v1/auth/mfa/setup)")
	default:
		return err
	}
	s.audit(r, "user.mfa_enabled", "user", p.UserID, nil)
	httpx.NoContent(w)
	return nil
}

type acceptInvitationRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

// acceptInvitation sets the password of an invited user (the token comes from the invitation
// link). Not in the OpenAPI contract: invitations need an unauthenticated completion step.
func (s *Server) acceptInvitation(w http.ResponseWriter, r *http.Request) error {
	if err := s.limitLogin(w, "ip|"+httpx.ClientIP(r).String()); err != nil {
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
	err := s.cfg.Users.AcceptInvite(r.Context(), req.Token, req.Password)
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrWeakPassword):
		return apierr.Invalid("password", "%s", auth.ErrWeakPassword.Error())
	case strings.Contains(err.Error(), "invalid or expired"):
		return apierr.Invalid("token", "the invitation link is invalid or has expired")
	default:
		return err
	}
	e := auditEvent(r, "user.invitation_accepted", "user", userID, nil)
	e.TenantID, e.ActorType, e.ActorID = tenantID, audit.ActorUser, userID
	s.writeAudit(r, e)
	httpx.NoContent(w)
	return nil
}
