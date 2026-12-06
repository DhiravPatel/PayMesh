// Package admin serves routing and risk administration (spec 04 §4.11.2–4.11.3, 06 §6.3,
// §6.10, §6.11):
//
//	POST /v1/admin/routing_policies                  GET /v1/admin/routing_policies
//	GET|PUT /v1/admin/routing_policies/{id}
//	POST /v1/admin/routing_policies/{id}/validate    POST .../{id}/activate
//	POST /v1/admin/routing_policies/{id}/rollback    GET  .../{id}/versions
//	POST /v1/admin/routing/simulate
//	GET  /v1/admin/routing/decisions?payment_id=     GET /v1/admin/routing/decisions/{id}
//	POST /v1/admin/routing/decisions/{id}/replay
//	GET|PUT /v1/admin/risk_rules                     POST /v1/admin/risk/simulate
//	GET|POST /v1/admin/blocklists/{list}/entries     DELETE .../entries/{entry_id}
//
// Storage and evaluation live in the shared packages (policies, routing, risk); this package
// is the HTTP surface: scopes (routing:*, risk:*), re-authentication for live changes that
// alter money movement (policy activate/rollback, risk rules), audit events in the same
// transaction as each change, and the dry-run tools. Simulation and replay never write: no
// decision record, counter, sticky route, velocity event or half-open admission slot.
//
// Wiring (API process, authenticated /v1 mux):
//
//	svc := admin.New(admin.Config{
//		DB: database, Registry: reg, Health: monitor,
//		Facts:        &risk.PGFacts{DB: database, Pepper: pepper}, // the engine's facts
//		RiskProvider: externalRisk,                                // optional
//		Enterprise:   license.Enterprise,                          // optional
//		Log:          logger,
//	})
//	svc.Routes(mux)
//
// There are no jobs.
package admin
