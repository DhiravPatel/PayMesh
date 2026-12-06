package api

import (
	"net/http"

	"github.com/paymesh/paymesh/internal/httpx"
)

// routes registers the built-in routes. A feature whose dependency is missing from Config is
// not registered, so its paths answer resource_missing like any unknown URL.
func (s *Server) routes(m httpx.Mux) {
	if s.cfg.Payments != nil {
		s.paymentRoutes(m)
		s.refundRoutes(m)
		s.mandateRoutes(m)
	}
	if s.cfg.Customers != nil && s.cfg.DB != nil {
		s.customerRoutes(m)
	}
	if s.cfg.Users != nil {
		s.authRoutes(m)
	}
	if s.cfg.DB != nil {
		if s.cfg.Keys != nil {
			s.apiKeyRoutes(m)
		}
		s.userRoutes(m)
		s.tenantRoutes(m)
		s.auditRoutes(m)
		s.requestLogRoutes(m)
	}
	if s.cfg.Sandbox != nil && s.cfg.SandboxEnabled {
		s.sandboxRoutes(m)
	}
	s.healthRoutes(m)
	m.Handle("GET /metrics", http.HandlerFunc(s.serveMetrics))
	s.staticRoutes(m)
}
