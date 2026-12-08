package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/tenant"
)

func (s *Server) tenantRoutes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/tenant", s.getTenant)
	httpx.Route(m, "PATCH /v1/admin/tenant", s.updateTenant)
	httpx.Route(m, "POST /v1/admin/tenants", s.createTenant)
	httpx.Route(m, "GET /v1/admin/tenants", s.listTenants)
}

type tenantOut struct {
	ID              string          `json:"id"`
	Object          string          `json:"object"`
	Name            string          `json:"name"`
	ParentTenantID  string          `json:"parent_tenant_id,omitempty"`
	Country         string          `json:"country"`
	DefaultCurrency string          `json:"default_currency"`
	Timezone        string          `json:"timezone"`
	APIVersion      string          `json:"api_version"`
	Settings        json.RawMessage `json:"settings"`
	Status          string          `json:"status"`
	CreatedAt       Time            `json:"created_at"`
}

const tenantCols = `id, coalesce(parent_tenant_id,''), name, status, country, default_currency, timezone, api_version, settings, created_at`

func scanTenant(row pgx.Row) (*tenantOut, error) {
	var t tenantOut
	var created time.Time
	var settings []byte
	if err := row.Scan(&t.ID, &t.ParentTenantID, &t.Name, &t.Status, &t.Country, &t.DefaultCurrency, &t.Timezone, &t.APIVersion,
		&settings, &created); err != nil {
		return nil, db.NotFound(err)
	}
	t.Object, t.CreatedAt = "tenant", Time(created)
	t.Country, t.DefaultCurrency = strings.TrimSpace(t.Country), strings.TrimSpace(t.DefaultCurrency)
	if len(bytes.TrimSpace(settings)) == 0 {
		settings = []byte("{}")
	}
	t.Settings = settings
	return &t, nil
}

