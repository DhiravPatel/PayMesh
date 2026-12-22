package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// adminAccess authorizes an administration endpoint (04 §4.3 x-paymesh-scopes /
// x-paymesh-dashboard-roles):
//
//   - dashboard users need scope (when set) and, when roles is non-empty, one of the roles;
//   - unrestricted secret keys pass, except for scopes secret keys never hold
//     (platform:act_as, tenant:dangerous) and, for test keys, tenant-wide scopes (users:write,
//     tenant:write: users, roles and settings span both environments);
//   - restricted keys pass only when restricted is true and they were granted scope. Endpoints
//     whose contract lists no scopes are closed to restricted keys, so a restricted key can
//     never mint or widen credentials.
func adminAccess(r *http.Request, scope string, restricted bool, roles ...string) (*auth.Principal, error) {
	p, err := requireMerchant(r)
	if err != nil {
		return nil, err
	}
	deny := func() (*auth.Principal, error) {
		if p.Kind == auth.KindUser {
			return nil, apierr.New("permission_denied", "your role (%s) cannot perform this action", p.Role)
		}
		if p.Environment != "live" && auth.TenantWideScope(scope) {
			return nil, apierr.New("permission_denied", "users and tenant settings apply to both environments: use a live secret key or a dashboard session")
		}
		return nil, apierr.New("permission_denied", "this action requires an unrestricted secret key or a dashboard session")
	}
	switch {
	case p.Kind == auth.KindUser:
		if len(roles) > 0 && !slices.Contains(roles, p.Role) {
			return deny()
		}
		if scope != "" && !p.Can(scope) {
			return deny()
		}
	case p.Kind == auth.KindAPIKey && p.KeyKind == "secret":
		if scope != "" && !p.Can(scope) {
			return deny()
		}
	case p.Kind == auth.KindAPIKey && p.KeyKind == "restricted":
		if !restricted || scope == "" || !p.Can(scope) {
			return deny()
		}
	default:
		return deny()
	}
	return p, nil
}

func (s *Server) apiKeyRoutes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/admin/api_keys", s.createAPIKey)
	httpx.Route(m, "GET /v1/admin/api_keys", s.listAPIKeys)
	httpx.Route(m, "GET /v1/admin/api_keys/{id}", s.getAPIKey)
	httpx.Route(m, "PATCH /v1/admin/api_keys/{id}", s.updateAPIKey)
	httpx.Route(m, "POST /v1/admin/api_keys/{id}/roll", s.rollAPIKey)
	httpx.Route(m, "DELETE /v1/admin/api_keys/{id}", s.revokeAPIKey)
}

