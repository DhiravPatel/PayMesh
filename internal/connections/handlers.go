package connections

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/outbox"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// Overlap bounds for rotate_credentials (09 §9.1.4; same model as webhook secrets, 07 §7.2.3:
// default 24 h, max 7 days).
const (
	defaultOverlapHours = 24
	maxOverlapHours     = 168
)

// ---------------- Adapters ----------------

// AdapterObject is one entry of GET /v1/admin/adapters.
type AdapterObject struct {
	Object             string              `json:"object"`
	Code               string              `json:"code"`
	DisplayName        string              `json:"display_name"`
	Version            string              `json:"version"`
	Maturity           string              `json:"maturity"`
	DocsURL            string              `json:"docs_url"`
	DocsReviewedAt     string              `json:"docs_reviewed_at,omitempty"`
	ProviderAPIVersion string              `json:"provider_api_version,omitempty"`
	Credentials        []AdapterCredential `json:"credentials"`
	SettingsSchema     map[string]any      `json:"settings_schema"`
	Methods            []AdapterMethod     `json:"methods"`
	Currencies         []string            `json:"currencies"`
	LiveAllowed        bool                `json:"live_allowed"`
	// Setup is what to do in the provider's dashboard, in order; WebhookEvents are the events to
	// choose for the webhook there.
	Setup         []string `json:"setup"`
	WebhookEvents []string `json:"webhook_events"`
	// Plugin is set for an out-of-process adapter.
	Plugin *PluginState `json:"plugin,omitempty"`
}

// PluginState says how an out-of-process adapter (05 §5.6) is doing. Its errors stay in the
// operator's logs: they name files and hosts of the deployment.
type PluginState struct {
	Kind     string     `json:"kind"` // launched | socket | address
	State    string     `json:"state"`
	Since    stamp.Time `json:"since"`
	Restarts int        `json:"restarts"`
}

// AdapterCredential describes one credential field the dashboard asks for.
type AdapterCredential struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Secret   bool   `json:"secret"`
	Optional bool   `json:"optional"`
	// Webhook marks the credential that verifies inbound webhooks (kept for the overlap
	// window on rotation).
	Webhook bool `json:"webhook,omitempty"`
	// Help says where to find the value; Prefixes are its beginnings in this environment.
	Help     string   `json:"help,omitempty"`
	Prefixes []string `json:"prefixes,omitempty"`
	// AfterWebhook: the provider issues it once it has the webhook URL, so it may be added later.
	AfterWebhook bool `json:"after_webhook,omitempty"`
}

// AdapterMethod is a method the adapter declares with its default configuration. verified is
// true when the method's maturity is at least sandbox_verified (REQ-ADP-003); maturity
// carries the exact level.
type AdapterMethod struct {
	Type     sdk.MethodType `json:"type"`
	Flows    []string       `json:"flows"`
	Verified bool           `json:"verified"`
	Maturity string         `json:"maturity,omitempty"`
}

