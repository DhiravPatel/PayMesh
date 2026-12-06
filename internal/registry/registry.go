// Package registry knows the built-in adapters and the tenants' provider connections. It builds
// the sdk.Connection handed to adapters (egress-restricted HTTP client, lazily decrypted
// credentials, settings, clock, logger) and caches connection rows and adapter capabilities.
// Replicas invalidate each other with NOTIFY paymesh_config.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/tracing"
	"github.com/paymesh/paymesh/internal/vault"
)

// Adapter is a registered adapter with its manifest.
type Adapter struct {
	Provider sdk.Provider
	Info     sdk.AdapterInfo
	Manifest *sdk.Manifest // nil when the adapter does not ship one
}

// Conn is a provider connection as the core sees it.
type Conn struct {
	ID                    string
	TenantID              string
	Environment           sdk.Environment
	AdapterCode           string
	DisplayName           string
	Status                string
	EnabledMethods        map[sdk.MethodType][]string
	Currencies            []string
	Limits                map[sdk.MethodType]routing.AmountLimit
	Fees                  []routing.FeeRule
	Settings              map[string]any
	Maintenance           []routing.Window
	RoutingOrder          int
	AllowExperimental     bool
	CredentialFingerprint string
	CredentialsStatus     string
	ConfigVersion         int
	DisabledAt            *time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time

	Adapter *Adapter
}

// Scope returns the connection's tenant scope.
func (c *Conn) Scope() db.Scope {
	return db.Scope{TenantID: c.TenantID, Environment: string(c.Environment)}
}

// SettingString returns a setting as string.
func (c *Conn) SettingString(k string) string {
	v, ok := c.Settings[k]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), `"`)
}

// Registry is shared by API and worker.
type Registry struct {
	DB *db.DB
	// Lookup, when set, serves the cache-miss reads of Get and GetAny. Those reads run while
	// callers hold a transaction from DB; a separate pool means a burst of cold lookups can
	// never exhaust DB and deadlock it (each Lookup borrow is one short statement that waits
	// on nothing else). Nil uses DB.
	Lookup         *db.DB
	Vault          *vault.Vault
	BaseURL        string
	SandboxEnabled bool
	Log            *slog.Logger
	// Transport overrides the HTTP transport of adapter clients (tests); the egress allowlist
	// still applies. ExtraEgress adds hosts (tests with httptest servers).
	Transport   http.RoundTripper
	ExtraEgress []string
	Now         func() time.Time

	adapters map[string]*Adapter

	mu      sync.Mutex
	conns   map[string]connEntry
	caps    map[string]capsEntry
	clients map[string]*http.Client
}

type connEntry struct {
	c       *Conn
	expires time.Time
}

type capsEntry struct {
	caps    sdk.Capabilities
	version int
	expires time.Time
}

const connTTL = 30 * time.Second

// New builds a registry from adapter instances. The sandbox adapter is registered only when
// enabled.
func New(d *db.DB, v *vault.Vault, providers []sdk.Provider, baseURL string, sandbox bool, log *slog.Logger) (*Registry, error) {
	if log == nil {
		log = slog.Default()
	}
	r := &Registry{DB: d, Vault: v, BaseURL: strings.TrimRight(baseURL, "/"), SandboxEnabled: sandbox, Log: log,
		adapters: map[string]*Adapter{}, conns: map[string]connEntry{}, caps: map[string]capsEntry{}, clients: map[string]*http.Client{}}
	for _, p := range providers {
		code := p.Code()
		if code == "sandbox" && !sandbox {
			continue
		}
		if _, dup := r.adapters[code]; dup {
			return nil, fmt.Errorf("adapter %q registered twice", code)
		}
		a := &Adapter{Provider: p, Info: p.Info()}
		if mp, ok := p.(sdk.ManifestProvider); ok {
			m := mp.Manifest()
			if err := m.Validate(); err != nil {
				return nil, fmt.Errorf("adapter %s manifest: %w", code, err)
			}
			a.Manifest = &m
		}
		if a.Info.ContractVersion != "" && !sdk.ContractCompatible(a.Info.ContractVersion) {
			return nil, fmt.Errorf("adapter %s targets contract %s, core implements %s", code, a.Info.ContractVersion, sdk.ContractVersion)
		}
		r.adapters[code] = a
	}
	return r, nil
}

