package connections

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/vault"
)

// Config holds the service dependencies.
type Config struct {
	DB       *db.DB
	Vault    *vault.Vault
	Registry *registry.Registry
	// Health is the replica's breaker monitor (health endpoints, overrides). Required for
	// /health and /health/override; those answer 503 service_unavailable without it.
	Health *health.Monitor
	// Plugins reports the out-of-process adapters by code (nil without plugins).
	Plugins func() map[string]PluginState
	// Now overrides the clock (tests).
	Now func() time.Time
	Log *slog.Logger
}

// Service serves the connection administration API.
type Service struct {
	db    *db.DB
	vault *vault.Vault
	reg   *registry.Registry
	mon   *health.Monitor
	plugs func() map[string]PluginState
	nowFn func() time.Time
	log   *slog.Logger
}

// New creates the service.
func New(cfg Config) *Service {
	if cfg.DB == nil || cfg.Vault == nil || cfg.Registry == nil {
		panic("connections: DB, Vault and Registry are required")
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Service{db: cfg.DB, vault: cfg.Vault, reg: cfg.Registry, mon: cfg.Health, plugs: cfg.Plugins, nowFn: cfg.Now, log: log}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Routes registers the handlers.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "GET /v1/admin/adapters", s.listAdapters)
	httpx.Route(m, "POST /v1/admin/connections", s.create)
	httpx.Route(m, "GET /v1/admin/connections", s.list)
	httpx.Route(m, "GET /v1/admin/connections/{id}", s.get)
	httpx.Route(m, "PATCH /v1/admin/connections/{id}", s.update)
	httpx.Route(m, "POST /v1/admin/connections/{id}/validate", s.validate)
	httpx.Route(m, "POST /v1/admin/connections/{id}/rotate_credentials", s.rotate)
	httpx.Route(m, "POST /v1/admin/connections/{id}/disable", s.disable)
	httpx.Route(m, "POST /v1/admin/connections/{id}/enable", s.enable)
	httpx.Route(m, "GET /v1/admin/connections/{id}/health", s.health)
	httpx.Route(m, "POST /v1/admin/connections/{id}/health/override", s.overrideHealth)
	httpx.Route(m, "GET /v1/admin/connections/{id}/capabilities", s.capabilities)
	httpx.Route(m, "GET /v1/admin/connections/{id}/verification", s.getVerification)
}

// auditEvent builds an audit entry for the request's principal.
func auditEvent(r *http.Request, action, objectID string, details map[string]any) audit.Event {
	p := httpx.Principal(r)
	e := audit.Event{TenantID: p.TenantID, Environment: p.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: action, ObjectType: "provider_connection", ObjectID: objectID, Details: details,
		RequestID: httpx.RequestID(r.Context())}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	return e
}

// load reads a connection of the caller's scope, bypassing the registry cache so that admin
// reads always reflect the committed row.
func (s *Service) load(ctx context.Context, sc db.Scope, id string) (*registry.Conn, error) {
	var c *registry.Conn
	err := s.db.TenantRead(ctx, sc, func(tx db.Tx) error {
		var err error
		c, err = s.loadTx(ctx, tx, sc, id)
		return err
	})
	return c, err
}

func (s *Service) loadTx(ctx context.Context, tx db.Tx, sc db.Scope, id string) (*registry.Conn, error) {
	list, err := s.reg.ListScope(ctx, tx, sc)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		if c.ID == id {
			return c, nil
		}
	}
	return nil, apierr.Missing("connection", id)
}

// lock takes the row lock of a connection in a write transaction.
func lock(ctx context.Context, tx db.Tx, sc db.Scope, id string) error {
	var x int
	err := tx.QueryRow(ctx, `SELECT 1 FROM provider_connections WHERE id=$1 AND tenant_id=$2 AND environment=$3 FOR UPDATE`,
		id, sc.TenantID, sc.Environment).Scan(&x)
	if errors.Is(db.NotFound(err), db.ErrNotFound) {
		return apierr.Missing("connection", id)
	}
	return err
}

// invalid renders validation issues as one invalid_request error carrying all issues.
func invalid(issues []issue) error {
	if len(issues) == 0 {
		return nil
	}
	e := apierr.Invalid(issues[0].Path, "%s", issues[0].Message)
	if len(issues) > 1 {
		e.Message = fmt.Sprintf("%s (and %d more issue(s))", issues[0].Message, len(issues)-1)
	}
	return e.WithDetails(map[string]any{"issues": issues})
}

// mergedCreds overlays new credential values on the stored ones (rotation validation before
// anything is written).
type mergedCreds struct {
	over sdk.StaticCredentials
	base sdk.CredentialAccessor
}

func (m mergedCreds) Get(ctx context.Context, name string) (*sdk.Secret, error) {
	if _, ok := m.over[name]; ok {
		return m.over.Get(ctx, name)
	}
	if m.base == nil {
		return nil, fmt.Errorf("credential %q not configured", name)
	}
	return m.base.Get(ctx, name)
}