func (s *Service) listAdapters(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsRead); err != nil {
		return err
	}
	env := sdk.Environment(httpx.Scope(r).Environment)
	out := []AdapterObject{}
	var plugs map[string]PluginState
	if s.plugs != nil {
		plugs = s.plugs()
	}
	for _, a := range s.reg.Adapters() {
		o := AdapterObject{Object: "adapter", Code: a.Info.Code, DisplayName: a.Info.DisplayName, Version: a.Info.Version,
			Maturity: string(a.Info.Maturity), DocsURL: a.Info.DocsURL, ProviderAPIVersion: a.Info.ProviderAPIVersion,
			Credentials: []AdapterCredential{}, SettingsSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Methods: []AdapterMethod{}, Currencies: []string{}, LiveAllowed: a.LiveAllowed(),
			Setup: []string{}, WebhookEvents: []string{}}
		if st, ok := plugs[a.Info.Code]; ok {
			o.Plugin = &st
		}
		if !a.Info.DocsReviewedAt.IsZero() {
			o.DocsReviewedAt = a.Info.DocsReviewedAt.Format("2006-01-02")
		}
		if a.Manifest != nil {
			for _, c := range a.Manifest.Credentials {
				o.Credentials = append(o.Credentials, AdapterCredential{Name: c.Name, Label: c.Label, Secret: c.Secret,
					Optional: c.Optional || (a.Info.Code == "sandbox" && c.Webhook), Webhook: c.Webhook,
					Help: c.Help, Prefixes: c.Prefixes[env], AfterWebhook: c.AfterWebhook})
			}
			if a.Manifest.Setup != nil {
				o.Setup = a.Manifest.Setup
			}
			if a.Manifest.SettingsSchema != nil {
				o.SettingsSchema = a.Manifest.SettingsSchema
			}
		}
		// Capabilities of a default configuration (no credentials, no settings). They can grow
		// with settings (e.g. upi_collect), which the connection's own capabilities show.
		cctx, cancel := context.WithTimeout(r.Context(), 5*time.Second) // a plugin may be slow to answer
		caps, err := a.Provider.Capabilities(cctx, sdk.Connection{Environment: env, Settings: map[string]string{},
			Credentials: sdk.StaticCredentials{}, Clock: sdk.SystemClock{}})
		cancel()
		if err == nil {
			for _, m := range caps.Methods {
				flows := m.Flows
				if flows == nil {
					flows = []string{}
				}
				o.Methods = append(o.Methods, AdapterMethod{Type: m.Type, Flows: flows,
					Verified: m.Verified.AtLeast(sdk.MaturitySandboxVerified), Maturity: string(m.Verified)})
			}
			if caps.Currencies != nil {
				o.Currencies = caps.Currencies
			}
			if caps.Webhooks.Events != nil {
				o.WebhookEvents = caps.Webhooks.Events
			}
		} else {
			s.log.Warn("adapter capabilities unavailable", "adapter", a.Info.Code, "error", err)
		}
		out = append(out, o)
	}
	httpx.List(w, out, false, "")
	return nil
}

// ---------------- Create ----------------

