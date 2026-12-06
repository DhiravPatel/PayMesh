// Package connections implements the provider-connection administration API (spec 04 §4.11.1,
// 05 §5.4–5.5, 09 §9.1.4):
//
//	GET  /v1/admin/adapters
//	POST /v1/admin/connections                 GET /v1/admin/connections
//	GET  /v1/admin/connections/{id}            PATCH /v1/admin/connections/{id}
//	POST /v1/admin/connections/{id}/validate|rotate_credentials|disable|enable
//	GET  /v1/admin/connections/{id}/health|capabilities
//	POST /v1/admin/connections/{id}/health/override
//
// Credentials are validated against the adapter manifest, checked with the adapter's
// ValidateCredentials before anything is stored, and written only to the vault (owner type
// "connection"). No response ever contains a credential value; connections show the
// credential_fingerprint (first 8 hex of SHA-256 of the manifest's fingerprint field) and the
// names of the configured credential fields.
//
// Wiring (cmd/paymesh, API process):
//
//	svc := connections.New(connections.Config{
//		DB: database, Vault: vlt, Registry: reg, Health: monitor, Log: logger,
//	})
//	svc.Routes(mux) // mux: the authenticated /v1 ServeMux (httpx.Mux)
//
// Every mutation writes an audit event in the same transaction and calls
// registry.Invalidate after commit so every replica drops its cached connection. Credential
// rotation (always) and creating a live connection require recent re-authentication for
// dashboard users (09 §9.4). The package registers no background jobs.
package connections