func loadTenant(ctx context.Context, tx db.Tx, id string, lock bool) (*tenantOut, error) {
	q := `SELECT ` + tenantCols + ` FROM tenants WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	return scanTenant(tx.QueryRow(ctx, q, id))
}

func (s *Server) getTenant(w http.ResponseWriter, r *http.Request) error {
	// The contract lists no scopes: open to every dashboard role and to unrestricted secret
	// keys, closed to restricted keys (IMPLEMENTATION_NOTES §10.8).
	p, err := adminAccess(r, "", false)
	if err != nil {
		return err
	}
	var t *tenantOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		var err error
		t, err = loadTenant(r.Context(), tx, p.TenantID, false)
		return err
	})
	if err != nil {
		return err
	}
	httpx.OK(w, t)
	return nil
}

type tenantUpdateRequest struct {
	Name            *string         `json:"name"`
	DefaultCurrency *string         `json:"default_currency"`
	Timezone        *string         `json:"timezone"`
	APIVersion      *string         `json:"api_version"`
	Settings        json.RawMessage `json:"settings"`
}

var currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)
var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

// dangerousSettings may only be changed by owners (tenant:dangerous), REQ-SM-003.
var dangerousSettings = []string{"auto_refund_duplicates", "require_mfa", "return_url_domains", "customer_retention_days"}

// mergeSettings applies a JSON merge patch (null deletes a key) to the stored settings and
// validates the result. It returns the merged document and the names of changed keys.
func mergeSettings(stored, patch json.RawMessage) (json.RawMessage, []string, error) {
	cur := map[string]json.RawMessage{}
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &cur); err != nil {
			return nil, nil, err
		}
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal(patch, &p); err != nil || p == nil {
		return nil, nil, apierr.Invalid("settings", "settings must be an object")
	}
	var changed []string
	for k, v := range p {
		old, had := cur[k]
		if string(bytes.TrimSpace(v)) == "null" {
			if had {
				delete(cur, k)
				changed = append(changed, k)
			}
			continue
		}
		if !had || !jsonEqual(old, v) {
			changed = append(changed, k)
		}
		cur[k] = v
	}
	sort.Strings(changed)
	kb, _ := json.Marshal(cur)
	parsed, err := tenant.ParseSettings(kb)
	if err == nil {
		err = parsed.Check(changed)
	}
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), "tenant settings: ")
		return nil, nil, apierr.Invalid("settings", "invalid settings: %s", msg)
	}
	out, err := json.Marshal(cur)
	return out, changed, err
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

func (s *Server) updateTenant(w http.ResponseWriter, r *http.Request) error {
	// Authorize before validating the body (09 §9.4). Settings apply to both environments, so
	// test-mode keys are refused (tenant:write is tenant-wide, auth.TenantWideScope).
	p, err := adminAccess(r, auth.ScopeTenantWrite, false, auth.RoleOwner, auth.RoleAdmin)
	if err != nil {
		return err
	}
	var req tenantUpdateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Name == nil && req.DefaultCurrency == nil && req.Timezone == nil && req.APIVersion == nil && req.Settings == nil {
		return apierr.New("invalid_request", "send at least one field to update")
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || len(n) > 200 {
			return apierr.Invalid("name", "name must be 1–200 characters")
		}
		req.Name = &n
	}
	if req.DefaultCurrency != nil && !currencyRe.MatchString(*req.DefaultCurrency) {
		return apierr.Invalid("default_currency", "default_currency must be an ISO 4217 code such as INR")
	}
	if req.Timezone != nil {
		if _, err := time.LoadLocation(*req.Timezone); err != nil || *req.Timezone == "" || *req.Timezone == "Local" {
			return apierr.Invalid("timezone", "timezone must be an IANA time zone such as Asia/Kolkata")
		}
	}
	if req.APIVersion != nil && !s.versions[*req.APIVersion] {
		return apierr.Invalid("api_version", "unsupported API version (supported: %s)", strings.Join(s.cfg.APIVersions, ", "))
	}
	// Tenant settings apply to both environments, live included.
	if err := httpx.RequireReauth(r, s.cfg.Now()); err != nil {
		return err
	}
	var t *tenantOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		ctx := r.Context()
		cur, err := loadTenant(ctx, tx, p.TenantID, true)
		if err != nil {
			return err
		}
		details := map[string]any{}
		var fields []string
		settings := cur.Settings
		if req.Settings != nil {
			merged, changed, err := mergeSettings(cur.Settings, req.Settings)
			if err != nil {
				return err
			}
			for _, k := range changed {
				for _, d := range dangerousSettings {
					if k == d && !p.Can(auth.ScopeTenantDangerous) {
						return apierr.Param("permission_denied", "settings."+k, "only the account owner can change %s", k)
					}
				}
				// The owner must pass the requirement too, with a factor verified in this session.
				// Checked for relaxing it as well: a session that only proved a password must not.
				if k == "require_mfa" && !p.MFAVerified {
					return apierr.Transition("set up two-step verification for your own account, or confirm it, before you change require_mfa")
				}
			}
			if len(changed) > 0 {
				settings = merged
				details["settings_changed"] = changed
				fields = append(fields, "settings")
			}
		}
		set := func(name string, v *string, old string) {
			if v != nil && *v != old {
				fields = append(fields, name)
				details[name] = map[string]string{"from": old, "to": *v}
			}
		}
		set("name", req.Name, cur.Name)
		set("default_currency", req.DefaultCurrency, cur.DefaultCurrency)
		set("timezone", req.Timezone, cur.Timezone)
		set("api_version", req.APIVersion, cur.APIVersion)
		if len(fields) == 0 {
			t = cur
			return nil
		}
		t, err = scanTenant(tx.QueryRow(ctx, `UPDATE tenants SET name = coalesce($2, name), default_currency = coalesce($3, default_currency),
			timezone = coalesce($4, timezone), api_version = coalesce($5, api_version), settings = $6::jsonb
			WHERE id = $1 RETURNING `+tenantCols, p.TenantID, req.Name, req.DefaultCurrency, req.Timezone, req.APIVersion, string(settings)))
		if err != nil {
			return err
		}
		details["fields"] = fields
		if err := auditTx(ctx, tx, r, "tenant.updated", "tenant", p.TenantID, details); err != nil {
			return err
		}
		if ch, _ := details["settings_changed"].([]string); len(ch) > 0 {
			for _, k := range ch {
				for _, d := range dangerousSettings {
					if k == d {
						if err := auditTx(ctx, tx, r, "tenant.dangerous_setting_changed", "tenant", p.TenantID,
							map[string]any{"setting": k, "value": json.RawMessage(settingValue(settings, k))}); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.cfg.Tenants != nil {
		s.cfg.Tenants.Invalidate(p.TenantID)
	}
	httpx.OK(w, t)
	return nil
}

func settingValue(settings json.RawMessage, key string) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(settings, &m) != nil || m[key] == nil {
		return []byte("null")
	}
	return m[key]
}

// tenantCreator authorizes sub-tenant management: platform:act_as (restricted platform keys)
// or the owner of the platform tenant (REQ-TEN-003).
func tenantCreator(r *http.Request) (*auth.Principal, error) {
	p, err := requireMerchant(r)
	if err != nil {
		return nil, err
	}
	if p.Can(auth.ScopePlatformActAs) || (p.Kind == auth.KindUser && p.Role == auth.RoleOwner) {
		return p, nil
	}
	return nil, apierr.New("permission_denied", "managing sub-tenants requires the platform:act_as scope or the owner role")
}

type tenantCreateRequest struct {
	Name            string `json:"name"`
	Country         string `json:"country"`
	DefaultCurrency string `json:"default_currency"`
	Timezone        string `json:"timezone"`
}

func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) error {
	// Authorize before validating the body (09 §9.4).
	p, err := tenantCreator(r)
	if err != nil {
		return err
	}
	var req tenantCreateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 200 {
		return apierr.Invalid("name", "name must be 1–200 characters")
	}
	if !countryRe.MatchString(req.Country) {
		return apierr.Invalid("country", "country must be an ISO 3166-1 alpha-2 code such as IN")
	}
	if !currencyRe.MatchString(req.DefaultCurrency) {
		return apierr.Invalid("default_currency", "default_currency must be an ISO 4217 code such as INR")
	}
	if req.Timezone == "" {
		req.Timezone = "Asia/Kolkata"
	}
	if _, err := time.LoadLocation(req.Timezone); err != nil || req.Timezone == "Local" {
		return apierr.Invalid("timezone", "timezone must be an IANA time zone such as Asia/Kolkata")
	}
	if err := httpx.RequireReauth(r, s.cfg.Now()); err != nil {
		return err
	}
	var t *tenantOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		ctx := r.Context()
		var org *string
		var parentStatus string
		if err := tx.QueryRow(ctx, `SELECT organization_id, status FROM tenants WHERE id = $1`, p.TenantID).Scan(&org, &parentStatus); err != nil {
			return err
		}
		if parentStatus != "active" {
			return apierr.Transition("the platform tenant is %s", parentStatus)
		}
		id := ids.New(ids.Tenant)
		var err error
		t, err = scanTenant(tx.QueryRow(ctx, `INSERT INTO tenants (id, organization_id, parent_tenant_id, name, country, default_currency, timezone, api_version, settings)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'{}') RETURNING `+tenantCols, id, org, p.TenantID, req.Name, req.Country, req.DefaultCurrency,
			req.Timezone, s.latest))
		if err != nil {
			return err
		}
		if p.Kind == auth.KindUser {
			// The creating owner administers the sub-tenant from the same login.
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1,$2,'owner')`, p.UserID, id); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, r, "tenant.created", "tenant", id, map[string]any{"name": req.Name, "parent_tenant_id": p.TenantID})
	})
	if err != nil {
		return err
	}
	httpx.Created(w, t)
	return nil
}

func (s *Server) listTenants(w http.ResponseWriter, r *http.Request) error {
	p, err := tenantCreator(r)
	if err != nil {
		return err
	}
	pg, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	var list []*tenantOut
	err = s.cfg.DB.System(r.Context(), func(tx db.Tx) error {
		args := []any{p.TenantID, pg.Limit + 1}
		q := `SELECT ` + tenantCols + ` FROM tenants WHERE parent_tenant_id = $1`
		if pg.StartingAfter != "" {
			args = append(args, pg.StartingAfter)
			q += ` AND id > $3`
		}
		rows, err := tx.Query(r.Context(), q+` ORDER BY id LIMIT $2`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			t, err := scanTenant(rows)
			if err != nil {
				return err
			}
			list = append(list, t)
		}
		return rows.Err()
	})
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return err
	}
	more := len(list) > pg.Limit
	if more {
		list = list[:pg.Limit]
	}
	if list == nil {
		list = []*tenantOut{}
	}
	next := ""
	if len(list) > 0 {
		next = list[len(list)-1].ID
	}
	httpx.List(w, list, more, next)
	return nil
}
