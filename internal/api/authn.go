package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

var tenantIDRe = regexp.MustCompile(`^ten_[0-9A-Za-z]{1,64}$`)

// authenticate resolves the caller for a route according to its policy.
func (s *Server) authenticate(r *http.Request, pol RoutePolicy) (*auth.Principal, error) {
	switch pol.Auth {
	case AuthNone:
		return nil, nil
	case AuthClientSecret:
		return s.authClientSecret(r)
	case AuthSession:
		if bearer(r) != "" {
			return nil, apierr.New("authentication_required", "this endpoint requires a dashboard session, not an API key")
		}
		p, err := s.authSession(r)
		if errors.Is(err, errNoCredential) {
			return nil, apierr.New("authentication_required", "sign in to continue")
		}
		return p, err
	}

	p, err := s.authCredential(r, pol)
	if pol.Auth == AuthOptional {
		if err != nil {
			return nil, nil
		}
		return p, nil
	}
	if errors.Is(err, errNoCredential) {
		return nil, apierr.New("authentication_required",
			"authentication required: send Authorization: Bearer <secret key> (or use a dashboard session)")
	}
	if err != nil {
		return nil, err
	}
	if p.TenantID == "" {
		return nil, apierr.New("permission_denied", "your account is not a member of any tenant")
	}
	return p, nil
}

// bearer returns the Authorization bearer token.
func bearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// authCredential authenticates an API key (preferred when present) or a dashboard session.
// A bearer credential always wins over the cookie, so cookie CSRF rules never apply to
// API-key requests.
func (s *Server) authCredential(r *http.Request, pol RoutePolicy) (*auth.Principal, error) {
	if tok := bearer(r); tok != "" {
		p, err := s.authKey(r, tok)
		if err != nil {
			return nil, err
		}
		noteCaller(r, p)
		if p.KeyKind == "publishable" && !pol.Publishable {
			noteDenial(r, denyPublishable)
			return nil, apierr.New("permission_denied", "publishable keys can only be used by checkout.js; use a secret key on your server")
		}
		if env := r.Header.Get(HeaderEnvironment); env != "" && env != p.Environment {
			return nil, apierr.Param("invalid_request", HeaderEnvironment,
				"API keys carry their environment; this %s key cannot act on %s", p.Environment, env)
		}
		if err := s.actAs(r, p); err != nil {
			return nil, err
		}
		return p, nil
	}
	return s.authSession(r)
}

func (s *Server) authKey(r *http.Request, raw string) (*auth.Principal, error) {
	if s.cfg.Keys == nil {
		return nil, apierr.New("authentication_failed", "invalid API key")
	}
	p, err := s.cfg.Keys.Authenticate(r.Context(), raw, httpx.ClientIP(r))
	switch {
	case err == nil:
		return p, nil
	case errors.Is(err, auth.ErrInvalidKey):
		s.sec.authFailure("api_key", "invalid_key")
		return nil, apierr.New("authentication_failed", "invalid API key")
	case errors.Is(err, auth.ErrKeyExpired):
		s.sec.authFailure("api_key", "expired_key")
		return nil, apierr.New("authentication_failed", "this API key has expired or been revoked")
	case errors.Is(err, auth.ErrIPNotAllowed):
		s.sec.authFailure("api_key", "ip_not_allowed")
		var ipErr *auth.IPNotAllowedError
		if errors.As(err, &ipErr) {
			noteCaller(r, ipErr.Key)
			noteDenial(r, denyIP)
		}
		return nil, apierr.New("permission_denied", "requests from this IP address are not allowed for this API key")
	}
	return nil, apierr.Internal(err)
}