func (r *Registry) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Adapter returns a registered adapter.
func (r *Registry) Adapter(code string) (*Adapter, bool) {
	a, ok := r.adapters[code]
	return a, ok
}

// Adapters lists registered adapters sorted by code.
func (r *Registry) Adapters() []*Adapter {
	out := make([]*Adapter, 0, len(r.adapters))
	for _, a := range r.adapters {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Info.Code < out[j].Info.Code })
	return out
}

// LiveAllowed reports whether an adapter may be used with live connections.
func (a *Adapter) LiveAllowed() bool {
	if a.Info.Code == "sandbox" {
		return false
	}
	return a.Manifest == nil || a.Manifest.IsLiveAllowed()
}

// ErrNotFound is returned for unknown connections.
var ErrNotFound = errors.New("connection not found")

const connColumns = `id, tenant_id, environment, adapter_code, display_name, status, enabled_methods, currencies, limits, fees, settings,
	maintenance, routing_order, allow_experimental, coalesce(credential_fingerprint,''), credentials_status, config_version, disabled_at, created_at, updated_at`

func (r *Registry) scan(row pgx.Row) (*Conn, error) {
	var c Conn
	var env string
	var methods, limits, fees, settings, maint []byte
	if err := row.Scan(&c.ID, &c.TenantID, &env, &c.AdapterCode, &c.DisplayName, &c.Status, &methods, &c.Currencies, &limits, &fees,
		&settings, &maint, &c.RoutingOrder, &c.AllowExperimental, &c.CredentialFingerprint, &c.CredentialsStatus, &c.ConfigVersion,
		&c.DisabledAt, &c.CreatedAt, &c.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	c.Environment = sdk.Environment(env)
	for i := range c.Currencies {
		c.Currencies[i] = strings.TrimSpace(c.Currencies[i])
	}
	_ = json.Unmarshal(methods, &c.EnabledMethods)
	_ = json.Unmarshal(limits, &c.Limits)
	_ = json.Unmarshal(fees, &c.Fees)
	_ = json.Unmarshal(settings, &c.Settings)
	_ = json.Unmarshal(maint, &c.Maintenance)
	if c.Settings == nil {
		c.Settings = map[string]any{}
	}
	c.Adapter = r.adapters[c.AdapterCode]
	return &c, nil
}

// Get loads one connection of a tenant scope (cached).
func (r *Registry) Get(ctx context.Context, s db.Scope, id string) (*Conn, error) {
	r.mu.Lock()
	if e, ok := r.conns[id]; ok && r.now().Before(e.expires) && e.c.TenantID == s.TenantID && string(e.c.Environment) == s.Environment {
		r.mu.Unlock()
		return e.c, nil
	}
	r.mu.Unlock()
	var c *Conn
	err := r.lookup().TenantRead(ctx, s, func(tx db.Tx) error {
		var err error
		c, err = r.scan(tx.QueryRow(ctx, `SELECT `+connColumns+` FROM provider_connections WHERE id = $1 AND tenant_id = $2 AND environment = $3`,
			id, s.TenantID, s.Environment))
		return err
	})
	if err != nil {
		return nil, err
	}
	r.put(c)
	return c, nil
}

// GetAny loads a connection by id without knowing the tenant (inbound webhooks). The caller
// must check the result against the URL's provider code.
func (r *Registry) GetAny(ctx context.Context, id string) (*Conn, error) {
	r.mu.Lock()
	if e, ok := r.conns[id]; ok && r.now().Before(e.expires) {
		r.mu.Unlock()
		return e.c, nil
	}
	r.mu.Unlock()
	var c *Conn
	err := r.lookup().System(ctx, func(tx db.Tx) error {
		var err error
		c, err = r.scan(tx.QueryRow(ctx, `SELECT `+connColumns+` FROM provider_connections WHERE id = $1`, id))
		return err
	})
	if err != nil {
		return nil, err
	}
	r.put(c)
	return c, nil
}

func (r *Registry) lookup() *db.DB {
	if r.Lookup != nil {
		return r.Lookup
	}
	return r.DB
}

func (r *Registry) put(c *Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.conns) > 20000 {
		r.conns = map[string]connEntry{}
	}
	r.conns[c.ID] = connEntry{c: c, expires: r.now().Add(connTTL)}
}

