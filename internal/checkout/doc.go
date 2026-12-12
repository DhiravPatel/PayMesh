// Package checkout implements checkout sessions, the hosted checkout and payment pages,
// payment links and payment-method eligibility (spec 13 §13.4, 10 §10.9, 14.4,
// IMPLEMENTATION_NOTES §6, §8, §9).
//
// # Wiring
//
//	svc, err := checkout.New(checkout.Config{DB: database, Engine: engine})
//	engine.SessionHook = svc.Hook() // completes sessions when their payment succeeds
//	svc.Routes(mux)                 // API routes, browser API and hosted pages
//	svc.Register(runner)            // checkout.sessions_expire (every 30 s) and checkout.link_reminders (every minute) crons
//
// Registry, Health, Tenants, Vault and BaseURL default to the engine's.
//
// # Authentication
//
// Merchant API (secret/restricted API key or dashboard session; normal API middleware):
//
//	POST /v1/checkout/sessions                  payments:write or checkout:write
//	GET  /v1/checkout/sessions/{id}             payments:read or checkout:write
//	POST /v1/checkout/sessions/{id}/expire      payments:write or checkout:write
//	POST /v1/payment_links                      payments:write or payment_links:write
//	GET  /v1/payment_links[/{id}]               payments:read or payment_links:read
//	PATCH /v1/payment_links/{id}                payments:write or payment_links:write
//	POST /v1/payment_links/{id}/deactivate      payments:write or payment_links:write
//	POST /v1/payment_links/{id}/activate        payments:write or payment_links:write
//	POST /v1/payment_links/{id}/send            payments:write or payment_links:write
//	POST /v1/payment_pages                      payments:write or payment_links:write; also PATCH, /activate, /deactivate
//	GET  /v1/payment_pages[/{id}]               payments:read or payment_links:read
//	GET  /v1/payment_page_orders[/{id}]         payments:read or payment_links:read
//	GET  /v1/payment_methods                    payments:read, checkout:write, or a publishable key
//
// Browser API (IsPublicAPIPath reports these paths):
//
//	GET  /v1/checkout/sessions/{id}/public
//	POST /v1/checkout/sessions/{id}/pay         (Idempotency-Key required)
//	POST /v1/checkout/sessions/{id}/otp         (422 capability_not_supported in this release)
//	OPTIONS on the three paths                  (CORS preflight)
//
// These authenticate with the session's client secret (PayMesh-Client-Secret header, or the
// client_secret query parameter), optionally alongside a publishable key in Authorization.
// The API middleware should call Service.AuthenticateClientSecret(ctx, r.PathValue("id"),
// secret) and put the returned checkout principal (auth.KindCheckout) in the context, check that
// a publishable key, when sent, belongs to the same tenant and environment, let OPTIONS through
// unauthenticated, and add CORS headers (SetCORSHeaders) to its own error responses. The
// handlers verify the secret themselves when no checkout principal is present, so they are safe
// even if the middleware passes the paths through unauthenticated.
//
// Hosted pages carry their own capability and need no API authentication:
//
//	GET  /checkout/{cs_id}[?client_secret=]      session page (method choice, next step, result)
//	POST /checkout/{cs_id}/pay                   method form (client_secret in the form body)
//	GET  /checkout/pay/{payment_id}[?token=]     payment page (engine page token)
//	GET  /checkout/pay/{payment_id}/status       status JSON polled by the payment page (token in PayMesh-Client-Secret)
//	GET  /checkout/return/{attempt_id}/done      provider return → 303 (engine.Return)
//	POST /checkout/return/{attempt_id}/done      the same; the posted body is not read
//	GET  /checkout/return/{attempt_id}           the same, for payments of older versions
//	GET  /checkout/{cs_id}/provider/open         the provider's browser SDK (also under pay/ and mandate/, provider.go)
//	GET  /checkout/receipt/{payment_id}[?token=] receipt of a paid payment (receipt.go)
//	GET  /checkout/invoice/{invoice_id}[?token=] invoice or credit note; POST: details for a draft (invoice.go)
//	GET  /checkout/subscription/{sub_id}[?token=] the customer's subscription, with /cancel and /keep (subscription.go)
//	GET  /checkout/mandate/{mandate_id}[?token=] approval of recurring payments, with /start, /status and /done (mandate.go)
//	GET  /checkout/assets/{file}                 embedded CSS/JS
//	GET  /pay/{token}                            payment link landing (410 when closed)
//	POST /pay/{token}                            opens a session for the link → 303
//	GET  /page/{slug}                            a payment page (410 when closed or sold out)
//	POST /page/{slug}                            saves an order and opens its session → 303
//
// A link with the secret in its query moves it to a cookie and redirects to the clean URL, so it
// does not stay in the address bar or the history; browsers without cookies keep the old URL
// (access.go). The cookie opens the page but never authorises a payment.
//
// # Sessions and payments
//
// A session has at most one active payment. Pay creates the payment unconfirmed, links it to
// the session, then confirms it; after a failure the customer may pay again with another
// method, which creates a new payment (the order_id reservation of the failed checkout payment
// is released first). Pay, merchant expiry and the expiry job serialise on a per-session
// advisory lock. The session completes (checkout_session.completed) when its payment succeeds
// or is authorized; the expiry job expires open sessions past expires_at
// (checkout_session.expired), cancelling an unconfirmed payment, and leaves sessions whose
// payment is in flight to the hook, which expires them if that payment then fails.
//
// A session opened from a payment link takes no new payment once the link is no longer active
// (max_uses reached, deactivated or expired); when a payment completes the link, the hook
// expires the link's other open sessions that have no payment in flight. Unpaid closed
// sessions are purged 30 days after expiry (internal/retention).
//
// The client secret is returned only by the create call (client_secret and url); only a
// SHA-256 verifier is stored.
package checkout