type createRequest struct {
	Provider          string                                 `json:"provider"`
	DisplayName       string                                 `json:"display_name"`
	Environment       string                                 `json:"environment"`
	Credentials       map[string]string                      `json:"credentials"`
	EnabledMethods    json.RawMessage                        `json:"enabled_methods"`
	Currencies        []string                               `json:"currencies"`
	Limits            map[sdk.MethodType]routing.AmountLimit `json:"limits"`
	Fees              []routing.FeeRule                      `json:"fees"`
	Settings          map[string]any                         `json:"settings"`
	Maintenance       []routing.Window                       `json:"maintenance"`
	RoutingOrder      *int                                   `json:"routing_order"`
	AllowExperimental *bool                                  `json:"allow_experimental"`
	// Status is active (default) or disabled_for_new_payments: test the connection first, then
	// enable it for customers. A live connection is active only with skip_check.
	Status string `json:"status"`
	skipCheck
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	// Storing live credentials is as sensitive as rotating them (09 §9.4).
	if sc.Environment == string(sdk.EnvLive) {
		if err := httpx.RequireReauth(r, s.now()); err != nil {
			return err
		}
	}
	var req createRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.Provider = strings.TrimSpace(req.Provider)
	if req.Provider == "" {
		return apierr.Invalid("provider", "provider is required")
	}
	a, ok := s.reg.Adapter(req.Provider)
	if !ok {
		return apierr.Invalid("provider", "unknown provider %q (see GET /v1/admin/adapters)", req.Provider)
	}
	if req.Environment == "" {
		req.Environment = sc.Environment
	}
	if req.Environment != sc.Environment {
		return apierr.Invalid("environment", "environment must be %q: connections are created in the environment of the key or session", sc.Environment)
	}
	env := sdk.Environment(sc.Environment)
	if env == sdk.EnvLive && !a.LiveAllowed() {
		// REQ-SBX-002: the sandbox (and any adapter whose manifest says live_allowed: false)
		// can never back a live connection.
		return apierr.Invalid("provider", "the %s adapter cannot be used on live connections", a.Info.Code)
	}
	if req.Status == "" {
		req.Status = "active"
	}
	if req.Status != "active" && req.Status != "disabled_for_new_payments" {
		return apierr.Invalid("status", "status must be active or disabled_for_new_payments")
	}
	if err := req.skipCheck.valid(); err != nil {
		return err
	}
	// A new connection has proved nothing, so a live one starts closed to customers.
	if gated(env) && req.Status == "active" {
		if !req.Skip {
			return notVerified(nil)
		}
		if err := req.skipCheck.use(r, s.now()); err != nil {
			return err
		}
	}
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if req.DisplayName == "" {
		req.DisplayName = a.Info.DisplayName
	}
	if len(req.DisplayName) > 100 {
		return apierr.Invalid("display_name", "display_name must be at most 100 characters")
	}
	if req.Credentials == nil {
		req.Credentials = map[string]string{}
	}
	if a.Info.Code == "sandbox" && a.Manifest != nil {
		// The sandbox signs its simulated webhooks with a secret PayMesh generates when the
		// developer does not choose one (manifest label "generated when omitted").
		if wf := a.Manifest.WebhookCredential(); wf != "" && req.Credentials[wf] == "" {
			req.Credentials[wf] = "whsec_" + ids.Random(32)
		}
	}
	if err := invalid(checkCredentialFields(a, env, req.Credentials, true)); err != nil {
		return err
	}
	if req.Settings == nil {
		req.Settings = map[string]any{}
	}
	if req.RoutingOrder != nil && (*req.RoutingOrder < 0 || *req.RoutingOrder > 10000) {
		return apierr.Invalid("routing_order", "routing_order must be within 0..10000")
	}
	methods, iss := parseEnabledMethods(req.EnabledMethods)
	if err := invalid(iss); err != nil {
		return err
	}

	id := ids.New(ids.Connection)
	tmp := &registry.Conn{ID: id, TenantID: sc.TenantID, Environment: env, AdapterCode: a.Info.Code, DisplayName: req.DisplayName,
		Status: req.Status, Settings: req.Settings, ConfigVersion: 1, Adapter: a}
	conn := s.reg.SDKConn(tmp)
	defer func() {
		// SDKConn caches an HTTP client per connection id; drop it, the stored connection gets
		// a fresh one built from the committed row.
		s.reg.Invalidate(context.WithoutCancel(ctx), id)
	}()
	conn.Credentials = sdk.StaticCredentials(req.Credentials)
	caps, err := capabilitiesFor(ctx, a, conn)
	if err != nil {
		return apierr.Invalid("settings", "the %s adapter rejected this configuration", a.Info.Code).Wrap(err)
	}
	cfg := config{EnabledMethods: methods, Currencies: req.Currencies, Limits: req.Limits, Fees: req.Fees,
		Settings: req.Settings, Maintenance: req.Maintenance}
	if cfg.EnabledMethods == nil {
		cfg.EnabledMethods = defaultMethods(caps)
	}
	if cfg.Currencies == nil {
		cfg.Currencies = append([]string(nil), caps.Currencies...)
	}
	if err := invalid(append(checkConfig(a, caps, &cfg), checkAdapterSettings(a, conn)...)); err != nil {
		return err
	}

	// Check the credentials with the provider before anything is stored. A definitive
	// rejection refuses the connection (nothing is written); a provider that cannot be reached
	// does not block setup: the connection is created with credentials_status "unknown" and
	// can be re-checked with /validate.
	check := checkCredentials(ctx, a, conn)
	if check.Status == "invalid" {
		return apierr.New("credentials_invalid", "%s", check.Issues[0].Message).WithDetails(map[string]any{"issues": check.Issues})
	}
	fp, _ := fingerprintOf(a, req.Credentials)
	allowExp := req.AllowExperimental != nil && *req.AllowExperimental
	order := 0
	if req.RoutingOrder != nil {
		order = *req.RoutingOrder
	}
	var checkedAt *time.Time
	if check.Status != "unknown" {
		t := s.now()
		checkedAt = &t
	}
	secrets := make(map[string][]byte, len(req.Credentials))
	for k, v := range req.Credentials {
		secrets[k] = []byte(v)
	}
	var obj Object
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO provider_connections (id, tenant_id, environment, adapter_code, display_name,
			enabled_methods, currencies, limits, fees, settings, maintenance, routing_order, allow_experimental, credential_fingerprint,
			credentials_status, credentials_checked_at, status, disabled_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14,''),$15,$16,$17,CASE WHEN $17 <> 'active' THEN $18::timestamptz END)`,
			id, sc.TenantID, sc.Environment, a.Info.Code, req.DisplayName, httpx.MustJSON(cfg.EnabledMethods), cfg.Currencies,
			jsonOr(cfg.Limits, "{}"), jsonOr(cfg.Fees, "[]"), httpx.MustJSON(cfg.Settings), jsonOr(cfg.Maintenance, "[]"), order, allowExp,
			fp, check.Status, checkedAt, req.Status, s.now()); err != nil {
			return err
		}
		if err := s.vault.PutSecrets(ctx, tx, registry.SecretRef(tmp), secrets, 0); err != nil {
			return err
		}
		details := map[string]any{
			"provider": a.Info.Code, "fields": slices.Sorted(maps.Keys(req.Credentials)), "credentials_status": check.Status,
			"enabled_methods": cfg.EnabledMethods, "currencies": cfg.Currencies, "status": req.Status}
		if why := skipReason(req.skipCheck, gated(env) && req.Status == "active"); why != nil {
			details["skip_check_reason"] = why
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "connection.created", id, details)); err != nil {
			return err
		}
		c, err := s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		obj, err = s.object(ctx, tx, c)
		return err
	})
	if err != nil {
		return err
	}
	httpx.Created(w, obj)
	return nil
}

// jsonOr marshals v, or returns def for nil maps/slices (NOT NULL jsonb columns).
func jsonOr(v any, def string) []byte {
	b := httpx.MustJSON(v)
	if string(b) == "null" {
		return []byte(def)
	}
	return b
}

// ---------------- Read ----------------

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsRead); err != nil {
		return err
	}
	page, err := httpx.Pagination(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	status, provider := q.Get("status"), q.Get("provider")
	if status != "" && status != "active" && status != "disabled_for_new_payments" && status != "disabled" {
		return apierr.Invalid("status", "status must be active, disabled_for_new_payments or disabled")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	out := []Object{}
	hasMore := false
	err = s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		list, err := s.reg.ListScope(ctx, tx, sc)
		if err != nil {
			return err
		}
		// Connections per tenant are few; the routing order (routing_order, created_at, id) is
		// the natural listing order, so paginate it in memory.
		started := page.StartingAfter == ""
		for _, c := range list {
			if !started {
				started = c.ID == page.StartingAfter
				continue
			}
			if (status != "" && c.Status != status) || (provider != "" && c.AdapterCode != provider) {
				continue
			}
			if len(out) == page.Limit {
				hasMore = true
				break
			}
			o, err := s.object(ctx, tx, c)
			if err != nil {
				return err
			}
			out = append(out, o)
		}
		if !started {
			return apierr.Invalid("starting_after", "no such connection: '%s'", page.StartingAfter)
		}
		return nil
	})
	if err != nil {
		return err
	}
	next := ""
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	httpx.List(w, out, hasMore, next)
	return nil
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	o, err := s.fresh(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, o)
	return nil
}

// ---------------- Update ----------------

type updateRequest struct {
	DisplayName    *string                                 `json:"display_name"`
	EnabledMethods json.RawMessage                         `json:"enabled_methods"`
	Currencies     *[]string                               `json:"currencies"`
	Limits         *map[sdk.MethodType]routing.AmountLimit `json:"limits"`
	Fees           *[]routing.FeeRule                      `json:"fees"`
	// Settings are merged: a key set to null is removed, other keys are replaced.
	Settings          map[string]any    `json:"settings"`
	Maintenance       *[]routing.Window `json:"maintenance"`
	RoutingOrder      *int              `json:"routing_order"`
	AllowExperimental *bool             `json:"allow_experimental"`
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	var req updateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	var obj Object
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		c, err := s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		if c.Adapter == nil {
			return apierr.New("connection_disabled", "the %s adapter is not available in this build", c.AdapterCode)
		}
		changed := []string{}
		cfg := config{EnabledMethods: c.EnabledMethods, Currencies: append([]string(nil), c.Currencies...), Limits: c.Limits,
			Fees: c.Fees, Settings: maps.Clone(c.Settings), Maintenance: c.Maintenance}
		name := c.DisplayName
		if req.DisplayName != nil {
			name = strings.TrimSpace(*req.DisplayName)
			if name == "" || len(name) > 100 {
				return apierr.Invalid("display_name", "display_name must be 1..100 characters")
			}
			changed = append(changed, "display_name")
		}
		if len(req.EnabledMethods) > 0 {
			m, iss := parseEnabledMethods(req.EnabledMethods)
			if err := invalid(iss); err != nil {
				return err
			}
			cfg.EnabledMethods = m
			changed = append(changed, "enabled_methods")
		}
		if req.Currencies != nil {
			cfg.Currencies = *req.Currencies
			changed = append(changed, "currencies")
		}
		if req.Limits != nil {
			cfg.Limits = *req.Limits
			changed = append(changed, "limits")
		}
		if req.Fees != nil {
			cfg.Fees = *req.Fees
			changed = append(changed, "fees")
		}
		if req.Settings != nil {
			for k, v := range req.Settings {
				if v == nil {
					delete(cfg.Settings, k)
				} else {
					cfg.Settings[k] = v
				}
			}
			changed = append(changed, "settings")
		}
		if req.Maintenance != nil {
			cfg.Maintenance = *req.Maintenance
			changed = append(changed, "maintenance")
		}
		order := c.RoutingOrder
		if req.RoutingOrder != nil {
			if *req.RoutingOrder < 0 || *req.RoutingOrder > 10000 {
				return apierr.Invalid("routing_order", "routing_order must be within 0..10000")
			}
			order = *req.RoutingOrder
			changed = append(changed, "routing_order")
		}
		allowExp := c.AllowExperimental
		if req.AllowExperimental != nil {
			allowExp = *req.AllowExperimental
			changed = append(changed, "allow_experimental")
		}
		if len(changed) == 0 {
			obj, err = s.object(ctx, tx, c)
			return err
		}
		// What the connection sends customers to and which account it charges are as sensitive
		// as its credentials: in live, changing provider settings (not only reconciliation
		// ones), the enabled methods or allow_experimental needs the re-authentication that
		// creating the connection does (09 §9.4; API keys are exempt).
		settingsDelta := settingsDiff(c.Settings, cfg.Settings)
		methodsChanged := string(mustJSON(cfg.EnabledMethods)) != string(mustJSON(c.EnabledMethods))
		if sc.Environment == string(sdk.EnvLive) &&
			(providerSettings(cfg.Settings) != providerSettings(c.Settings) || methodsChanged || allowExp != c.AllowExperimental) {
			if err := httpx.RequireReauth(r, s.now()); err != nil {
				return err
			}
		}
		next := *c
		next.Settings = cfg.Settings
		next.ConfigVersion = c.ConfigVersion + 1
		nextConn := s.reg.SDKConn(&next)
		caps, err := capabilitiesFor(ctx, c.Adapter, nextConn)
		if err != nil {
			return apierr.Invalid("settings", "the %s adapter rejected this configuration", c.AdapterCode).Wrap(err)
		}
		if err := invalid(append(checkConfig(c.Adapter, caps, &cfg), checkAdapterSettings(c.Adapter, nextConn)...)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE provider_connections SET display_name=$2, enabled_methods=$3, currencies=$4, limits=$5, fees=$6,
			settings=$7, maintenance=$8, routing_order=$9, allow_experimental=$10, config_version=config_version+1 WHERE id=$1 AND tenant_id=$11`,
			id, name, httpx.MustJSON(cfg.EnabledMethods), cfg.Currencies, jsonOr(cfg.Limits, "{}"), jsonOr(cfg.Fees, "[]"),
			httpx.MustJSON(cfg.Settings), jsonOr(cfg.Maintenance, "[]"), order, allowExp, sc.TenantID); err != nil {
			return err
		}
		if providerSettings(cfg.Settings) != providerSettings(c.Settings) { // may name another provider account
			if err := s.resetChecks(ctx, tx, sc, id); err != nil {
				return err
			}
		}
		details := map[string]any{"changed": changed, "config_version": next.ConfigVersion}
		// Old and new values of what changed (settings hold no credentials).
		if len(settingsDelta) > 0 {
			details["settings"] = settingsDelta
		}
		if methodsChanged {
			details["enabled_methods"] = map[string]any{"old": c.EnabledMethods, "new": cfg.EnabledMethods}
		}
		if allowExp != c.AllowExperimental {
			details["allow_experimental"] = map[string]any{"old": c.AllowExperimental, "new": allowExp}
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "connection.updated", id, details)); err != nil {
			return err
		}
		c, err = s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		obj, err = s.object(ctx, tx, c)
		return err
	})
	s.reg.Invalidate(context.WithoutCancel(ctx), id)
	if err != nil {
		return err
	}
	httpx.OK(w, obj)
	return nil
}