// ListScope returns all connections of a scope (not cached; admin and routing snapshot use it).
// It filters tenant_id and environment as well as relying on row-level security (16 §16.2).
func (r *Registry) ListScope(ctx context.Context, tx db.Tx, s db.Scope) ([]*Conn, error) {
	rows, err := tx.Query(ctx, `SELECT `+connColumns+` FROM provider_connections WHERE tenant_id = $1 AND environment = $2
		ORDER BY routing_order, created_at, id`, s.TenantID, s.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Conn
	for rows.Next() {
		c, err := r.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Invalidate drops cached state for a connection and tells other replicas.
func (r *Registry) Invalidate(ctx context.Context, id string) {
	r.drop(id)
	_ = r.DB.System(ctx, func(tx db.Tx) error {
		_, err := tx.Exec(ctx, `SELECT pg_notify('paymesh_config', $1)`, "connection:"+id)
		return err
	})
}

func (r *Registry) drop(id string) {
	r.mu.Lock()
	delete(r.conns, id)
	delete(r.caps, id)
	delete(r.clients, id)
	r.mu.Unlock()
}

// Listen applies invalidations from other replicas until ctx ends.
func (r *Registry) Listen(ctx context.Context) {
	for ctx.Err() == nil {
		conn, err := r.DB.Pool.Acquire(ctx)
		if err != nil {
			wait(ctx, 5*time.Second)
			continue
		}
		if _, err := conn.Exec(ctx, `LISTEN paymesh_config`); err != nil {
			conn.Release()
			wait(ctx, 5*time.Second)
			continue
		}
		for ctx.Err() == nil {
			n, err := conn.Conn().WaitForNotification(ctx)
			if err != nil {
				break
			}
			if id, ok := strings.CutPrefix(n.Payload, "connection:"); ok {
				r.drop(id)
			}
		}
		conn.Release()
	}
}

func wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// egressHosts returns the allowlist for a connection.
func (r *Registry) egressHosts(c *Conn) []string {
	var hosts []string
	if c.Adapter != nil && c.Adapter.Manifest != nil {
		hosts = append(hosts, c.Adapter.Manifest.EgressHosts[c.Environment]...)
	}
	// Merchant-configured hosts for adapters whose endpoint is account-specific (validated by
	// the adapter's settings schema; e.g. Adyen live prefix resolves under *.adyenpayments.com).
	return append(hosts, r.ExtraEgress...)
}

func (r *Registry) client(c *Conn) *http.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cl, ok := r.clients[c.ID]; ok {
		return cl
	}
	cl := sdk.NewHTTPClient(sdk.HTTPClientOptions{AllowedHosts: r.egressHosts(c), Transport: r.Transport,
		UserAgent: "PayMesh/2.0 (+https://paymesh.example)"})
	// http.client spans (15 §15.1.3) are recorded here, in the core, around the adapter's
	// requests: adapters never import tracing.
	cl.Transport = tracing.WrapTransport(cl.Transport)
	r.clients[c.ID] = cl
	return cl
}

// SecretRef returns the vault reference of a connection's credentials.
func SecretRef(c *Conn) vault.SecretRef {
	return vault.SecretRef{Scope: c.Scope(), OwnerType: "connection", OwnerID: c.ID}
}

// SDKConn builds the adapter-facing connection.
func (r *Registry) SDKConn(c *Conn) sdk.Connection {
	return r.sdkConn(c, r.Vault.Credentials(SecretRef(c)))
}

func (r *Registry) sdkConn(c *Conn, creds sdk.CredentialAccessor) sdk.Connection {
	settings := map[string]string{}
	for k := range c.Settings {
		settings[k] = c.SettingString(k)
	}
	return sdk.Connection{
		ID: c.ID, TenantID: c.TenantID, Environment: c.Environment, Credentials: creds, Settings: settings,
		HTTPClient: r.client(c), Clock: clockFunc(r.now), NotifyURL: r.NotifyURL(c),
		Logger: r.Log.With("component", "adapter", "provider", c.AdapterCode, "connection_id", c.ID),
	}
}

// WithCredential overrides one credential (webhook verification with a previous secret).
func (r *Registry) WithCredential(c *Conn, name string, s *sdk.Secret) sdk.Connection {
	return r.sdkConn(c, overrideCreds{base: r.Vault.Credentials(SecretRef(c)), name: name, secret: s})
}

type overrideCreds struct {
	base   sdk.CredentialAccessor
	name   string
	secret *sdk.Secret
}

func (o overrideCreds) Get(ctx context.Context, name string) (*sdk.Secret, error) {
	if name == o.name {
		return sdk.NewSecret(o.secret.Bytes()), nil
	}
	return o.base.Get(ctx, name)
}

// NotifyURL is the inbound webhook URL for the connection (04 §4.11.1).
func (r *Registry) NotifyURL(c *Conn) string {
	return r.BaseURL + "/hooks/" + c.AdapterCode + "/" + c.ID
}

type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// Capabilities returns the connection's capabilities (cached per config version, 10 minutes),
// cross-checked against implemented interfaces (REQ-ADP-002).
func (r *Registry) Capabilities(ctx context.Context, c *Conn) (sdk.Capabilities, error) {
	if c.Adapter == nil {
		return sdk.Capabilities{}, fmt.Errorf("adapter %q is not available in this build", c.AdapterCode)
	}
	r.mu.Lock()
	if e, ok := r.caps[c.ID]; ok && e.version == c.ConfigVersion && r.now().Before(e.expires) {
		r.mu.Unlock()
		return e.caps, nil
	}
	r.mu.Unlock()
	caps, err := c.Adapter.Provider.Capabilities(ctx, r.SDKConn(c))
	if err != nil {
		return sdk.Capabilities{}, err
	}
	if err := sdk.CheckInterfaces(c.Adapter.Provider, caps); err != nil {
		return sdk.Capabilities{}, fmt.Errorf("adapter %s: %w", c.AdapterCode, err)
	}
	r.mu.Lock()
	r.caps[c.ID] = capsEntry{caps: caps, version: c.ConfigVersion, expires: r.now().Add(10 * time.Minute)}
	r.mu.Unlock()
	return caps, nil
}

// RoutingInfo converts connections to the routing view (capabilities resolved). Connections
// whose adapter is missing or whose capabilities fail are reported as disabled.
func (r *Registry) RoutingInfo(ctx context.Context, conns []*Conn) []routing.ConnectionInfo {
	out := make([]routing.ConnectionInfo, 0, len(conns))
	for i, c := range conns {
		ci := routing.ConnectionInfo{ID: c.ID, AdapterCode: c.AdapterCode, Environment: c.Environment, Status: c.Status,
			EnabledMethods: c.EnabledMethods, Currencies: c.Currencies, Limits: c.Limits, Fees: c.Fees,
			AllowExperimental: c.AllowExperimental, Maintenance: c.Maintenance, Order: i}
		caps, err := r.Capabilities(ctx, c)
		if err != nil {
			r.Log.Warn("connection capabilities unavailable", "connection_id", c.ID, "error", err)
			ci.Status = "disabled"
		}
		if c.Adapter != nil && c.Environment == sdk.EnvLive && !c.Adapter.LiveAllowed() {
			ci.Status = "disabled"
		}
		ci.Caps = caps
		out = append(out, ci)
	}
	return out
}

// Fingerprint returns credential_fingerprint: first 8 hex of SHA-256 of the public key ID.
func Fingerprint(publicKeyID string) string {
	if publicKeyID == "" {
		return ""
	}
	return sdk.SHA256Hex(publicKeyID)[:8]
}
