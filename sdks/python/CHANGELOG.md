# Changelog

All notable changes to the `paymesh` Python SDK. The SDK follows semantic versioning,
independently of the PayMesh API version.

## 0.1.0 — 2026-12-04

Initial release. Pins `PayMesh-Version: 2026-12-01`.

### Added

- `paymesh.Client` (sync) and `paymesh.AsyncClient` (async) on `httpx`, Python 3.9+.
- Resources: payments, checkout sessions, refunds, customers (+ saved payment methods), payment
  links, mandates (+ executions), disputes, events, and the `admin` namespace (adapters,
  connections, routing policies + simulation, routing decisions, webhook endpoints + deliveries,
  event redelivery, API keys, reconciliation, analytics).
- Typed response models (dict subclasses with attribute access, tolerant of unknown fields and
  enum values) and typed keyword arguments (`TypedDict` + `Unpack`); ships `py.typed`.
- Automatic UUID v4 `Idempotency-Key` on every mutating call, reused across retries.
- Network retries (max 2) on connection errors, `409 idempotency_request_in_progress`, `429` and
  `5xx` with exponential backoff, full jitter and `Retry-After` support.
- Default timeouts: 10 s for reads, 30 s for mutating calls; configurable per client and per call.
- Per-call request options: `idempotency_key`, `paymesh_version`, `timeout`, `tenant`,
  `extra_headers`, `max_retries`.
- Typed errors: `InvalidRequestError`, `IdempotencyError`, `AuthenticationError`,
  `PermissionError`, `RateLimitError`, `PaymentError`, `APIError`, `ConnectionError`,
  `SignatureVerificationError`.
- Cursor pagination with `Page.auto_paging_iter()` (sync and async).
- `paymesh.Webhook.construct_event` / `verify_signature` / `generate_signature` /
  `generate_test_headers` (multiple `v1=` signatures during secret rotation, 300 s tolerance).