// ---------------- Validate ----------------

// ValidationResult is the response of POST .../validate (IMPLEMENTATION_NOTES §8).
type ValidationResult struct {
	ConnectionID string     `json:"connection_id"`
	ValidatedAt  stamp.Time `json:"validated_at"`
	Valid        bool       `json:"valid"`
	Issues       []issue    `json:"issues"`
}

func (s *Service) validate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	if err := httpx.Decode(w, r, &struct{}{}); err != nil {
		return err
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	c, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	if c.Adapter == nil {
		res := ValidationResult{ConnectionID: id, ValidatedAt: stamp.At(s.now()), Issues: []issue{{Code: "adapter_unavailable", Message: "the " + c.AdapterCode + " adapter is not available in this build"}}}
		httpx.OK(w, res)
		return nil
	}
	check := checkCredentials(ctx, c.Adapter, s.reg.SDKConn(c))
	res := ValidationResult{ConnectionID: id, ValidatedAt: stamp.At(s.now()), Valid: check.Status == "valid", Issues: check.Issues}
	if res.Issues == nil {
		res.Issues = []issue{}
	}
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		// A check that could not reach the provider says nothing about the credentials: keep
		// the previous status.
		if check.Status != "unknown" {
			if _, err := tx.Exec(ctx, `UPDATE provider_connections SET credentials_status=$2, credentials_checked_at=$3 WHERE id=$1 AND tenant_id=$4`,
				id, check.Status, s.now(), sc.TenantID); err != nil {
				return err
			}
		}
		if check.Status == "invalid" && c.CredentialsStatus != "invalid" {
			// On the transition to invalid (07 §7.2.4).
			if err := s.emit(ctx, tx, sc, id, outbox.Event{Type: EventCredentialsInvalid,
				Previous: map[string]any{"credentials_status": c.CredentialsStatus}}); err != nil {
				return err
			}
		}
		_, err := audit.Write(ctx, tx, auditEvent(r, "connection.validated", id, map[string]any{"result": check.Status}))
		return err
	})
	if check.Status != "unknown" {
		s.reg.Invalidate(context.WithoutCancel(ctx), id)
	}
	if err != nil {
		return err
	}
	httpx.OK(w, res)
	return nil
}