// apiKeyOut renders an API key (ApiKey schema). prefix is the display form before the
// ellipsis ("sk_test_abcd", 12 characters); display keeps the last four characters too.
type apiKeyOut struct {
	ID          string   `json:"id"`
	Object      string   `json:"object"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Environment string   `json:"environment"`
	Livemode    bool     `json:"livemode"`
	Status      string   `json:"status"`
	Scopes      []string `json:"scopes"`
	IPAllowlist []string `json:"ip_allowlist"`
	Prefix      string   `json:"prefix"`
	Display     string   `json:"display"`
	Secret      string   `json:"secret,omitempty"`
	ExpiresAt   *Time    `json:"expires_at,omitempty"`
	LastUsedAt  *Time    `json:"last_used_at,omitempty"`
	RevokedAt   *Time    `json:"revoked_at,omitempty"`
	CreatedBy   string   `json:"created_by,omitempty"`
	CreatedAt   Time     `json:"created_at"`
	// DailyRefundLimit caps the key's refunds over any 24 hours, per currency, in minor units
	// (09 §9.3); null: no limit.
	DailyRefundLimit *int64 `json:"daily_refund_limit"`
}

func renderKey(k *auth.APIKey, now time.Time) apiKeyOut {
	prefix, _, _ := strings.Cut(k.Display, "…")
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	status := "active"
	switch {
	case k.RevokedAt != nil && !k.RevokedAt.After(now):
		status = "revoked"
	case k.ExpiresAt != nil && !k.ExpiresAt.After(now):
		status = "expired"
	case k.RevokedAt != nil:
		status = "expiring" // rolled: the old key works until revoked_at
	}
	out := apiKeyOut{ID: k.ID, Object: "api_key", Name: k.Name, Kind: k.Kind, Environment: k.Environment,
		Livemode: k.Environment == "live", Status: status, Scopes: k.Scopes, IPAllowlist: k.IPAllowlist, Prefix: prefix,
		Display: k.Display, Secret: k.Secret, ExpiresAt: tptr(k.ExpiresAt.Std()), LastUsedAt: tptr(k.LastUsedAt.Std()),
		RevokedAt: tptr(k.RevokedAt.Std()), CreatedBy: k.CreatedBy, CreatedAt: Time(k.CreatedAt.Time), DailyRefundLimit: k.DailyRefundLimit}
	if out.Scopes == nil {
		out.Scopes = []string{}
	}
	if out.IPAllowlist == nil {
		out.IPAllowlist = []string{}
	}
	return out
}

// keyManager authorizes key management in env. Dashboard users are checked against their
// role's scopes in the target environment (developers manage test keys only); API keys may
// only manage keys of their own environment. Live changes need recent re-authentication.
func (s *Server) keyManager(r *http.Request, env string, mutating bool) (*auth.Principal, error) {
	p, err := adminAccess(r, "", false)
	if err != nil {
		return nil, err
	}
	if env != "test" && env != "live" {
		return nil, apierr.Invalid("environment", "environment must be test or live")
	}
	if p.Kind == auth.KindAPIKey {
		if env != p.Environment {
			return nil, apierr.Param("permission_denied", "environment", "a %s key cannot manage %s keys", p.Environment, env)
		}
	} else if !slices.Contains(auth.RoleScopes(p.Role, env), auth.ScopeAPIKeysWrite) {
		return nil, apierr.New("permission_denied", "your role (%s) cannot manage %s API keys", p.Role, env)
	}
	if mutating && env == "live" {
		if err := httpx.RequireReauth(r, s.cfg.Now()); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// keyEnv returns the environment of the keys a request manages: the PayMesh-Environment
// context of the caller (keys are listed per environment).
func keyEnv(r *http.Request) string {
	if q := r.URL.Query().Get("environment"); q != "" {
		return q
	}
	if p := httpx.Principal(r); p != nil {
		return p.Environment
	}
	return ""
}

type apiKeyCreateRequest struct {
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Environment string     `json:"environment"`
	Scopes      []string   `json:"scopes"`
	IPAllowlist []string   `json:"ip_allowlist"`
	ExpiresAt   *time.Time `json:"expires_at"`
	// DailyRefundLimit (minor units, optional) caps the key's refunds over any 24 hours, per
	// currency (09 §9.3). Rolling keeps it; PATCH changes it.
	DailyRefundLimit *int64 `json:"daily_refund_limit"`
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) error {
	var req apiKeyCreateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	// Authorize before validating the rest of the body (09 §9.4): against the requested
	// environment, or the caller's when none is given.
	authEnv := req.Environment
	if authEnv != "test" && authEnv != "live" {
		authEnv = keyEnv(r)
	}
	if _, err := s.keyManager(r, authEnv, false); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		return apierr.Invalid("name", "name must be 1–100 characters")
	}
	if req.Environment == "" {
		return apierr.Invalid("environment", "environment is required (test or live)")
	}
	p, err := s.keyManager(r, req.Environment, true)
	if err != nil {
		return err
	}
	if req.Kind == "" {
		req.Kind = "secret"
	}
	switch req.Kind {
	case "secret", "publishable":
		if len(req.Scopes) > 0 {
			return apierr.Invalid("scopes", "scopes apply to restricted keys only")
		}
	case "restricted":
		if len(req.Scopes) == 0 {
			return apierr.Invalid("scopes", "restricted keys need at least one scope")
		}
	default:
		return apierr.Invalid("kind", "kind must be secret, restricted or publishable")
	}
	seen := map[string]bool{}
	for _, sc := range req.Scopes {
		if !auth.ValidScope(sc) {
			return apierr.Invalid("scopes", "unknown scope %q", sc)
		}
		if seen[sc] {
			return apierr.Invalid("scopes", "duplicate scope %q", sc)
		}
		seen[sc] = true
	}
	if err := s.mayHandOut(r, p, req.Environment, req.Kind, req.Scopes); err != nil {
		return err
	}
	if len(req.IPAllowlist) > 100 {
		return apierr.Invalid("ip_allowlist", "at most 100 entries")
	}
	var allow []netip.Prefix
	for _, v := range req.IPAllowlist {
		pr, err := parseCIDR(v)
		if err != nil {
			return apierr.Invalid("ip_allowlist", "%q is not an IP address or CIDR range", v)
		}
		allow = append(allow, pr)
	}
	if req.ExpiresAt != nil && !req.ExpiresAt.After(s.cfg.Now()) {
		return apierr.Invalid("expires_at", "expires_at must be in the future")
	}
	if req.DailyRefundLimit != nil {
		if req.Kind == "publishable" {
			return apierr.Invalid("daily_refund_limit", "publishable keys cannot refund; daily_refund_limit applies to secret and restricted keys")
		}
		if *req.DailyRefundLimit < 0 || *req.DailyRefundLimit > maxRefundLimit {
			return apierr.Invalid("daily_refund_limit", "daily_refund_limit must be between 0 and %d (minor units)", int64(maxRefundLimit))
		}
	}
	var k *auth.APIKey
	sc := db.Scope{TenantID: p.TenantID, Environment: req.Environment}
	err = s.cfg.DB.Tenant(r.Context(), sc, func(tx db.Tx) error {
		var err error
		k, err = s.cfg.Keys.Create(r.Context(), tx, auth.NewKeySpec{TenantID: p.TenantID, Environment: req.Environment,
			Kind: req.Kind, Name: req.Name, Scopes: req.Scopes, IPAllowlist: allow, ExpiresAt: req.ExpiresAt, CreatedBy: p.ActorID(),
			DailyRefundLimit: req.DailyRefundLimit})
		if err != nil {
			return err
		}
		return auditTx(r.Context(), tx, r, "api_key.created", "api_key", k.ID, map[string]any{"name": k.Name, "kind": k.Kind,
			"environment": k.Environment, "scopes": k.Scopes, "ip_allowlist": k.IPAllowlist, "daily_refund_limit": k.DailyRefundLimit})
	})
	if err != nil {
		return err
	}
	httpx.Created(w, renderKey(k, s.cfg.Now()))
	return nil
}

// mayHandOut reports whether p may receive the secret of such a key, new or rolled.
func (s *Server) mayHandOut(r *http.Request, p *auth.Principal, env, kind string, scopes []string) error {
	// A secret key holds every scope of its environment, more than the developer role grants
	// (09 §9.4): only owners and admins get one. Other roles get restricted keys within their own
	// scopes, or publishable keys, which hold none.
	if kind == "secret" && p.Kind == auth.KindUser && p.Role != auth.RoleOwner && p.Role != auth.RoleAdmin {
		return apierr.Param("permission_denied", "kind", "your role (%s) can create or roll restricted and publishable keys only", p.Role)
	}
	if err := s.refuseLimitedKey(r, p); err != nil {
		return err
	}
	if p.Kind == auth.KindUser && p.Role == auth.RoleOwner {
		return nil
	}
	grantor := *p
	grantor.Environment = env
	for _, sc := range scopes {
		for _, x := range auth.ExpandScope(sc) {
			if !grantor.Can(x) {
				return apierr.Param("permission_denied", "scopes", "you cannot grant the %s scope", sc)
			}
		}
	}
	return nil
}

// refuseLimitedKey refuses an API key that has limits of its own: it must not hand out access
// without them.
func (s *Server) refuseLimitedKey(r *http.Request, p *auth.Principal) error {
	if p.Kind != auth.KindAPIKey {
		return nil
	}
	own, err := s.loadKey(r, p.TenantID, p.Environment, p.ActorID())
	if err != nil {
		return err
	}
	if own.DailyRefundLimit != nil || own.ExpiresAt != nil || len(own.IPAllowlist) > 0 {
		return apierr.New("permission_denied", "a key with a refund limit, an expiry date or an IP allowlist cannot create keys or users")
	}
	return nil
}

func parseCIDR(v string) (netip.Prefix, error) {
	v = strings.TrimSpace(v)
	if strings.Contains(v, "/") {
		return netip.ParsePrefix(v)
	}
	a, err := netip.ParseAddr(v)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request) error {
	env := keyEnv(r)
	p, err := s.keyManager(r, env, false)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	var keys []*auth.APIKey
	err = s.cfg.DB.TenantRead(r.Context(), db.Scope{TenantID: p.TenantID, Environment: env}, func(tx db.Tx) error {
		var err error
		keys, err = auth.ListKeys(r.Context(), tx, p.TenantID, env)
		return err
	})
	if err != nil {
		return err
	}
	// Keys are few per tenant; paginate in memory over the newest-first list.
	now := s.cfg.Now()
	start := 0
	if pg.StartingAfter != "" {
		start = len(keys)
		for i, k := range keys {
			if k.ID == pg.StartingAfter {
				start = i + 1
				break
			}
		}
	}
	keys = keys[start:]
	more := len(keys) > pg.Limit
	if more {
		keys = keys[:pg.Limit]
	}
	out := make([]apiKeyOut, 0, len(keys))
	for _, k := range keys {
		out = append(out, renderKey(k, now))
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, more, next)
	return nil
}

// loadKey reads a key of the caller's tenant in env.
func (s *Server) loadKey(r *http.Request, tenantID, env, id string) (*auth.APIKey, error) {
	var k *auth.APIKey
	err := s.cfg.DB.TenantRead(r.Context(), db.Scope{TenantID: tenantID, Environment: env}, func(tx db.Tx) error {
		var err error
		k, err = auth.GetKey(r.Context(), tx, tenantID, env, id)
		return err
	})
	if errors.Is(err, db.ErrNotFound) {
		return nil, apierr.Missing("api_key", id)
	}
	return k, err
}

// keyTarget resolves the key named in the path. Keys of the other environment are found too
// (a dashboard user manages both from one session), then authorized for that environment.
func (s *Server) keyTarget(r *http.Request, mutating bool) (*auth.Principal, *auth.APIKey, error) {
	id, err := httpx.IDParam(r, "id", "key_")
	if err != nil {
		return nil, nil, err
	}
	p, err := adminAccess(r, "", false)
	if err != nil {
		return nil, nil, err
	}
	envs := []string{p.Environment}
	if p.Kind == auth.KindUser {
		envs = append(envs, otherEnv(p.Environment))
	}
	for _, env := range envs {
		k, err := s.loadKey(r, p.TenantID, env, id)
		if err == nil {
			if _, err := s.keyManager(r, k.Environment, mutating); err != nil {
				return nil, nil, err
			}
			return p, k, nil
		}
		if ae, ok := apierr.As(err); !ok || ae.Code != "resource_missing" {
			return nil, nil, err
		}
	}
	return nil, nil, apierr.Missing("api_key", id)
}

func otherEnv(env string) string {
	if env == "live" {
		return "test"
	}
	return "live"
}

func (s *Server) getAPIKey(w http.ResponseWriter, r *http.Request) error {
	_, k, err := s.keyTarget(r, false)
	if err != nil {
		return err
	}
	httpx.OK(w, renderKey(k, s.cfg.Now()))
	return nil
}

// apiKeyRollRequest accepts the contract's expires_in_hours and the dashboard's
// overlap_hours / old_key_expires_in_hours spellings (all: hours the old key keeps working).
type apiKeyRollRequest struct {
	ExpiresInHours       *int `json:"expires_in_hours"`
	OverlapHours         *int `json:"overlap_hours"`
	OldKeyExpiresInHours *int `json:"old_key_expires_in_hours"`
}

func (r apiKeyRollRequest) hours() (int, error) {
	var v *int
	var name string
	for _, c := range []struct {
		name string
		v    *int
	}{{"expires_in_hours", r.ExpiresInHours}, {"overlap_hours", r.OverlapHours}, {"old_key_expires_in_hours", r.OldKeyExpiresInHours}} {
		if c.v == nil {
			continue
		}
		if v != nil && *v != *c.v {
			return 0, apierr.Invalid(c.name, "%s conflicts with %s", c.name, name)
		}
		v, name = c.v, c.name
	}
	if v == nil {
		return 0, nil
	}
	if *v < 0 || *v > 168 {
		return 0, apierr.Invalid(name, "%s must be between 0 and 168", name)
	}
	return *v, nil
}

func (s *Server) rollAPIKey(w http.ResponseWriter, r *http.Request) error {
	var req apiKeyRollRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	hours, err := req.hours()
	if err != nil {
		return err
	}
	p, old, err := s.keyTarget(r, true)
	if err != nil {
		return err
	}
	if old.RevokedAt != nil && !old.RevokedAt.After(s.cfg.Now()) {
		return apierr.Transition("API key %s is revoked and cannot be rolled", old.ID)
	}
	if p.Kind != auth.KindAPIKey || p.KeyID != old.ID { // a key may always replace itself: the new one has its limits
		if err := s.mayHandOut(r, p, old.Environment, old.Kind, old.Scopes); err != nil {
			return err
		}
	}
	// A key is rolled once; rolling it again would move the old key's expiry (A-12).
	alreadyRolled := apierr.Transition("API key %s was already rolled; roll or revoke its replacement instead", old.ID)
	if old.RolledTo != "" {
		return alreadyRolled
	}
	var nk *auth.APIKey
	err = s.cfg.DB.Tenant(r.Context(), db.Scope{TenantID: p.TenantID, Environment: old.Environment}, func(tx db.Tx) error {
		var err error
		nk, err = s.cfg.Keys.Roll(r.Context(), tx, p.TenantID, old.Environment, old.ID, time.Duration(hours)*time.Hour, p.ActorID())
		if errors.Is(err, auth.ErrKeyExpired) {
			return apierr.Transition("API key %s is revoked and cannot be rolled", old.ID)
		}
		if errors.Is(err, auth.ErrKeyRolled) {
			return alreadyRolled
		}
		if err != nil {
			return err
		}
		return auditTx(r.Context(), tx, r, "api_key.rolled", "api_key", old.ID, map[string]any{"new_key_id": nk.ID,
			"environment": old.Environment, "old_key_expires_in_hours": hours})
	})
	if err != nil {
		return err
	}
	httpx.OK(w, renderKey(nk, s.cfg.Now()))
	return nil
}

// nullableInt64 is a JSON field that can be absent, null or a number.
type nullableInt64 struct {
	Set bool
	V   *int64
}

func (n *nullableInt64) UnmarshalJSON(b []byte) error {
	n.Set = true
	if string(b) == "null" {
		n.V = nil
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	n.V = &v
	return nil
}

type apiKeyUpdateRequest struct {
	Name *string `json:"name"`
	// DailyRefundLimit: a number sets the key's limit, null removes it.
	DailyRefundLimit nullableInt64 `json:"daily_refund_limit"`
	// IPAllowlist replaces the allowlist; [] removes it.
	IPAllowlist *[]string `json:"ip_allowlist"`
}

// updateAPIKey renames a key or changes its limits. Scopes and kind never change: create a new key
// for those. Lifting a limit gives the key's holder more than they had, so it is authorized like
// handing out the key (mayHandOut); tightening one needs only the right to manage the key. The
// refund limit and IP allowlist reach the older keys of a roll that still work (auth.Update).
func (s *Server) updateAPIKey(w http.ResponseWriter, r *http.Request) error {
	// Authorize before validating the body (09 §9.4).
	p, k, err := s.keyTarget(r, true)
	if err != nil {
		return err
	}
	var req apiKeyUpdateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Name == nil && !req.DailyRefundLimit.Set && req.IPAllowlist == nil {
		return apierr.New("invalid_request", "send name, daily_refund_limit and/or ip_allowlist")
	}
	now := s.cfg.Now()
	switch {
	case k.RolledTo != "":
		return apierr.Transition("API key %s was rolled; change its replacement %s instead", k.ID, k.RolledTo)
	case k.RevokedAt != nil && !k.RevokedAt.After(now):
		return apierr.Transition("API key %s is revoked and cannot be changed", k.ID)
	case k.ExpiresAt != nil && !k.ExpiresAt.After(now):
		return apierr.Transition("API key %s has expired and cannot be changed", k.ID)
	}
	u := auth.KeyUpdate{}
	changes := map[string]any{}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || len(name) > 100 {
			return apierr.Invalid("name", "name must be 1–100 characters")
		}
		if name != k.Name {
			u.Name = &name
			changes["name"] = map[string]any{"from": k.Name, "to": name}
		}
	}
	widens := false
	if req.DailyRefundLimit.Set {
		v := req.DailyRefundLimit.V
		if v != nil {
			if k.Kind == "publishable" {
				return apierr.Invalid("daily_refund_limit", "publishable keys cannot refund; daily_refund_limit applies to secret and restricted keys")
			}
			if *v < 0 || *v > maxRefundLimit {
				return apierr.Invalid("daily_refund_limit", "daily_refund_limit must be between 0 and %d (minor units)", int64(maxRefundLimit))
			}
		}
		if !sameLimit(k.DailyRefundLimit, v) {
			u.SetRefundLimit, u.RefundLimit = true, v
			changes["daily_refund_limit"] = map[string]any{"from": k.DailyRefundLimit, "to": v}
			widens = widens || v == nil || k.DailyRefundLimit != nil && *v > *k.DailyRefundLimit
		}
	}
	if req.IPAllowlist != nil {
		if len(*req.IPAllowlist) > 100 {
			return apierr.Invalid("ip_allowlist", "at most 100 entries")
		}
		allow := []netip.Prefix{}
		for _, v := range *req.IPAllowlist {
			pr, err := parseCIDR(v)
			if err != nil {
				return apierr.Invalid("ip_allowlist", "%q is not an IP address or CIDR range", v)
			}
			allow = append(allow, pr.Masked())
		}
		var cur []netip.Prefix
		for _, v := range k.IPAllowlist {
			if pr, err := netip.ParsePrefix(v); err == nil {
				cur = append(cur, pr)
			}
		}
		if !samePrefixes(cur, allow) {
			u.IPAllowlist = &allow
			to := make([]string, 0, len(allow))
			for _, pr := range allow {
				to = append(to, pr.String())
			}
			changes["ip_allowlist"] = map[string]any{"from": k.IPAllowlist, "to": to}
			widens = widens || !narrows(cur, allow)
		}
	}
	if u.SetRefundLimit || u.IPAllowlist != nil {
		// A key with limits of its own manages no limits, as it creates no keys.
		if err := s.refuseLimitedKey(r, p); err != nil {
			return err
		}
	}
	if widens {
		if err := s.mayHandOut(r, p, k.Environment, k.Kind, k.Scopes); err != nil {
			return err
		}
	}
	if len(changes) == 0 {
		httpx.OK(w, renderKey(k, now))
		return nil
	}
	id, env := k.ID, k.Environment
	changes["environment"] = env
	err = s.cfg.DB.Tenant(r.Context(), db.Scope{TenantID: p.TenantID, Environment: env}, func(tx db.Tx) error {
		var err error
		k, err = auth.Update(r.Context(), tx, p.TenantID, env, id, u)
		switch {
		case errors.Is(err, auth.ErrKeyRolled):
			return apierr.Transition("API key %s was rolled; change its replacement instead", id)
		case errors.Is(err, auth.ErrKeyExpired):
			return apierr.Transition("API key %s no longer works and cannot be changed", id)
		case errors.Is(err, db.ErrNotFound):
			return apierr.Missing("api_key", id)
		case err != nil:
			return err
		}
		return auditTx(r.Context(), tx, r, "api_key.updated", "api_key", id, changes)
	})
	if err != nil {
		return err
	}
	httpx.OK(w, renderKey(k, s.cfg.Now()))
	return nil
}

func sameLimit(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// samePrefixes reports whether two allowlists hold the same entries, in any order.
func samePrefixes(a, b []netip.Prefix) bool {
	key := func(l []netip.Prefix) []string {
		out := make([]string, 0, len(l))
		for _, p := range l {
			out = append(out, p.Masked().String())
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(key(a), key(b))
}

// narrows reports whether the allowlist to admits no address that from does not: every entry of to
// lies inside an entry of from. An empty list admits every address.
func narrows(from, to []netip.Prefix) bool {
	if len(from) == 0 {
		return true
	}
	if len(to) == 0 {
		return false
	}
	for _, t := range to {
		if !slices.ContainsFunc(from, func(f netip.Prefix) bool {
			return f.Addr().BitLen() == t.Addr().BitLen() && f.Bits() <= t.Bits() && f.Contains(t.Addr())
		}) {
			return false
		}
	}
	return true
}

func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) error {
	p, k, err := s.keyTarget(r, true)
	if err != nil {
		return err
	}
	if p.Kind == auth.KindAPIKey && p.KeyID == k.ID {
		return apierr.Param("invalid_request", "id", "a key cannot revoke itself; use another key or the dashboard")
	}
	now := s.cfg.Now()
	err = s.cfg.DB.Tenant(r.Context(), db.Scope{TenantID: p.TenantID, Environment: k.Environment}, func(tx db.Tx) error {
		var err error
		if k, err = auth.Revoke(r.Context(), tx, p.TenantID, k.Environment, k.ID, now); err != nil {
			return err
		}
		return auditTx(r.Context(), tx, r, "api_key.revoked", "api_key", k.ID, map[string]any{"environment": k.Environment, "name": k.Name})
	})
	if err != nil {
		return err
	}
	httpx.OK(w, renderKey(k, now))
	return nil
}
