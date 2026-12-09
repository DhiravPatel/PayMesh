package api

import (
	"context"
	"crypto/subtle"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/apierr"
	"github.com/paymesh/paymesh/internal/auth"
	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/httpx"
)

// Health endpoints (15.1.3): liveness never touches dependencies; readiness runs the checks
// and reports only ok/unavailable; details (admin) names components and versions.
func (s *Server) healthRoutes(m httpx.Mux) {
	m.Handle("GET /health/live", http.HandlerFunc(s.live))
	m.Handle("GET /health/ready", http.HandlerFunc(s.ready))
	httpx.Route(m, "GET /health/details", s.healthDetails)
}

const healthCheckTimeout = 2 * time.Second

func noStoreJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, status, v)
}

func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	noStoreJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// checks returns the readiness checks: database, migrations and the configured extras.
func (s *Server) checks() map[string]func(context.Context) error {
	out := map[string]func(context.Context) error{}
	if s.cfg.DB != nil {
		out["database"] = s.cfg.DB.Ping
		out["migrations"] = func(ctx context.Context) error {
			st := s.migrationState(ctx)
			if st.err != nil {
				return st.err
			}
			// A newer schema is fine: during a rolling upgrade this replica serves until its turn.
			if st.current < st.expected {
				return apierr.New("service_unavailable", "database schema is at %s, this build expects %s", st.current, st.expected)
			}
			return nil
		}
	}
	for k, f := range s.cfg.ReadyChecks {
		if f != nil {
			out[k] = f
		}
	}
	return out
}

// runChecks runs every check concurrently with a timeout.
func (s *Server) runChecks(ctx context.Context) map[string]error {
	checks := s.checks()
	res := make(map[string]error, len(checks))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, f := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, healthCheckTimeout)
			defer cancel()
			err := safeCheck(cctx, f)
			mu.Lock()
			res[name] = err
			mu.Unlock()
		}()
	}
	wg.Wait()
	return res
}

func safeCheck(ctx context.Context, f func(context.Context) error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = apierr.New("internal_error", "check panicked")
		}
	}()
	return f(ctx)
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	for _, err := range s.runChecks(r.Context()) {
		if err != nil {
			noStoreJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
	}
	noStoreJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type migrationState struct {
	current, expected string
	err               error
	at                time.Time
}

// migCache caches the last migration check of a server.
type migCache struct {
	sync.Mutex
	st migrationState
}

// migrationState compares the newest applied migration with the newest embedded one. A
// good result is cached for 30 s (schemas do not go backwards); a database behind is re-checked
// on every call so readiness recovers as soon as migrations ran.
func (s *Server) migrationState(ctx context.Context) migrationState {
	s.mig.Lock()
	if st := s.mig.st; st.err == nil && st.current != "" && st.current >= st.expected && s.cfg.Now().Sub(st.at) < 30*time.Second {
		s.mig.Unlock()
		return st
	}
	s.mig.Unlock()
	st := migrationState{at: s.cfg.Now()}
	files, err := db.LoadMigrations(s.cfg.Migrations)
	if err != nil {
		st.err = err
		return st
	}
	if len(files) > 0 {
		st.expected = files[len(files)-1].Version
	}
	// Read-only query (db.MigrationStatus may try to create schema_migrations, which the
	// application role is not allowed to do).
	st.err = s.cfg.DB.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(max(version), '') FROM schema_migrations`).Scan(&st.current)
	})
	s.mig.Lock()
	s.mig.st = st
	s.mig.Unlock()
	return st
}

// canReadHealthDetails is the default /health/details authorization: dashboard owners and
// admins, or an unrestricted secret key.
func canReadHealthDetails(p *auth.Principal) bool {
	if p == nil {
		return false
	}
	switch p.Kind {
	case auth.KindUser:
		return p.Role == auth.RoleOwner || p.Role == auth.RoleAdmin
	case auth.KindAPIKey:
		return p.KeyKind == "secret"
	}
	return false
}

type componentStatus struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

func (s *Server) healthDetails(w http.ResponseWriter, r *http.Request) error {
	if !s.cfg.PublicHealthDetails {
		p := httpx.Principal(r)
		allow := canReadHealthDetails
		if s.cfg.AuthorizeHealthDetails != nil {
			allow = s.cfg.AuthorizeHealthDetails
		}
		if p == nil {
			return apierr.New("authentication_required", "health details require an administrator")
		}
		if !allow(p) {
			return apierr.New("permission_denied", "health details require an administrator")
		}
	}
	ctx := r.Context()
	results := s.runChecks(ctx)
	status := "ok"
	components := map[string]componentStatus{}
	names := make([]string, 0, len(results))
	for n := range results {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		err := results[n]
		if err == nil {
			components[n] = componentStatus{Status: "ok"}
			continue
		}
		msg := err.Error()
		if ae, ok := apierr.As(err); ok {
			msg = ae.Message
		}
		components[n] = componentStatus{Status: "unavailable", Message: truncate(msg, 300)}
		if n == "database" || n == "migrations" {
			status = "unavailable"
		} else if status == "ok" {
			status = "degraded"
		}
	}
	out := map[string]any{"status": status, "version": s.cfg.Version, "mode": s.cfg.Mode, "components": components}
	if s.cfg.DB != nil {
		st := s.migrationState(ctx)
		out["migrations"] = map[string]string{"current": st.current, "expected": st.expected}
	}
	for k, f := range s.cfg.HealthDetails {
		if f == nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, healthCheckTimeout)
		v, err := f(cctx)
		cancel()
		if err != nil {
			components[k] = componentStatus{Status: "unavailable", Message: truncate(err.Error(), 300)}
			if out["status"] == "ok" {
				out["status"] = "degraded"
			}
			continue
		}
		out[k] = v
	}
	noStoreJSON(w, http.StatusOK, out)
	return nil
}

// serveMetrics exposes the Prometheus registry. With MetricsToken set, the scrape must send
// "Authorization: Bearer <token>" (compared in constant time).
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if s.cfg.MetricsToken != "" {
		got := bearer(r)
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.MetricsToken)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			httpx.Error(w, r, apierr.New("authentication_required", "metrics require the configured bearer token"))
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	s.cfg.Metrics.Handler().ServeHTTP(w, r)
}