// ---------------- Rotate ----------------

type rotateRequest struct {
	Credentials  map[string]string `json:"credentials"`
	OverlapHours *int              `json:"overlap_hours"`
}

func (s *Service) rotate(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	// Credential rotation is a sensitive action in every environment (09 §9.4).
	if err := httpx.RequireReauth(r, s.now()); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	var req rotateRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	overlap := defaultOverlapHours
	if req.OverlapHours != nil {
		overlap = *req.OverlapHours
	}
	if overlap < 0 || overlap > maxOverlapHours {
		return apierr.Invalid("overlap_hours", "overlap_hours must be within 0..%d", maxOverlapHours)
	}
	if len(req.Credentials) == 0 {
		return apierr.Invalid("credentials", "credentials are required")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	c, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	if c.Adapter == nil {
		return apierr.New("connection_disabled", "the %s adapter is not available in this build", c.AdapterCode)
	}
	if err := invalid(checkCredentialFields(c.Adapter, c.Environment, req.Credentials, false)); err != nil {
		return err
	}
	conn := s.reg.SDKConn(c)
	conn.Credentials = mergedCreds{over: sdk.StaticCredentials(req.Credentials), base: conn.Credentials}
	check := checkCredentials(ctx, c.Adapter, conn)
	if check.Status == "invalid" {
		return apierr.New("credentials_invalid", "%s", check.Issues[0].Message).WithDetails(map[string]any{"issues": check.Issues})
	}
	webhookField := ""
	if c.Adapter.Manifest != nil {
		webhookField = c.Adapter.Manifest.WebhookCredential()
	}
	// Only the webhook credential keeps its previous version: it is what inbound webhooks
	// signed before the provider-side switch are verified with (09 §9.1.4, 07 §7.1.2). Other
	// previous credentials have no reader, so they are destroyed at once.
	withOverlap, immediate := map[string][]byte{}, map[string][]byte{}
	for k, v := range req.Credentials {
		if k == webhookField && overlap > 0 {
			withOverlap[k] = []byte(v)
		} else {
			immediate[k] = []byte(v)
		}
	}
	fp, fpChanged := fingerprintOf(c.Adapter, req.Credentials)
	ref := registry.SecretRef(c)
	var obj Object
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		if len(withOverlap) > 0 {
			if err := s.vault.PutSecrets(ctx, tx, ref, withOverlap, time.Duration(overlap)*time.Hour); err != nil {
				return err
			}
		}
		if len(immediate) > 0 {
			if err := s.vault.PutSecrets(ctx, tx, ref, immediate, 0); err != nil {
				return err
			}
		}
		var checked *time.Time
		if check.Status != "unknown" {
			t := s.now()
			checked = &t
		}
		if _, err := tx.Exec(ctx, `UPDATE provider_connections SET credentials_status=$2, credentials_checked_at=$3,
			credential_fingerprint = CASE WHEN $4 THEN NULLIF($5,'') ELSE credential_fingerprint END,
			config_version=config_version+1 WHERE id=$1 AND tenant_id=$6`, id, check.Status, checked, fpChanged, fp, sc.TenantID); err != nil {
			return err
		}
		if err := s.resetChecks(ctx, tx, sc, id); err != nil {
			return err
		}
		details := map[string]any{"fields": slices.Sorted(maps.Keys(req.Credentials)), "overlap_hours": overlap,
			"credentials_status": check.Status}
		if webhookField != "" {
			details["webhook_field"] = webhookField
		}
		if _, err := audit.Write(ctx, tx, auditEvent(r, "connection.credentials_rotated", id, details)); err != nil {
			return err
		}
		cur, err := s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		obj, err = s.object(ctx, tx, cur)
		return err
	})
	s.reg.Invalidate(context.WithoutCancel(ctx), id)
	if err != nil {
		return err
	}
	httpx.OK(w, obj)
	return nil
}

