# Changelog

All notable changes to `@paymesh/node` are documented here. The SDK follows semver independently of
the PayMesh API version.

## 0.1.0 (2026-12-04)

Initial release.

- `PayMesh` client (default export) for Node 20+, Bun and Deno; fetch-based, zero runtime dependencies,
  ESM + CommonJS builds with type declarations.
- Default `PayMesh-Version: 2026-12-01`, overridable per client (`apiVersion`) and per request.
- Resources: payments, checkout sessions, refunds, customers (+ saved payment methods), payment links,
  mandates, disputes, events, and the `admin` namespace (adapters, connections, routing policies and
  simulation, routing decisions, webhook endpoints, event redelivery, API keys, reconciliation, analytics).
- Automatic UUID v4 `Idempotency-Key` on every mutating call, reused across SDK retries.
- Retries (max 2) on connection errors/timeouts, `409 idempotency_request_in_progress`, `429` and `5xx`,
  with exponential backoff, full jitter and `Retry-After` support.
- Timeouts: 10 s reads, 30 s writes (configurable).
- Typed errors: `InvalidRequestError`, `AuthenticationError`, `PermissionError`, `RateLimitError`,
  `IdempotencyError`, `PaymentError`, `APIError`, `ConnectionError`, `SignatureVerificationError`.
- Auto-paging lists (`for await`), `Page.nextPage()`, `PagePromise.toArray()`.
- Webhook helpers: `constructEvent`, `verifySignature`, `generateSignature`, `generateTestHeaders`.
- Request options: `idempotencyKey`, `apiVersion`, `timeout`, `tenant` (`PayMesh-Tenant`), `headers`,
  `maxRetries`, `signal`.
