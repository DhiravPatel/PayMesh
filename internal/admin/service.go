package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/health"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/risk"
	"github.com/paymesh/paymesh/internal/routing"
)

// Config holds the service dependencies.
type Config struct {
	DB       *db.DB
	Registry *registry.Registry
	// Health is the replica's breaker monitor. Optional: without it simulations see every
	// breaker as closed (as routing does in a process without a monitor).
	Health *health.Monitor
	// Facts answers velocity and list lookups for risk simulation (normally *risk.PGFacts).
	// Required.
	Facts risk.Facts
	// RiskProvider is the optional external risk provider. Simulations call it only when the
	// request sets "external": true, so dry runs do not feed a third party by default.
	RiskProvider risk.Provider
	// Enterprise reports whether Enterprise-only routing strategies are licensed.
	Enterprise func() bool
	// Now overrides the clock (tests).
	Now func() time.Time
	Log *slog.Logger
}

// Service serves the routing and risk administration API.
type Service struct {
	db         *db.DB
	reg        *registry.Registry
	mon        *health.Monitor
	facts      risk.Facts
	provider   risk.Provider
	enterprise func() bool
	nowFn      func() time.Time
	log        *slog.Logger
}

// New creates the service. DB, Registry and Facts are required.
func New(cfg Config) *Service {
	if cfg.DB == nil || cfg.Registry == nil || cfg.Facts == nil {
		panic("admin: DB, Registry and Facts are required")
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Service{db: cfg.DB, reg: cfg.Registry, mon: cfg.Health, facts: cfg.Facts, provider: cfg.RiskProvider,
		enterprise: cfg.Enterprise, nowFn: cfg.Now, log: log}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) isEnterprise() bool { return s.enterprise != nil && s.enterprise() }

// Routes registers the handlers.
func (s *Service) Routes(m httpx.Mux) {
	httpx.Route(m, "POST /v1/admin/routing_policies", s.createPolicy)
	httpx.Route(m, "GET /v1/admin/routing_policies", s.listPolicies)
	httpx.Route(m, "GET /v1/admin/routing_policies/{id}", s.getPolicy)
	httpx.Route(m, "PUT /v1/admin/routing_policies/{id}", s.updatePolicy)
	httpx.Route(m, "POST /v1/admin/routing_policies/{id}/validate", s.validatePolicy)
	httpx.Route(m, "POST /v1/admin/routing_policies/{id}/activate", s.activatePolicy)
	httpx.Route(m, "POST /v1/admin/routing_policies/{id}/rollback", s.rollbackPolicy)
	httpx.Route(m, "GET /v1/admin/routing_policies/{id}/versions", s.policyVersions)

	httpx.Route(m, "POST /v1/admin/routing/simulate", s.simulateRouting)
	httpx.Route(m, "GET /v1/admin/routing/decisions", s.listDecisions)
	httpx.Route(m, "GET /v1/admin/routing/decisions/{id}", s.getDecision)
	httpx.Route(m, "POST /v1/admin/routing/decisions/{id}/replay", s.replayDecision)

	httpx.Route(m, "GET /v1/admin/risk_rules", s.getRiskRules)
	httpx.Route(m, "PUT /v1/admin/risk_rules", s.putRiskRules)
	httpx.Route(m, "POST /v1/admin/risk/simulate", s.simulateRisk)

	httpx.Route(m, "GET /v1/admin/blocklists/{list}/entries", s.listEntries)
	httpx.Route(m, "POST /v1/admin/blocklists/{list}/entries", s.addEntry)
	httpx.Route(m, "DELETE /v1/admin/blocklists/{list}/entries/{entry_id}", s.deleteEntry)
}

// auditEvent builds an audit entry for the request's principal.
func auditEvent(r *http.Request, action, objectType, objectID string, details map[string]any) audit.Event {
	p := httpx.Principal(r)
	e := audit.Event{TenantID: p.TenantID, Environment: p.Environment, ActorType: p.ActorType(), ActorID: p.ActorID(),
		Action: action, ObjectType: objectType, ObjectID: objectID, Details: details,
		RequestID: httpx.RequestID(r.Context())}
	if ip := httpx.ClientIP(r); ip.IsValid() {
		e.IP = ip.String()
	}
	return e
}

// requireLiveReauth enforces recent re-authentication for changes that alter live money
// movement (09 §9.4). API keys are exempt (httpx.RequireReauth only checks sessions).
func (s *Service) requireLiveReauth(r *http.Request) error {
	if httpx.Scope(r).Environment == "live" {
		return httpx.RequireReauth(r, s.now())
	}
	return nil
}

// issuesError renders validation issues as one error carrying every issue in details.issues.
func issuesError(code string, issues []routing.Issue) error {
	if len(issues) == 0 {
		return nil
	}
	e := apierr.Param(code, issues[0].Path, "%s", issues[0].Message)
	if len(issues) > 1 {
		e.Message = fmt.Sprintf("%s (and %d more issue(s))", issues[0].Message, len(issues)-1)
	}
	return e.WithDetails(map[string]any{"issues": issues})
}

// ValidationResult is the body of a validate call.
type ValidationResult struct {
	Valid  bool            `json:"valid"`
	Issues []routing.Issue `json:"issues"`
}

// validationInput gives policy validation the connections of the transaction's scope.
func (s *Service) validationInput(ctx context.Context, tx db.Tx, sc db.Scope) (routing.ValidationInput, error) {
	conns, err := s.reg.ListScope(ctx, tx, sc)
	if err != nil {
		return routing.ValidationInput{}, err
	}
	return routing.ValidationInput{Connections: s.reg.RoutingInfo(ctx, conns), Enterprise: s.isEnterprise()}, nil
}

// isNull reports whether a raw JSON value is absent or null.
func isNull(b json.RawMessage) bool {
	return len(b) == 0 || string(b) == "null"
}

// writeAudit records an audit event in the caller's transaction.
func writeAudit(ctx context.Context, tx db.Tx, e audit.Event) error {
	_, err := audit.Write(ctx, tx, e)
	return err
}