// ---------------- Disable / enable ----------------

type disableRequest struct {
	// Status is disabled_for_new_payments (default: routing skips the connection, refunds,
	// captures and status inquiries on existing payments continue, 08 §8.1.4) or disabled.
	Status string `json:"status"`
}

func (s *Service) disable(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	var req disableRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.Status == "" {
		req.Status = "disabled_for_new_payments"
	}
	if req.Status != "disabled_for_new_payments" && req.Status != "disabled" {
		return apierr.Invalid("status", "status must be disabled_for_new_payments or disabled")
	}
	return s.setStatus(w, r, id, req.Status, "connection.disabled", skipCheck{})
}

func (s *Service) enable(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	var req skipCheck
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if err := req.valid(); err != nil {
		return err
	}
	return s.setStatus(w, r, id, "active", "connection.enabled", req)
}

func (s *Service) setStatus(w http.ResponseWriter, r *http.Request, id, status, action string, skip skipCheck) error {
	ctx, sc := r.Context(), httpx.Scope(r)
	var obj Object
	err := s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		c, err := s.loadTx(ctx, tx, sc, id)
		if err != nil {
			return err
		}
		if status == "active" {
			if c.Adapter == nil {
				return apierr.New("connection_disabled", "the %s adapter is not available in this build", c.AdapterCode)
			}
			if c.Environment == sdk.EnvLive && !c.Adapter.LiveAllowed() {
				return apierr.New("connection_disabled", "the %s adapter cannot be used on live connections", c.AdapterCode)
			}
		}
		details := map[string]any{"from": c.Status, "to": status}
		if status == "active" && c.Status != "active" && gated(c.Environment) {
			v, err := s.verification(ctx, tx, c)
			if err != nil {
				return err
			}
			if open := openChecks(v); !v.Verified {
				if !skip.Skip {
					return notVerified(open)
				}
				if err := skip.use(r, s.now()); err != nil {
					return err
				}
				details["skip_check_reason"], details["open_checks"] = skip.Reason, nonNil(open)
			}
		}
		if c.Status != status {
			if _, err := tx.Exec(ctx, `UPDATE provider_connections SET status=$2,
				disabled_at = CASE WHEN $2 = 'active' THEN NULL ELSE coalesce(disabled_at, $3) END WHERE id=$1 AND tenant_id=$4`,
				id, status, s.now(), sc.TenantID); err != nil {
				return err
			}
			if _, err := audit.Write(ctx, tx, auditEvent(r, action, id, details)); err != nil {
				return err
			}
			if c, err = s.loadTx(ctx, tx, sc, id); err != nil {
				return err
			}
		}
		obj, err = s.object(ctx, tx, c)
		return err
	})
	s.reg.Invalidate(context.WithoutCancel(ctx), id)
	if err != nil {
		return err
	}
	httpx.OK(w, obj)
	return nil
}