// actAs applies PayMesh-Tenant for API keys: a platform key holding platform:act_as may act
// on a direct child tenant (REQ-TEN-003). For any other key the header must name the key's
// own tenant: the tenant is derived only from the credential (REQ-TEN-001).
func (s *Server) actAs(r *http.Request, p *auth.Principal) error {
	target := strings.TrimSpace(r.Header.Get(HeaderTenant))
	if target == "" || target == p.TenantID {
		return nil
	}
	if !tenantIDRe.MatchString(target) || !p.Can(auth.ScopePlatformActAs) || s.cfg.DB == nil {
		noteDenial(r, denyTenant)
		return apierr.Param("permission_denied", HeaderTenant, "this key cannot act on tenant %s", target)
	}
	var ok bool
	err := s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		return tx.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM tenants WHERE id = $1 AND parent_tenant_id = $2 AND status = 'active')`,
			target, p.TenantID).Scan(&ok)
	})
	if err != nil {
		return apierr.Internal(err)
	}
	if !ok {
		noteDenial(r, denyTenant)
		return apierr.Param("permission_denied", HeaderTenant, "tenant %s is not a sub-tenant of this platform", target)
	}
	httpx.Logger(r.Context()).Info("platform acting on sub-tenant", "platform_tenant_id", p.TenantID, "tenant_id", target)
	p.TenantID = target
	return nil
}

// authSession authenticates the dashboard cookie. Unsafe methods need the CSRF token
// (X-CSRF-Token). PayMesh-Tenant / PayMesh-Environment select the request's context among the
// user's memberships without changing the stored session.
func (s *Server) authSession(r *http.Request) (*auth.Principal, error) {
	c, err := r.Cookie(s.sessionCookieName(r))
	if err != nil || c.Value == "" || s.cfg.Users == nil {
		return nil, errNoCredential
	}
	p, err := s.cfg.Users.Authenticate(r.Context(), c.Value, r.Header.Get(HeaderCSRF), isMutating(r.Method))
	switch {
	case errors.Is(err, auth.ErrNoSession):
		return nil, apierr.New("authentication_required", "your session has expired; sign in again")
	case errors.Is(err, auth.ErrCSRF):
		return nil, apierr.New("csrf_token_invalid", "missing or invalid X-CSRF-Token header")
	case err != nil:
		return nil, apierr.Internal(err)
	}
	noteCaller(r, p)
	if env := r.Header.Get(HeaderEnvironment); env != "" {
		if env != "test" && env != "live" {
			return nil, apierr.Param("invalid_request", HeaderEnvironment, "%s must be test or live", HeaderEnvironment)
		}
		p.Environment = env
	}
	if t := strings.TrimSpace(r.Header.Get(HeaderTenant)); t != "" && t != p.TenantID {
		if !tenantIDRe.MatchString(t) || s.cfg.DB == nil {
			noteDenial(r, denyTenant)
			return nil, apierr.Param("permission_denied", HeaderTenant, "you are not a member of tenant %s", t)
		}
		var role string
		var limit *int64
		var require string
		err := s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
			return tx.QueryRow(r.Context(), `SELECT m.role, m.refund_limit, coalesce(t.settings->>'require_mfa', '') FROM memberships m JOIN tenants t ON t.id = m.tenant_id
				WHERE m.user_id = $1 AND m.tenant_id = $2 AND t.status = 'active'`, p.UserID, t).Scan(&role, &limit, &require)
		})
		if errors.Is(db.NotFound(err), db.ErrNotFound) {
			noteDenial(r, denyTenant)
			return nil, apierr.Param("permission_denied", HeaderTenant, "you are not a member of tenant %s", t)
		}
		if err != nil {
			return nil, apierr.Internal(err)
		}
		p.TenantID, p.Role, p.RefundLimit, p.TenantRequireMFA = t, role, limit, require
	}
	return p, nil
}

// authClientSecret authenticates checkout browser routes: the session client secret is
// required; a publishable key is optional but, when sent, must belong to the same tenant and
// environment.
func (s *Server) authClientSecret(r *http.Request) (*auth.Principal, error) {
	secret := strings.TrimSpace(r.Header.Get(HeaderClientSecret))
	if secret == "" {
		secret = r.URL.Query().Get("client_secret")
	}
	sessionID := checkoutSessionID(r.URL.Path)
	if secret == "" || sessionID == "" {
		return nil, apierr.New("authentication_required", "a checkout session client secret is required (PayMesh-Client-Secret)")
	}
	if s.cfg.AuthenticateClientSecret == nil {
		return nil, apierr.New("authentication_failed", "invalid client secret")
	}
	p, err := s.cfg.AuthenticateClientSecret(r.Context(), sessionID, secret)
	if err != nil {
		ae, ok := apierr.As(err)
		if ok && ae.Status() == http.StatusUnauthorized {
			s.sec.authFailure("client_secret", "invalid_secret")
		}
		if ok {
			return nil, err
		}
		return nil, apierr.New("authentication_failed", "invalid client secret")
	}
	if p == nil || p.TenantID == "" {
		return nil, apierr.New("authentication_failed", "invalid client secret")
	}
	if tok := bearer(r); tok != "" {
		kp, err := s.authKey(r, tok)
		if err != nil {
			return nil, err
		}
		if kp.KeyKind != "publishable" || kp.TenantID != p.TenantID || kp.Environment != p.Environment {
			return nil, apierr.New("authentication_failed", "the publishable key does not match this checkout session")
		}
	}
	if p.Kind == "" {
		p.Kind = auth.KindCheckout
	}
	if p.CheckoutSessionID == "" {
		p.CheckoutSessionID = sessionID
	}
	return p, nil
}

// checkoutSessionID extracts {id} from /v1/checkout/sessions/{id}/...
func checkoutSessionID(path string) string {
	rest, ok := strings.CutPrefix(path, "/v1/checkout/sessions/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	if len(id) > 80 {
		return ""
	}
	return id
}
