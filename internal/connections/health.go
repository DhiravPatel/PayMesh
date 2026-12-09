package connections

import (
	"context"
	"net/http"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/audit"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
	"github.com/paymesh/paymesh/internal/ids"
	"github.com/paymesh/paymesh/internal/registry"
	"github.com/paymesh/paymesh/internal/routing"
	"github.com/paymesh/paymesh/internal/stamp"
)

// HealthObject is the connection health shape (IMPLEMENTATION_NOTES §6). It reflects this
// replica's breakers merged with the shared snapshot (06 §6.7).
type HealthObject struct {
	Object       string         `json:"object"`
	ConnectionID string         `json:"connection_id"`
	Methods      []HealthMethod `json:"methods"`
}

// HealthMethod is the breaker of one (connection, method).
type HealthMethod struct {
	Method    sdk.MethodType `json:"method"`
	State     string         `json:"state"`
	Override  string         `json:"override,omitempty"`
	OpenedAt  *stamp.Time    `json:"opened_at,omitempty"`
	OpenUntil *stamp.Time    `json:"open_until,omitempty"`
	Window    HealthWindow   `json:"window"`
	UpdatedAt stamp.Time     `json:"updated_at"`
}

// HealthWindow holds the rolling-window statistics.
type HealthWindow struct {
	Requests         int     `json:"requests"`
	ProviderFailures int     `json:"provider_failures"`
	FailureRatio     float64 `json:"failure_ratio"`
	P95Ms            float64 `json:"p95_ms"`
}

// healthOf renders the breakers of c: every enabled method appears (a method without traffic
// has a closed breaker), plus any method with breaker state.
func (s *Service) healthOf(c *registry.Conn) HealthObject {
	out := HealthObject{Object: "connection_health", ConnectionID: c.ID, Methods: []HealthMethod{}}
	seen := map[sdk.MethodType]bool{}
	for _, st := range s.mon.For(c.ID) {
		seen[st.Method] = true
		hm := HealthMethod{Method: st.Method, State: st.State, Override: st.Override, OpenUntil: stamp.Ptr(utc(st.OpenUntil)),
			Window:    HealthWindow{Requests: st.WindowRequests, ProviderFailures: st.WindowFailures, P95Ms: st.LatencyP95Ms},
			UpdatedAt: stamp.At(st.Since.UTC())}
		if st.WindowRequests > 0 {
			hm.Window.FailureRatio = float64(st.WindowFailures) / float64(st.WindowRequests)
		}
		if n := len(st.Transitions); n > 0 && st.Transitions[n-1].At.After(hm.UpdatedAt.Time) {
			hm.UpdatedAt = stamp.At(st.Transitions[n-1].At.UTC())
		}
		switch st.State {
		case routing.HealthOpen, routing.HealthHalfOpen, routing.HealthForcedOpen:
			t := st.Since.UTC()
			hm.OpenedAt = stamp.Ptr(&t)
		}
		out.Methods = append(out.Methods, hm)
	}
	for _, m := range sortedKeys(c.EnabledMethods) {
		if !seen[m] {
			out.Methods = append(out.Methods, HealthMethod{Method: m, State: routing.HealthClosed, UpdatedAt: stamp.At(c.UpdatedAt.UTC())})
		}
	}
	return out
}

func (s *Service) health(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsRead); err != nil {
		return err
	}
	if s.mon == nil {
		return apierr.New("service_unavailable", "health monitoring is not available on this server")
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	c, err := s.load(r.Context(), httpx.Scope(r), id)
	if err != nil {
		return err
	}
	httpx.OK(w, s.healthOf(c))
	return nil
}

type overrideRequest struct {
	Method string `json:"method"`
	State  string `json:"state"`  // forced_open | forced_closed | auto
	Reason string `json:"reason"` // kept in the audit log
}

// overrideHealth forces a breaker open or closed, or returns it to automatic operation (06
// §6.7 "audited override"). The override applies to this replica at once and is written to
// connection_health, the shared snapshot other replicas adopt (health.Monitor.Merge).
func (s *Service) overrideHealth(w http.ResponseWriter, r *http.Request) error {
	if err := httpx.Require(r, auth.ScopeConnectionsWrite); err != nil {
		return err
	}
	if s.mon == nil {
		return apierr.New("service_unavailable", "health monitoring is not available on this server")
	}
	id, err := httpx.IDParam(r, "id", ids.Connection)
	if err != nil {
		return err
	}
	var req overrideRequest
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	method := sdk.MethodType(req.Method)
	if !method.Valid() {
		return apierr.Invalid("method", "method must be a payment method type")
	}
	override := ""
	switch req.State {
	case routing.HealthForcedOpen, routing.HealthForcedClosed:
		override = req.State
	case "auto":
	default:
		return apierr.Invalid("state", "state must be forced_open, forced_closed or auto")
	}
	if utf8.RuneCountInString(req.Reason) > 500 {
		return apierr.Invalid("reason", "reason is limited to 500 characters")
	}
	ctx, sc := r.Context(), httpx.Scope(r)
	c, err := s.load(ctx, sc, id)
	if err != nil {
		return err
	}
	prev := ""
	for _, st := range s.mon.For(id) {
		if st.Method == method {
			prev = st.Override
		}
	}
	err = s.db.Tenant(ctx, sc, func(tx db.Tx) error {
		if err := lock(ctx, tx, sc, id); err != nil {
			return err
		}
		if err := persistOverride(ctx, tx, sc, id, method, override); err != nil {
			return err
		}
		from, to := prev, override
		if from == "" {
			from = "auto"
		}
		if to == "" {
			to = "auto"
		}
		details := map[string]any{"method": string(method), "from": from, "to": to}
		if req.Reason != "" {
			details["reason"] = req.Reason
		}
		_, err := audit.Write(ctx, tx, auditEvent(r, "connection.health_overridden", id, details))
		return err
	})
	if err != nil {
		return err
	}
	// Applied after commit: an override that failed to persist must not linger locally.
	s.mon.Override(id, method, override)
	httpx.OK(w, s.healthOf(c))
	return nil
}

// persistOverride writes the override into the shared breaker snapshot. Rows written by the
// snapshot writer keep their window statistics; a new row starts with an empty window.
func persistOverride(ctx context.Context, tx db.Tx, sc db.Scope, connID string, m sdk.MethodType, override string) error {
	state := override
	if state == "" {
		state = routing.HealthClosed
	}
	_, err := tx.Exec(ctx, `INSERT INTO connection_health (connection_id, tenant_id, environment, method, breaker_state, override, opened_at, window_stats, updated_at)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),CASE WHEN $6 = 'forced_open' THEN now() END,'{}'::jsonb, now())
		ON CONFLICT (connection_id, method) DO UPDATE SET override = NULLIF($6,''),
			breaker_state = CASE WHEN $6 <> '' THEN $5
				WHEN connection_health.breaker_state IN ('forced_open','forced_closed') THEN 'closed'
				ELSE connection_health.breaker_state END,
			opened_at = coalesce(EXCLUDED.opened_at, connection_health.opened_at),
			updated_at = now()`,
		connID, sc.TenantID, sc.Environment, string(m), state, override)
	return err
}