// ---------------- Capabilities ----------------

// CapabilitiesObject is the response of GET .../capabilities: the adapter-declared
// capabilities for this connection's configuration (05 §5.3.3).
type CapabilitiesObject struct {
	Object       string `json:"object"`
	ConnectionID string `json:"connection_id"`
	// Adapter and Declared are the contract's shape; the embedded fields repeat Declared for
	// clients that read them at the top level.
	Adapter  CapabilitiesAdapter `json:"adapter"`
	Declared sdk.Capabilities    `json:"capabilities"`
	sdk.Capabilities
}

// CapabilitiesAdapter identifies the adapter that declared the capabilities.
type CapabilitiesAdapter struct {
	Code     string `json:"code"`
	Version  string `json:"version"`
	Contract string `json:"contract"`
}

func (s *Service) capabilities(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsRead); err != nil {
		return err
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	ctx := r.Context()
	c, err := s.load(ctx, httpx.Scope(r), id)
	if err != nil {
		return err
	}
	caps, err := s.reg.Capabilities(ctx, c)
	if err != nil {
		return apierr.New("connection_disabled", "capabilities of connection %s are unavailable", id).Wrap(err)
	}
	o := CapabilitiesObject{Object: "connection_capabilities", ConnectionID: id, Adapter: CapabilitiesAdapter{Code: c.AdapterCode},
		Declared: caps, Capabilities: caps}
	if c.Adapter != nil {
		o.Adapter.Version, o.Adapter.Contract = c.Adapter.Info.Version, c.Adapter.Info.ContractVersion
	}
	httpx.OK(w, o)
	return nil
}

// sortedKeys returns the sorted keys of a method map.
func sortedKeys(m map[sdk.MethodType][]string) []sdk.MethodType {
	out := make([]sdk.MethodType, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
