# PayMesh implementation notes

These notes pin down implementation details that the specification
(`docs/PayMesh_Specification.md`, chapters 00–17) leaves open. Where this file and the
specification disagree, the specification wins for behaviour; this file wins for concrete
names, routes and headers not defined in the specification.

## 1. Repository layout and ownership

| Path | Contents |
|---|---|
| `go.mod` | Module `github.com/paymesh/paymesh`, Go ≥ 1.25 |
| `cmd/paymesh/` | Single binary: `serve api|worker|all`, `migrate`, CLI commands (13 §13.5) |
| `adapters/sdk/` | Adapter contract 2.2 (package `adaptersdk`; 2.1 adds `CreatePaymentRequest.RequestThreeDS`, 2.2 saved methods with a provider-side customer record and addresses; the core loads same-major adapters whose minor is ≤ its own), money table, HTTP transport with reach tracking, manifest, redaction |
| `adapters/sdk/testkit/` | Fake provider server, fault transports, offline conformance checks |
| `adapters/<provider>/` | One package per provider. Only stdlib + `adapters/sdk` (+ `gopkg.in/yaml.v3` via the SDK) |
| `adapters/all/` | Registration of built-in adapters (`all.Register` from `init`) |
| `internal/...` | Core modules (02 §2.9). Never imported by adapters or SDKs |
| `migrations/` | Forward-only SQL migrations, embedded in the binary |
| `api/openapi.yaml` | OpenAPI 3.1 contract |
| `web/dashboard/` | React + TypeScript + Vite dashboard, built to `web/dashboard/dist` and embedded |
| `web/checkout/` | checkout.js (TypeScript, no framework), built to `web/checkout/dist/checkout.js` and embedded |
| `sdks/<lang>/` | Server SDKs: `node`, `go`, `python`, `php`, `java` |
| `ee/` | Enterprise code (separate licence). Built only with `-tags enterprise` |
| `deploy/` | Docker, Compose, Helm, systemd, Caddy/Nginx |
| `test/` | Scenarios, load tests, fixtures |

## 2. HTTP surface

Base URL `http(s)://<host>`. All JSON is `snake_case`. All list endpoints return
`{"object":"list","data":[...],"has_more":bool,"next_cursor":string|null}` and accept
`limit` (1–100, default 20) and `starting_after=<id>`.

### 2.1 Authentication

| Caller | How |
|---|---|
| Server (secret/restricted key) | `Authorization: Bearer sk_test_...` / `rk_test_...` |
| Browser checkout | `PayMesh-Client-Secret: cs_..._secret_...` header (or `client_secret` query param); optional `Authorization: Bearer pk_test_...` |
| Dashboard | Cookie `__Host-paymesh_session` over HTTPS (`paymesh_session` over plain HTTP; HttpOnly, SameSite=Lax, Path=/) + header `X-CSRF-Token: <csrf_token>` on every non-GET request. Sessions end after 30 min idle or 12 h (`PAYMESH_SESSION_IDLE_TIMEOUT`, `PAYMESH_SESSION_MAX_AGE`) |

Dashboard requests choose context with:

- `PayMesh-Tenant: ten_...` — one of the user's memberships (default: first membership).
- `PayMesh-Environment: test|live` — default `test`.

Dashboard auth endpoints (no API key):

| Method | Path | Body | Response |
|---|---|---|---|
| POST | `/v1/auth/login` | `{email, password, totp_code?}` | `200 {user:{id,email,mfa_enabled}, memberships:[{tenant_id,tenant_name,role}], csrf_token}` + session cookie. `401 authentication_failed`; `401 mfa_required` when TOTP is enabled and missing |
| POST | `/v1/auth/logout` | — | `204` |
| GET | `/v1/auth/session` | — | same as login, or `401` |
| POST | `/v1/auth/reauth` | `{password, totp_code?}` | `200 {reauthenticated_at}` |
| POST | `/v1/auth/password` | `{current_password, new_password}` | `204` |
| POST | `/v1/auth/mfa/setup` | — | `200 {secret, otpauth_url}` |
| POST | `/v1/auth/mfa/enable` | `{totp_code}` | `204` |
| POST | `/v1/auth/invitations/accept` | `{token, password, totp_code?}` | `200` like login. `totp_code` is needed when the invitation joins an existing account with MFA |
| GET | `/v1/auth/sessions` | — | `200 {data:[{id, current, created_at, last_seen_at, expires_at, ip, user_agent}]}` (at most 100) |
| DELETE | `/v1/auth/sessions/{id}` | — | `204`. Ending another session needs a recent re-authentication; ending the current one logs out |

Login, logout and invitation acceptance refuse cross-site requests (`Sec-Fetch-Site`
`same-site`/`cross-site`, or an `Origin` that is not this server) with `403 permission_denied`.

Sensitive dashboard actions return `403 reauthentication_required` when the last
(re)authentication is older than 10 minutes (09 §9.4). The dashboard then calls
`/v1/auth/reauth` and retries.

### 2.2 Routes

Merchant API (secret key, restricted key with scope, or dashboard session):

```
POST   /v1/payments                         GET /v1/payments            GET /v1/payments/{id}
POST   /v1/payments/{id}/confirm|capture|cancel|sync|review
POST   /v1/payments/{id}/refunds
GET    /v1/payments/{id}/timeline           (attempts, routing decisions, observations, events, deliveries)
POST   /v1/checkout/sessions                GET /v1/checkout/sessions/{id}
POST   /v1/checkout/sessions/{id}/expire
GET    /v1/checkout/sessions/{id}/public    (client secret)
POST   /v1/checkout/sessions/{id}/pay       (client secret; Idempotency-Key required) body {payment_method}
POST   /v1/refunds   GET /v1/refunds   GET /v1/refunds/{id}   POST /v1/refunds/{id}/sync|cancel
POST   /v1/customers GET /v1/customers GET|PATCH|DELETE /v1/customers/{id}
GET    /v1/customers/{id}/payment_methods   DELETE /v1/customers/{id}/payment_methods/{pmt_id}
POST   /v1/payment_links  GET /v1/payment_links  GET /v1/payment_links/{id}  POST /v1/payment_links/{id}/deactivate
POST   /v1/mandates  GET /v1/mandates  GET /v1/mandates/{id}
POST   /v1/mandates/{id}/executions|pause|resume|revoke
GET    /v1/disputes  GET /v1/disputes/{id}  POST /v1/disputes/{id}/evidence|accept
GET    /v1/events    GET /v1/events/{id}   GET /v1/events/stream (Server-Sent Events, used by `paymesh listen`)
GET    /v1/payment_methods?currency=&amount=&type=
```

Administration API (`/v1/admin`, scopes per 04 §4.1.2 or dashboard role per 09 §9.4):

```
GET    /v1/admin/adapters                   (manifests: credentials fields, settings schema, maturity)
POST   /v1/admin/connections   GET /v1/admin/connections   GET|PATCH /v1/admin/connections/{id}
POST   /v1/admin/connections/{id}/validate|rotate_credentials|disable|enable
GET    /v1/admin/connections/{id}/health|capabilities
POST   /v1/admin/connections/{id}/health/override   {method, state: forced_open|forced_closed|auto}
POST   /v1/admin/routing_policies  GET /v1/admin/routing_policies  GET|PUT /v1/admin/routing_policies/{id}
POST   /v1/admin/routing_policies/{id}/validate|activate|rollback
GET    /v1/admin/routing_policies/{id}/versions
POST   /v1/admin/routing/simulate
GET    /v1/admin/routing/decisions?payment_id=    GET /v1/admin/routing/decisions/{id}
POST   /v1/admin/routing/decisions/{id}/replay
GET|PUT /v1/admin/risk_rules     POST /v1/admin/risk/simulate
GET|POST /v1/admin/blocklists/{list}/entries   DELETE /v1/admin/blocklists/{list}/entries/{entry_id}
POST   /v1/admin/webhook_endpoints  GET /v1/admin/webhook_endpoints  GET|PATCH|DELETE /v1/admin/webhook_endpoints/{id}
POST   /v1/admin/webhook_endpoints/{id}/rotate_secret|test|pause|resume
GET    /v1/admin/webhook_endpoints/{id}/deliveries
POST   /v1/admin/events/{id}/redeliver   {endpoint_id}
POST   /v1/admin/files (multipart/form-data: file, purpose)
POST   /v1/admin/reconciliation/runs  GET /v1/admin/reconciliation/runs  GET /v1/admin/reconciliation/runs/{id}
GET    /v1/admin/reconciliation/runs/{id}/items?outcome=
POST   /v1/admin/reconciliation/items/{id}/resolve   {resolution, note}
GET    /v1/admin/reconciliation/fee_audit?connection_id=&from=&to=
GET    /v1/admin/analytics/overview   GET /v1/admin/analytics/summary   GET /v1/admin/analytics/timeseries
POST   /v1/admin/api_keys  GET /v1/admin/api_keys  POST /v1/admin/api_keys/{id}/roll  DELETE /v1/admin/api_keys/{id}
GET    /v1/admin/users  POST /v1/admin/users  PATCH|DELETE /v1/admin/users/{id}
GET|PATCH /v1/admin/tenant      POST /v1/admin/tenants   GET /v1/admin/tenants
GET    /v1/admin/audit_events   POST /v1/admin/audit/verify
POST   /v1/admin/exports  GET /v1/admin/exports  GET /v1/admin/exports/{id}  GET /v1/admin/exports/{id}/download
GET    /v1/admin/request_logs
GET    /v1/admin/sandbox/clock  POST /v1/admin/sandbox/clock/advance {duration:"10m"}
GET    /v1/admin/license
```

Other:

```
POST   /hooks/{provider_code}/{connection_id}     inbound provider webhooks
GET    /checkout/{cs_id}?client_secret=...        hosted checkout page (entry link; continues without the secret, §10.16)
GET,POST /checkout/return/{attempt_id}/done       return landing (never authoritative, REQ-WHI-003)
GET    /checkout/v1/checkout.js                   checkout.js bundle
GET    /pay/{payment_link_id}                     payment link landing
GET    /sandbox/...                               sandbox simulator pages (test environment only)
GET    /dashboard/...                             dashboard SPA (history fallback to index.html)
GET    /                                          landing page (static; redirects to /dashboard/ if not built)
GET    /health/live  /health/ready  /health/details  /metrics
```

## 3. Errors

Every error uses the envelope of 04 §4.2 with codes from 04 §4.12. Extra codes used by the
implementation: `reauthentication_required` (403, permission_error), `mfa_required` (401,
authentication_error), `csrf_token_invalid` (403, permission_error),
`payload_too_large` (413, invalid_request_error).

## 4. Events and webhook signatures

Outbound signature: `PayMesh-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + body)>`
(several `v1=` values separated by `, ` during rotation), `PayMesh-Timestamp: <unix seconds>`,
`PayMesh-Event-Id: evt_...`. Tolerance 300 s. Every server SDK implements verification exactly
like this (07 §7.2.2).

## 5. Building

```
make build          # go build + embeds dashboard and checkout.js if built
make web            # builds web/dashboard and web/checkout
make test           # unit tests
make test-integration PAYMESH_TEST_DATABASE_URL=postgres://...
```

## 6. Object shapes

Fields marked `?` are omitted when empty. Timestamps are RFC 3339 UTC with milliseconds.
Every object has `object` (type name) and, when tenant-owned, `livemode` (bool).

**payment** — 04 §4.3.1 plus: `amount_capturable`, `amount_refund_pending`, `late_success`,
`failure_code?`, `failure_message?`, `customer_id?`, `mandate_id?`, `checkout_session_id?`,
`description?`, `return_url?`, `updated_at`, `simulated?` (sandbox), `attempts?` (expand),
`refunds?` (expand). `payment_method` mirrors the request object (VPA masked as
`payer_vpa_masked`), and includes `details` with provider-reported masked method details.

**attempt** (in `attempts`): `id, object:"payment_attempt", sequence, provider, connection_id, status,
reached_provider, reached_customer, failure_code?, failure_category?, failover_reason?,
three_ds_requested?, reattempt_reason?,
provider_payment_id?, provider_order_id?, provider_reference, rrn?, utr?, arn?, created_at,
request_sent_at?, completed_at?`.

**refund** — 04 §4.5.1 plus `reason?`, `refund_reference?`, `failure_code?`, `origin`
(`merchant|provider_auto|duplicate_auto`), `utr?`, `metadata`, `updated_at`.

**checkout_session**: `id, object, status (open|complete|expired|cancelled), amount, currency,
order_id, allowed_methods[], method_order[], url, client_secret (create response only),
payment_id?, return_url, ui, expires_at, created_at, livemode`. The public variant
(`object: "checkout_session_public"`) adds `eligible_methods: [{type, flows[], banks?[{code,name,available}]}]`
and `payment: {id, status, next_action?, failure_code?, outcome_uncertain}`; it never includes
metadata or customer data.

**customer**: `id, object, reference?, name?, email?, phone?` (masked unless
`expand[]=customer_pii` with scope `customers:read_pii`), `metadata, anonymised, created_at`.

**payment_method_token**: 04 §4.6.

**mandate**: `id, object, customer_id, connection_id, provider, method {type,...}, status,
amount_rule, max_amount, currency, frequency, start_at?, end_at?, provider_mandate_id?,
next_action?, created_at, livemode`.

**dispute**: `id, object, payment_id, attempt_id, connection_id, provider, provider_dispute_id,
amount, currency, reason, network_reason_code?, status, evidence_due_by?, created_at, updated_at`.

**event**: 07 §7.2.1.

**connection**: `id, object:"provider_connection", provider, display_name, environment, status
(active|disabled_for_new_payments|disabled), enabled_methods[], currencies[], limits, fees[],
settings, allow_experimental, credential_fingerprint, webhook_url, adapter {code, version,
maturity}, created_at, updated_at`. Never credential values.

**connection health**: `{connection_id, methods: [{method, state (closed|half_open|open|forced_open|forced_closed|degraded), opened_at?, window: {requests, provider_failures, failure_ratio, p95_ms}, updated_at}]}`.

**adapter** (`/v1/admin/adapters`): `{code, display_name, version, maturity, docs_url,
credentials:[{name,label,secret,optional}], settings_schema, methods:[{type,flows,verified}],
currencies[], live_allowed}`.

**routing_policy**: `{id, object, name, description?, active_version?, draft (policy document 06 §6.3),
versions:[{version, created_by, created_at, document_sha256}], created_at}`.
Validation result: `{valid: bool, issues: [{path, code, message}]}`.
Simulation: request `{payment: {amount, currency, payment_method, customer?, metadata?, channel?}, policy_id?, document?}`
→ response = routing decision (06 §6.11) without persistence.

**webhook_endpoint**: `{id, object, url, events[], api_version, description?, status
(active|paused|disabled), secret (create/rotate responses only), created_at}`.
**webhook_delivery**: `{id, endpoint_id, event_id, event_type, status (pending|succeeded|failed|dead),
attempt_count, next_attempt_at?, last_status_code?, last_error?, last_response_excerpt?, delivered_at?, created_at}`.

**api_key**: `{id, object, name, kind (secret|restricted|publishable), environment, scopes[],
ip_allowlist[], prefix (first 12 chars), secret (create/roll responses only), expires_at?,
last_used_at?, revoked_at?, created_at}`.

**user**: `{id, object, email, role, mfa_enabled, status, created_at}` (role is the
membership role in the current tenant: owner|admin|developer|finance|support|read_only|auditor).

**tenant**: `{id, object, name, parent_tenant_id?, country, default_currency, timezone,
api_version, settings{...}, status, created_at}`.

**reconciliation_run**: `{id, object, connection_id, source (provider_api|file), file_id?,
period_start, period_end, status (queued|running|completed|failed), summary?: {counts:{outcome:n},
amounts:{outcome:minor}, fees_actual, fees_estimated, net_settled}, created_at, completed_at?}`.
**reconciliation_item**: `{id, run_id, outcome, paymesh_object_type?, paymesh_object_id?,
details, resolution?, resolved_by?, resolved_at?, note?}`.

**analytics summary** (`group_by=connection,method`): `{from, to, rows:[{connection_id?, provider?,
method?, attempts, succeeded, failed, abandoned, success_rate, success_rate_ci:[lo,hi],
enough_data: bool, latency_p50_ms, latency_p95_ms, amount_succeeded, estimated_fees}]}`.
**timeseries**: `{metric, interval, points:[{t, value, n}]}`.
**overview** (home): `{today:{payments, amount_succeeded, success_rate}, by_method:[{method,
success_rate, n}], breakers_open:[{connection_id, method, since}], unknown_outcomes,
webhook_health:{pending, failed_24h, dlq}, reconciliation_discrepancies}`.

**audit_event**: `{seq, actor_type, actor_id, action, object_type?, object_id?, details, ip?, created_at}`.

**export**: `{id, object, objects[], format, from, to, status (queued|running|completed|failed),
row_count?, file_id?, created_at, completed_at?}`.

**timeline** (`/v1/payments/{id}/timeline`): `{payment_id, entries:[{at, kind
(routing|attempt|observation|failover|inquiry|event|webhook_delivery|inbound_webhook|refund),
attempt_id?, message, details}]}` (14 §14.2).

## 7. Core obligations raised by adapter work

These come from building the Stripe/Adyen adapters and are handled in the payments engine:

1. `GetPayment` / `GetRefund` may return `ErrUnsupported` with `ReachNo` (Adyen has no status
   lookup). Status inquiry, the return endpoint (REQ-WHI-003) and the "ambiguous webhook → inquire"
   path treat this as "no information": the attempt keeps its state and waits for webhooks; the
   unknown-resolution schedule still escalates to manual review after 24 h.
2. Capture/void may answer `processing` for an attempt that is `authorized` (Adyen modifications
   are asynchronous). The engine records this as an operation-level pending state (operation
   `sent`) and does not move the attempt backwards; the final state arrives by webhook/inquiry.
3. A provider can replay a stored 5xx for the same idempotency key (Stripe). When a create
   response was lost and lookup by reference is unsupported, the attempt stays `unknown` until a
   webhook or reconciliation resolves it; it never fails over (06 §6.9.3 step 2).
4. `next_action` may carry provider client secrets scoped to one payment (Stripe `client_secret`).
   They are returned only to the payment's owner or the checkout session holder and are never
   logged; the column is not exported.
5. Wallet flow is optional (`payment_method.wallet.flow`); empty means any flow the connection
   declares.
6. There is no adapter operation for submitting redirect return details (Adyen
   `/payments/details`); such flows rely on webhooks and status inquiry.

## 8. Contract decisions adopted from the SDKs

The server implements these exactly (they were open in §6 and the spec):

- `payment_link`: `{id, object:"payment_link", url, amount, currency, description, status
  (active|inactive|expired|completed), active (bool), max_uses, uses, customer_notify, expires_at,
  metadata, livemode, created_at}`.
- `routing_decision`: the 06 §6.11 shape plus `object:"routing_decision"`.
- `POST /v1/admin/connections/{id}/validate` → `{ "valid": bool, "issues": [{code, message}] }`.
- `POST /v1/admin/webhook_endpoints/{id}/test` and `POST /v1/admin/events/{id}/redeliver` → a
  `webhook_delivery` object.
- `POST /v1/admin/api_keys/{id}/roll` body `{ "old_key_expires_in_hours": 0..168 }` → the new
  `api_key` with `secret` shown once.
- `DELETE /v1/customers/{id}` → the anonymised `customer`; `DELETE /v1/admin/api_keys/{id}` → the
  revoked `api_key`; other DELETEs → the deleted object with `deleted: true`.
- Routing policy create/PUT body `{ name, description, draft }` (draft = policy document);
  activation snapshots the draft as a new immutable version.
- Dispute evidence body `{ file_ids: [...], file_types: {...}, evidence: {...}, explanation, submit: bool,
  handled_externally: bool }`.
- `payment_method_token` objects carry `object: "payment_method"`.
- `GET /v1/admin/adapters` returns a list envelope.
- Mandate executions: `POST /v1/mandates/{id}/executions`.
7. A webhook that verifies but fails `ParseWebhook` is retried at most 5 times by the worker
   (backoff), then the inbound row is marked `failed` with the error and surfaced on
   `/health/details`; it is never retried indefinitely.
8. Adapters log through `Connection.Logger` (set by the core: JSON, redacting, with
   `connection_id`/`provider` attributes). `RedactJSON` matches sensitive keys case- and
   separator-insensitively (`payerVpa`, `mobileNumber`, `X-Client-Secret`).
9. A capability `Limit` with `Max: 0` means "no adapter-declared maximum".
10. Duplicate-reference errors on create from weak-idempotency providers are `ReachMaybe`; the
    core resolves them by status inquiry by reference (never failover).

## 9. Contract decisions adopted from checkout.js

- `POST /v1/checkout/sessions/{id}/otp` (`pk_` + client secret) body `{ "otp": "123456" }` or
  `{ "resend": true }`. No v1 adapter exposes OTP submission, so the server answers
  `422 capability_not_supported` unless the active attempt's connection supports it; the route
  exists so clients have one stable target.
- `POST /v1/checkout/sessions/{id}/pay` returns the **public checkout session** object with the
  public `payment` embedded (including `next_action`).
- `next_action` fields are nested under the type key (`{type:"redirect", redirect:{url,...}}`).
- CORS on `/v1/checkout/sessions/{id}/public|pay|otp`: any origin, methods GET/POST, allowed
  headers `Authorization, Content-Type, Idempotency-Key, PayMesh-Client-Secret, PayMesh-Client,
  PayMesh-Version`. No credentials. Other API routes send no CORS headers.
- Query keys may arrive percent-encoded (`expand%5B%5D`, `created%5Bgte%5D`); Go's URL parser
  decodes them, and the server reads `expand[]`, `created[gte]` etc.
- `eligible_methods[]`: `{ type, flows: [...], providers?: [...] }` where `providers` lists
  wallet/BNPL providers the routed connections declare (from connection settings `wallets`,
  `bnpl_providers`); clients may send `{type:"wallet"}` without a provider.

## 10. Implementation decisions and deviations

Decisions taken while building the modules, where the specification was silent, ambiguous or
self-contradictory. Each names the module that owns it.

### 10.1 Payments engine

- Cancel from `created` / `requires_review` is applied directly; no provider call is needed
  because no attempt exists yet.
- Mandate pause and resume are PayMesh-local states: no v1 adapter exposes a provider pause API.
  Executions are refused while paused.
- A mandate debit does not re-validate the payment method: the mandate stores the method without
  the VPA, and the provider debits against the mandate reference.
- Refunds and captures on a connection with status `disabled` fail with `409
  connection_disabled`. `disabled_for_new_payments` stays usable for them (08 §8.1.4). Status
  inquiries and inbound webhooks are never refused, so money already in flight always resolves.
- Return routes: `/checkout/return/{attempt_id}`, `/checkout/pay/{payment_id}?token=`, and in
  test mode `/sandbox/{checkout|3ds|upi}/{sbx_id}`.
- `POST /v1/refunds/{id}/cancel` works only while the refund is `pending` and has not been sent
  to the provider (its send job is unclaimed). The refund ends `cancelled` and its amount is
  released. No event is emitted, because the merchant asked
  for it; the call is idempotent. A refund already sent returns `409 state_transition_invalid`.
- Payer VPA: the full VPA is kept only while the payment is in flight (the status inquiry may
  need it). When the payment reaches a final state, only the masked form is kept, unless the
  tenant setting `store_payer_vpa` is on.
- Tenant settings used by the engine and checkout: `risk_fail_mode` (`open`|`closed`, used when
  the rule set names none), `store_payer_vpa`, `upi_collect_enabled` (checkout offers collect
  only when this is on *and* the connection enables the flow; the API still accepts an explicit
  collect request), `reconciliation_local_time` (`HH:MM`). Unknown settings are rejected.
- `authentication_required` on a card (05 failure table, 06 §6.9.5, 10 §10.3) triggers one 3DS
  re-attempt on the same connection under the same routing decision (`internal/payments/threeds.go`):
  `three_ds_requested` and `reattempt_reason` are set and `failover_reason` stays empty, so it uses
  no failover budget, routing counter or velocity fact and emits no `payment.attempt_failed`. At
  most one per payment; if it fails too, the normal failover procedure (06 §6.9.3) decides.
- Deviation: saved-card payments and mandate executions are never re-attempted with 3DS (no
  customer is present for a challenge). Appendix A lists `card_saved_*` and DT-MDX card rows as
  "3DS on same provider", but the spec text says nothing about off-session 3DS.
- Re-attempt guards: at least 60 s before expiry, no pending cancel, no uncertain attempt; if the
  customer already saw a page for the failed attempt, only with an open checkout session (as in
  06 §6.9.3 step 5).
- The core sends `RequestThreeDS` only to adapters that declare `Payment.ThreeDS` on contract ≥
  2.1. Stripe maps it to `payment_method_options[card][request_three_d_secure]=any` (asks for 3DS,
  the issuer decides frictionless vs challenge), Adyen to `authenticationData.attemptAuthentication=always`.
  Razorpay, Cashfree, PayU, PhonePe and the template no longer declare it: their 3DS/AFA always
  runs on the provider's hosted page and has no per-request switch.

### 10.2 Sandbox and scenario runner

- `paymesh sandbox clock advance` moves **simulated provider time only**; PayMesh's own timers
  keep real time. Inside the scenario runner `advance_clock` moves both, because the runner owns
  the engine's clock.
- An extra sandbox scenario `instant_success` (`IS`) succeeds without customer action.
- The 12 §12.3 example expects `[payment.created, payment.processing, payment.succeeded]` and
  three deliveries. When the status inquiry finds the UPI intent waiting for the customer, the
  payment passes through `requires_customer_action` (03 P16; Appendix A DT-CRT-000650
  `requires_customer_action->succeeded`). The versioned scenario therefore asserts the
  `payment.requires_action` event and four deliveries.
- The runner's `settle` fast-forwards the simulated provider clock to the next scheduled provider
  webhook (at most a minute ahead) instead of sleeping, so scenarios run in seconds.
- Faults are injected by wrapping the sandbox adapter per connection and operation, with the reach
  semantics of 05 §5.3.2. The fault names are listed in `docs/guides/sandbox.md`.
- `paymesh sandbox scenario run` refuses unless `PAYMESH_ENVIRONMENT_MODE=development`, because
  every run creates a tenant (`Scenario: <name>`).

### 10.3 Webhooks (inbound and outbound)

- Delivery statuses are `pending`, `failed`, `succeeded` and `dead` (the dead-letter queue). The
  User-Agent is `PayMesh-Webhooks/2.0`.
- Retry schedule: 0, 1 m, 5 m, 30 m, 2 h, 5 h, 10 h, 10 h, 10 h, each ±20 %. Manual redeliveries
  are outside the budget.
- An endpoint that has failed for 72 h without a success is disabled automatically; its
  outstanding deliveries are dead-lettered, and resuming it clears the state. The owner is
  notified in the dashboard (07 "owner notified by email/dashboard") and, when e-mail is on, by e-mail (§10.15):
  the home overview's `webhook_health.disabled_endpoints` drives a warning on the home page, the
  endpoint page shows `disabled_reason`/`failing_since` and offers Re-enable (`resume`). Only the
  automatic disable sets `disabled` (pausing is `paused`), so the count needs no extra column.
- A paused endpoint holds deliveries; those of a disabled one are dead-lettered for 30 days. `max_concurrency` per endpoint is
  at most 10. Ordering per object is best effort.
- SSRF rules:
  - Cloud metadata addresses are always blocked, including IPv4-mapped forms.
  - DNS is re-resolved and pinned for the connection.
  - Plain `http` is allowed only in test mode, to loopback, or with
    `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS`.
- `rotate_secret` accepts `overlap_hours` or `expires_in_hours` (0..168, default 24) and returns
  `previous_secret_expires_at`.
- Endpoint objects add `max_concurrency`, `disabled_reason`, `last_success_at` and
  `failing_since`. Delivery ids use the prefix `whd_`.
- `POST .../test` sends a synthetic event that is not listed; redeliver is synchronous.
- Inbound webhooks with an invalid signature get `401` and increment a counter, but no row is
  stored. This deviates from the minimal-record rule of §2.5.3: storing unauthenticated bodies
  would be a storage-exhaustion vector.
- Inbound retries:
  - Parse failures: at most 5.
  - Unmatched objects: 8 tries over about 4 h, then status `unmatched`.
  - Other failures: at most 20.
- The SSE stream `/v1/events/stream` uses `LISTEN paymesh_outbox` plus a 5 s poll, a 60 s
  lookback, a 15 s heartbeat and `Last-Event-ID`.
- The webhooks module purges dispatched `outbox_events` older than 30 days.

### 10.4 Connections, disputes, routing and risk administration

- **Connection create** checks credentials with the provider before storing anything:
  - Invalid credentials: `422 credentials_invalid`.
  - Provider unreachable: the connection is created with credential status `unknown`.
- **`rotate_credentials`:**
  - The overlap (default 24 h, max 168 h) applies to the manifest's webhook credential only;
    other fields are replaced immediately.
  - A missing sandbox webhook secret is generated.
- **Other connection behaviour:**
  - The settings schema check implements a subset of JSON Schema.
  - `disable` takes an optional `{status}` (default `disabled_for_new_payments`).
  - Health overrides are stored in `connection_health.override`.
- **Disputes:**
  - Evidence and acceptance: see 10.23.
  - `dispute.evidence_due_soon` (extra field `days_remaining`) fires 7, 3 and 1 days before
    the deadline.
- **Routing policies:**
  - Create and update accept the SDK body `{name, description, draft}` or the bare document.
  - `validate` and `activate` accept no body, `{}`, `{document}` or a bare document.
  - In live mode, `activate`, `rollback` and `PUT risk_rules` require recent reauthentication;
    API keys are exempt.
- **Simulation and replay:**
  - Simulation persists nothing and does not use half-open breaker slots.
  - The simulate response adds `simulated: true` and `explanation[]`.
  - Replay re-evaluates the stored policy version with the stored personal-condition results
    and returns `differences[]`.
- **Risk rules** use optimistic concurrency: a stale `version` gets `409
  state_transition_invalid`.
- **Blocklists:**
  - Lists are addressed by name; a list named after a kind is created on first use.
  - Adding an entry is an upsert.
  - Email, phone and VPA values are stored as a keyed hash (HMAC-SHA256 under a key derived
    from the secret pepper, bound to tenant, environment and kind) plus a masked display value
    (`value_masked`); `value` is deprecated and empty for them. IPs, CIDRs, BINs and email
    domains stay in clear, because matching needs CIDR and prefix/suffix comparison (equality on
    `right()`/`left()`, never `LIKE`). Entries written before migration 0013 are converted by the
    hourly `risk.list_backfill` job and matched in clear until then. The audit log never records
    list values.

### 10.5 Editions and licensing

- Enterprise code lives in `ee/licensing` rather than `ee/license`, which clashes with the
  `ee/LICENSE` file on case-insensitive filesystems.
- A licence is an Ed25519-signed envelope `{key_id, payload, signature}`. Grace is at least 30
  days.
- `ee/licensing/trusted_keys.txt` ships without keys: the vendor adds its public key at release
  time. Until then every licence is rejected as `unknown key`.
- A community build reports the `none` licence state, and `paymesh license install` refuses.

### 10.6 CLI

- `paymesh listen` reads the SSE stream (ADR 0004). It re-signs every event with a per-session
  secret it prints, using the normal `PayMesh-Signature` headers, so local handlers verify
  exactly as in production.
- `paymesh trigger <event>` creates a sandbox payment with the matching
  `PayMesh-Sandbox-Scenario` header, and a refund for `refund.*` events.
- `paymesh migrate down-to` refuses: migrations are forward-only (15 §15.5); restore from backup
  instead.
- Flags may appear before or after positional arguments (`paymesh backup verify x.dump --scratch-database-url URL`);
  `--` ends flag parsing.
- `paymesh serve` checks migrations at start. In development mode it applies pending ones; in any
  other mode it exits with code 3 and the list, so migrations stay an explicit deploy step.
- `paymesh backup create|verify|restore` wraps `pg_dump` / `pg_restore` (custom format) and
  writes a manifest with the checksum, schema version and KEK id. Dumps run with
  `--enable-row-security` and the system bypass setting, because every table forces row-level
  security. `verify --scratch-database-url` runs the full restore drill (schema, invariants,
  audit chain, decryptability).
- Backups are encrypted at rest (15.6): `paymesh backup` writes only `paymesh-backup/2`
  (`internal/backupcrypt`). A random per-backup file key is wrapped by the configured KEK
  (`vault.KEK`); the header (magic, version, algorithm, chunk size, salt, KEK id, wrapped key) is
  authenticated by HMAC-SHA256; the body is 64 KiB AES-256-GCM chunks in the STREAM construction
  (nonce = counter ‖ final, AAD = SHA-256(header) ‖ index ‖ final); header and payload keys are
  derived with HKDF-SHA256 because `KEK.Wrap` takes no AAD. `pg_dump` stdout is encrypted into a
  0600 temporary file that is renamed into place; there is no unencrypted mode.
- verify/restore authenticate the whole file before touching the target, then decrypt into
  `pg_restore` stdin (single transaction, so no `-j`) and kill `pg_restore` before commit if a
  chunk fails to authenticate. The manifest is untrusted (the header decides format and KEK);
  `paymesh-backup/1` plain archives are still read, with a warning. `--old-master-key-file` on
  restore/verify opens backups taken before a KEK change; verify of an encrypted backup needs the
  full configuration (for the KEK).
- `paymesh keys rewrap` also re-seals operator MFA secrets, which are sealed with the global
  KEK (`vault.SealGlobal`, purpose `mfa:<user_id>`) because users are not tenant-scoped.
- `paymesh adapter new --code <code>` copies `adapters/template` (embedded in the binary) into
  `adapters/<code>`, renaming identifiers. The template is linked into `paymesh` but never
  registered as a provider. `paymesh adapter test --adapter <code> --suite offline|full` runs the
  package tests through `go test -json`, so it needs a Go toolchain and a source checkout.
  The offline suite blocks network access through the Go module proxy and HTTP(S) proxy settings
  only: raw network connections are not blocked. `--report` writes a JSON summary.
- Template adapter conventions:
  - Webhook dedupe keys hash the signed body rather than decoding the event id, to stay within the
    1 ms verification budget for 64 KiB bodies (CNF-PRF-01).
  - Rotation overlap is handled by the core, which retries verification with each overlapping
    credential version. Adapters check one secret.
  - The `base_url` setting is honoured for test connections only; the egress allowlist still
    applies.
- Environment variables not named in the specification:
  - `PAYMESH_VAULT_TOKEN` for Vault Transit.
  - `PAYMESH_API_KEY` and `PAYMESH_API_BASE` for the API-calling commands.
  - `PAYMESH_INIT_ADMIN_PASSWORD` for `paymesh init`.

### 10.7 Checkout sessions and payment links

- **Client secret:**
  - Only a SHA-256 verifier of a session's client secret is stored.
  - The secret, and a `url` that carries it, are returned only by create. Later reads return
    `url` without the secret.
- **One active payment per session:**
  - `pay` creates the payment unconfirmed, links it to the session, then confirms it.
  - `pay`, merchant expiry and the expiry job are serialised by a per-session advisory lock. A
    busy lock gives a retryable `409 idempotency_request_in_progress`.
  - Paying again with the same method while the customer is acting returns the existing next
    action.
  - After a failure the customer may retry with another method. This creates a new payment and
    releases the failed payment's order id reservation.
- **Completion and expiry:**
  - A session completes on `succeeded` or `authorized`.
  - The expiry job skips sessions whose payment is in flight; such a session expires if that
    payment then fails.
  - Merchant expiry answers `409` while a payment is in flight. The `cancelled` session status
    is not used.
- **Payment links:**
  - The public URL is `/pay/{token}` with an unguessable token, not `/pay/{plink_id}`: ULIDs
    are predictable within a millisecond.
  - `GET` serves a landing page whose form is auto-submitted by script, so link-preview bots
    never create sessions. Closed links answer `410`.
  - Uses are counted when a session completes. When a link reaches `max_uses`, its other open
    sessions are expired (`FOR UPDATE SKIP LOCKED`), and Pay on a used-up, deactivated or expired
    link is refused with `checkout_session_closed`. A payment already in flight at that moment
    can still complete, so `uses` can exceed `max_uses` by the payments in flight.
  - `POST /pay/{token}` is limited per IP and per token (see the public page limits in 10.14).
    Unpaid sessions are purged 30 days after they close.
  - `customer_notify` is stored masked, with the original encrypted; no notification sender is
    built yet.
  - No `payment_link.*` events exist in the catalogue, so create and deactivate are audited
    instead.
- **Methods on the hosted page:**
  - Saved card tokens are rejected from the browser; card entry always happens on the provider.
  - A wallet or BNPL choice without a provider uses the first eligible provider.
  - UPI collect is offered only when a connection's `enabled_methods.upi` lists `collect`.
  - International APMs are not offered.
- **Browser API:**
  - The OTP route validates the request, then answers `422 capability_not_supported` (§9).
  - CORS also exposes `PayMesh-Request-Id`.
  - The return URL gets `checkout_session_id`, `payment_id` and `status` as hints only;
    merchants must confirm the outcome on their server.
- **Hosted pages:**
  - They are server-rendered and work without JavaScript.
  - They use a strict nonce CSP (`default-src 'none'`, `frame-ancestors 'none'`), `no-store`
    and `Referrer-Policy: strict-origin`, and load no third-party assets (except the page of §10.24
    that opens a provider's checkout). PhonePe refuses live
    payments from pages that send no referrer.
  - The UPI QR code is rendered on the server as SVG. App deep links are allow-listed by scheme.
  - Unknown sessions and bad secrets or tokens all show the same 404 page.
  - The text is English only.

### 10.8 HTTP API layer

- **Status codes:**
  - Create endpoints return `201`; actions (confirm, capture, roll, validate...) return `200`,
    as in `api/openapi.yaml`.
  - A wrong current password on `POST /v1/auth/password` is `400` (`current_password`) rather
    than `401`, so the dashboard session is not dropped.
  - At sign-in, account lockout looks exactly like a bad password. On re-authentication,
    password change and MFA enable a locked account gets `429 rate_limited` with
    `Retry-After: 900`.
- **Routes added beyond the specification:**
  - `POST /v1/auth/invitations/accept {token, password, totp_code?}`. The invite link is
    `<base>/dashboard/accept-invite#token=...`.
  - `GET /v1/auth/sessions` and `DELETE /v1/auth/sessions/{id}` (see 2.1).
  - `GET /v1/admin/api_keys/{id}` and `GET /v1/admin/users/{id}`.
- **API keys:**
  - Key objects add `status`, `display` and `livemode`.
  - Roll accepts `expires_in_hours`, `overlap_hours` or `old_key_expires_in_hours` (0..168);
    conflicting values are a `400`.
- **Access rules:**
  - Restricted keys cannot use admin endpoints that list no scopes (keys, users, tenant
    writes).
  - Restricted keys cannot grant scopes they do not hold; owners may grant `platform:act_as`.
  - Dashboard users are checked against their role's scopes in the *target* environment, so a
    developer manages test keys only.
  - Tenant-wide scopes (`users:write`, `tenant:write`) are refused to test-mode keys: users and
    tenant settings are the same in both environments, so a test key would otherwise change
    live access. Only owners and admins mint secret keys; other roles mint restricted keys
    within their own scopes, or publishable keys.
  - `GET /v1/admin/tenant` uses the admin access check (restricted keys get `403`). Only an
    owner changes another owner's status or refund limit.
  - The audit list for an API key shows only its own environment's events (and events without
    an environment); dashboard sessions see both and can filter with `environment`.
- **Re-authentication** is required for:
  - creating, rolling or revoking live keys;
  - every user change and tenant `PATCH`;
  - MFA setup and sub-tenant creation;
  - live dashboard refunds above `refund_approval_threshold`.

  Login counts as re-authentication. Changing `auto_refund_duplicates` needs `tenant:dangerous`.
- **Users:** the last active owner cannot be demoted, disabled or removed. Disabling a user
  revokes their sessions.
- **Idempotency:**
  - `Idempotency-Key` is required on every `/v1` POST except the auth endpoints and the
    read-like actions in `api.IdempotencyAllowlist` (`sync`, `validate`, `simulate`, `replay`,
    `test`, `files`, `audit/verify`, checkout `otp`).
  - Responses `5xx`, `400/401/403/404/405/408/413/415/429` release the key. Other `4xx`
    responses are stored and replayed.
  - Secrets (`secret`, `invite_url`, `client_secret`, and a `client_secret=` query in `url`) are
    removed from stored responses. Stored responses are encrypted with the tenant DEK
    (`response_enc`, migration 0015) and listed in `vault.EncryptedColumns`, so
    `paymesh keys rotate-dek` re-encrypts them and keeps a retired DEK until none uses it.
  - Keys sent with a checkout client secret are stored as `cs:<session>:<key>`, so an anonymous
    checkout caller can neither occupy nor probe the merchant's keys.
  - The request hash covers the method, the path, the query string (when there is one) and the
    canonical body. With a query string it also records whether the caller holds
    `customers:read_pii`, so a caller without it cannot replay a response that shows personal
    data. Requests without a query hash as before.
- **Request logs:**
  - They hold metadata only (no bodies); `request_id` equals the row id.
  - They are written asynchronously in batches. When the queue is full, rows are dropped and
    counted in `paymesh_request_logs_dropped_total`.
- **Rate limits:**
  - The values are settings (04 §4.1.5 "self-hosted operators configure limits"):
    `PAYMESH_RATE_LIMIT_WRITE_RPS` / `_BURST` (100 / 200) and `PAYMESH_RATE_LIMIT_READ_RPS` /
    `_BURST` (200 / 400), whole numbers. The sign-in limits (burst 10, one every 6 s) are fixed.
  - `PAYMESH_RATE_LIMIT_STORE` selects where the token buckets live: `memory` (default; per
    process, so N API replicas allow N times the configured rate) or `postgres` (shared by every
    replica; the Helm chart's default). Both apply to the API limits (tenant + environment +
    read/write class; checkout session + class) and to the sign-in, re-authentication,
    invitation-acceptance and audit-verify limits. Limits, keys, `RateLimit-*` headers and
    `429 rate_limited` + `Retry-After` are identical in both modes: both render the bucket state
    through one function (`decide`).
  - `postgres` mode (`internal/ratelimit`): one statement per limited request, an
    `INSERT … ON CONFLICT DO UPDATE … RETURNING` on `rate_limit_buckets` (migration 0009) over
    the existing pool, outside any transaction. The bucket is refilled for the time read from
    `clock_timestamp()` after the row lock is taken (the database clock, never a replica clock;
    a clock stepped back refills nothing), capped at the burst, then one token is taken if
    available. A row filled under another rate or burst restarts full, as in memory. Keys are
    SHA-256 hashes of the limiter key, namespaced `api|` / `login|`, so sign-in e-mail and IP
    addresses are not stored in clear.
  - The table is UNLOGGED (no WAL; emptied after a crash and empty on a promoted standby, so
    buckets start full again), has no RLS (no tenant data) and only its primary key as index
    (HOT updates, `fillfactor = 50`). Backups skip its rows (`pg_dump --no-unlogged-table-data`).
  - Failures: each statement gets 50 ms, pool acquire included. On error or timeout the request
    is decided by the process's in-memory bucket (fail open to per-process limiting, never a
    5xx), and the shared store is skipped for 1 s, because a timed-out statement costs pgx its
    connection and retrying on every request would churn the pool. Fallbacks are counted in
    `paymesh_rate_limit_fallback_total{reason=timeout|error|backoff}` and logged at most once a
    minute. A client hanging up is not a store failure.
  - Cleanup: the worker cron `ratelimit.purge` (every minute, one worker cluster-wide) deletes,
    in batches of 5000, rows whose bucket has been full for 1 minute (a full bucket equals a
    missing row) and rows untouched for 24 h. It is registered whatever the store setting,
    because the worker may be configured differently from the API.
- **Audit:**
  - Verification is global (the hash chain spans tenants); counts are reported for the
    caller's tenant only. `from_seq`/`to_seq` are validated but not yet used.
  - Payment create, confirm and sync and mandate executions are not audited because of their
    volume; every operator action is.
- **Timeline:** inbound webhooks appear as the attempt observations they produced.
- **Sandbox simulator pages:** they use no cookies. A signed token bound to the page kind and
  object id protects their forms; they use a script-free CSP.
- **Readiness:** the check reads `schema_migrations` directly, because the application role may
  not create tables.

- **Landing page and dashboard design.** The site root serves a static, public landing page
  instead of redirecting to the dashboard. It is the second page of the dashboard build
  (`web/dashboard/landing.html`, `src/landing/`): plain HTML, CSS and a small script, no React,
  no data and no session. `serveLanding` sends it with the dashboard's content security policy
  (same-origin scripts only), `X-Frame-Options: DENY` and `Cache-Control: no-cache`; a binary
  built without it keeps the old `302 /dashboard/`. Its figures (adapters, API operations,
  sandbox scenarios, SDKs) and the sandbox outcomes it describes are copied from the code and
  `docs/guides/sandbox.md`: update the page when they change. All motion is decorative and is
  off under `prefers-reduced-motion` (colour fades included, so a change of state is immediate);
  the page works without its script. The public pages have no "Sign in" or "Open dashboard"
  buttons (project decision, 2026-12-06): PayMesh is open source, so the site has nothing to
  sign in to. Their calls to action lead to `/help` and the PDF guide, and the navbar holds only
  the section links and Help. An installation's dashboard is still at `/dashboard/`; the Help
  page gives that address in its steps as text.
  The landing page is black and white with square corners throughout, on system fonts (the
  user's direction). Because it has no hue, state is carried by form and by text, and new
  elements there should keep to this vocabulary rather than add colour: a healthy provider is
  an outlined box with a solid indicator, an open breaker inverts the box, half-open is a
  dashed outline, a payment in flight is a solid marker and a failed attempt a hollow one.
  The dashboard shares its ink but not its form: the user found the square, colourless
  version harsh there and asked for the look of current payment consoles instead (see below).
  The landing page has no code samples. Its "gateway switch" (`initSwitch`) illustrates
  priority routing with failover: payments stream from the checkout through a selector whose
  knob slides to the active gateway, and a letter board flips to that gateway's name. The
  visitor can pick a gateway or take the active one down; its breaker opens, payments already
  on their way turn back and follow the switch, and after a few seconds it goes half-open, takes
  one probe payment and recovers (the breaker behaviour of `internal/routing` and the health
  tracker, on a shortened clock). It plays by itself until the visitor uses the controls.
  The dashboard keeps one stylesheet (`src/styles.css`); its tokens are at the top. It is a
  light console: white cards with rounded corners and soft shadows on a neutral grey canvas,
  system fonts. Its one accent is the landing page's black (buttons, links, the current page,
  charts, focus rings), and its greys are neutral, so the two match; nothing is blue. Only
  status carries colour, always with an icon and text (green succeeded, red failed, amber
  waiting; informational is ink on white, neutral is grey). Because links and text-only
  buttons are ink like the text around them, they keep their underline. Text pairs meet 4.5:1
  and form-control borders 3:1; check a new pair before using it.
  - Shell: a light sidebar (brand, grouped navigation, and at its foot the signed-in user, their
    role and sign out) plus a header that carries only the environment and the account
    switcher. Test mode is a white header with an amber `TEST MODE` label; live mode is a dark
    header with a green lower edge and a `LIVE MODE` label (14.4: a distinct header colour and a
    text label). On narrow screens the sidebar, with the user and sign out, is a drawer, and the
    header wraps instead of hiding the account or environment controls; the account switcher's
    label is hidden from view only, so it keeps its name.
  - Home adds "Payments in the last 24 hours" (`BarChart`, the hourly `volume` series with the
    server's default window). The chart is an extra: when the series cannot be loaded the card
    says so in one line and the rest of the page is unaffected.
  - The Analytics trend asked for three metrics by names the API does not serve (`payments`,
    `latency_p95_ms`, `unknown_outcome_rate`), so those choices returned an error; it now uses
    `volume`, `latency_p95` and `unknown_rate`, and a unit test holds the list to the server's.
  - Destructive buttons are solid red in dialogs and quiet (red text on white) when repeated
    on table rows.
  - Animations of dashboard content use transforms only, never opacity, and buttons, tabs and
    toggles do not fade between colours: a control that changes both its text and its
    background would pass through low contrast, and the accessibility audits run straight
    after a click.
  `e2e/shell.spec.ts` covers the shell in both modes and at phone width.
  `e2e/landing.spec.ts` covers the landing page.
- **Help page and the production setup guide (not in the spec).** The landing page's navbar has
  a Help link to `/help`: a third page of the dashboard build (`web/dashboard/help.html`, with
  `src/help/`), served by `serveHelp` in `internal/api/static.go` under the same policy and
  headers as the landing page (`/help/` redirects to `/help`; a build without the page answers
  503 "not built"). It uses the landing page's stylesheet and adds `help.css`.
  - The page is the short route: seven steps from `docker compose up` to going live, each with
    the command to run and a check that it worked, a side rail that marks the step being read,
    copy buttons (shown only when the Clipboard API is available, which needs HTTPS or
    localhost) and a troubleshooting list (`<details>`). Command blocks wrap instead of
    scrolling, so there are no scrollable regions to operate from the keyboard. The page works
    without its script.
  - The long route is a PDF, `paymesh-production-setup-guide.pdf`, which the page offers for
    download: plan, install (Compose, Helm, systemd), configure, first run, integrate, webhooks,
    providers and routing, sandbox testing, the going-live checklist, operations and a reference.
    Its source is `web/dashboard/guide/guide.html`. `npm run guide` (`scripts/build-guide.mjs`)
    prints it with the Chromium that Playwright already installs, so it adds no dependency, and
    writes the PDF to `web/dashboard/public/`, from where the build copies it into `dist` and
    the binary serves it at `/dashboard/paymesh-production-setup-guide.pdf` as `application/pdf`.
  - The PDF is committed, not built by `make web`, because building the dashboard must not need
    a browser. `guide/guide.lock.json` records the SHA-256 of the source and the PDF's page count
    and size; `src/help/guide.test.ts` fails while the lock does not match `guide.html`, so an
    edit without `npm run guide` is noticed. The Help page reads the page count and size from
    the same file.
  - Chromium has no CSS for page numbers in a table of contents, so the script finds them:
    every chapter starts on a new page, and a chapter's first page is one more than the number
    of pages printed with that chapter and all later ones hidden. The PDF is tagged and has an
    outline (bookmarks); the tagging is about 40% of its size. It uses Arial and Andale Mono
    (with Liberation and DejaVu fallbacks), not the system UI fonts, whose licences do not
    cover embedding in a distributed document.
  - Every command, setting and endpoint in the two documents was checked against the CLI help,
    `api/openapi.yaml`, `docs/reference/configuration.md` and `deploy/`, and then reviewed
    against the code. When those change, the Help page and `guide.html` change with them. Where
    the code and the older docs disagree, the two documents follow the code: the shared
    `paymesh.env` does not set `PAYMESH_HTTP_ADDR` (the systemd units give the api and the worker
    different ports, and an `EnvironmentFile` value would override both), `paymesh doctor` is
    described by the checks it runs, `hybrid` is marked Enterprise Edition only, and Redis and
    RabbitMQ are described as unused.
  - The first test payment in the Help page uses an amount ending `03` (success by itself after
    30 seconds), because it needs no browser step. The `00` case (success after the customer
    approves) works in a browser since phase 5 (§10.13) and is described in the Help page's
    sandbox table and in `docs/quickstart.md`.
  `e2e/help.spec.ts` covers the page, the navbar link at phone widths and the download.

### 10.9 Files, reconciliation, analytics, exports and retention

- **Files:**
  - Files are stored encrypted in 256 KiB chunks, each bound to its position.
  - Identical content with the same purpose is stored once.
  - The upload limit is 1 MiB (4 MiB for dispute evidence); `POST /v1/admin/files` enforces it itself, outside the 256 KiB
    API body limit.
  - The purpose `reconciliation` is rendered as `reconciliation_report`; both are accepted.
- **Reconciliation runs and items:**
  - Runs stored as `pending` are shown as `queued`.
  - Matched items are stored as `resolved`, so they stay out of the discrepancy queue.
  - A newer run closes older open items about the same attempt or refund, with resolution
    `superseded`.
- **Reconciliation periods and schedule:**
  - Periods are UTC days with an inclusive end, at most 92 days. Provider data is pulled with a
    day of margin on each side.
  - Scheduled runs cover the previous UTC day daily, plus 14 days on the tenant's local Sunday
    (setting `reconciliation_local_time`, default `06:00`).
- **Reconciliation CSV import:** the specification has no per-provider CSV templates, so one
  generic column mapping with aliases is accepted (`internal/recon/csv.go`). Rows without any
  reference are rejected: nothing is matched on amount alone.
- **Exports:**
  - Export files are kept 7 days.
  - A CSV mixing object types uses an `object` column and the union of columns.
  - Cells a spreadsheet would evaluate get a leading apostrophe.
  - Personal data is stored in clear only when the creator holds `customers:read_pii`, and is
    masked on download for readers without it.
- **Analytics:**
  - Currency is always a grouping key; `group_by=network` is not supported.
  - Rollups are incremental with a 2-minute lag.
  - A late success after a failure is counted again in its new bucket.
- **Retention:**
  - Periods are operator-level (`retention.Defaults()`), the same for every tenant: request
    logs 7 days, minute rollups 7 days, hour/day rollups 25 months, closed reconciliation data
    2 years, sandbox webhooks 30 days, settled sandbox objects 90 days.
  - Purges run hourly in batches. Unpaid checkout sessions are purged 30 days after they close.
    Inbound webhook dedupe keys are kept as tombstones for max(400 days, the inbound retention).
    Customer erasure is a separate, explicit operation (10.14).

### 10.10 Health sharing between replicas

- Breaker state is shared through `connection_health` (02 §2.3.5) by `internal/healthsync`, every
  10 s. Each replica publishes the pairs with traffic in the last 10 minutes or a non-closed state,
  then merges rows written in the last 5 minutes plus every row with an operator override.
- A replica adopts a remote `open` only when it is newer than its own state. A replica's `closed`
  never overwrites another replica's `open` before that open period ends. The `override` column
  is written only by the connections module.
- Analytics reads breaker state from this table, so it covers all replicas.
- The worker also runs `vault.expire_previous` every 5 minutes. It destroys rotated secret
  versions whose overlap window has ended.

### 10.11 Tracing

- `internal/tracing` is a small OTLP/HTTP **JSON** exporter with no dependencies; gRPC and
  protobuf are not supported. Tracing is off unless an OTLP endpoint is configured, and costs no
  allocations when off.
- Sampling is parent-based, with a trace-id ratio for root spans (`PAYMESH_OTEL_TRACES_SAMPLER_ARG`,
  default 1.0). Spans go into a bounded queue (2048); when it is full they are dropped and
  counted, and failed exports are not retried.
- Attributes pass an allow-list (ids, states, codes, routes; never paths, bodies, payer data or
  error messages). Anything else is dropped.
- Spans: `http.server`, `payments.create|confirm`, `risk.assess`, `routing.evaluate`,
  `adapter.<provider>.<operation>`, `http.client` (adapter egress, without propagating
  `traceparent` to providers), `webhooks.deliver` (parented on the event's stored
  `trace_context`), and `job.<kind>` (root spans; job rows carry no trace context).
- No trace headers are sent to merchant webhook endpoints.

### 10.12 Verification and hardening (test plans, exit criteria)

Decisions taken while implementing the 12 §12.5, 06 §6.12, 07 §7.4 and 08 §8.12 test plans and the
17.1 exit criteria. Every spec test ID is labelled in the test that implements it;
`make traceability` maps IDs to tests and `make evidence` builds the 17.2 bundle
([release-evidence](../operations/release-evidence.md)).

**Release verification**

- `tools/evidence` exits 1 when a check fails (a suite it ran, traceability, licences, the
  capability matrix) even without `-strict`, so the nightly evidence job goes red on a failing
  test; `-strict` (release) also requires every item, the source commit and external evidence.
- The e2e RBAC sweep does not wait out per-operation limits that are applied after the
  permission check (`POST /v1/admin/audit/verify` once a minute per tenant,
  `POST /v1/payments/{id}/sync` once per payment per 10 s): their 429 proves authorization, and a
  denied role still gets 403 first. Waiting them out took 4 of the sweep's 4 minutes and made it
  time out under load. The sweep logs its slowest operations.
- Database-outage chaos test: a creation the client saw fail may have committed its payment
  without confirming it (create and confirm are separate transactions). Such a payment is
  `created` with no attempt and no operation, is resumed by a retry with the same idempotency key
  and otherwise expires (`TestExpiryOfUnconfirmedPayment`); the test allows exactly that state,
  expires those payments and requires every other payment to be final.
- Rolling-restart chaos test (TST-OPS-003): draining is proven with a request sent straight to
  the replica 300 ms before its SIGTERM while the provider call takes 1.5 s (the test first waits
  until both replicas apply the slow profile through their connection cache); that request must
  succeed. Inferring draining from the stop duration failed whenever no slow call happened to be
  in flight.

**Validation and errors**

- Payment `amount` must be a JSON integer in range: fractions, strings and out-of-range values are
  `400 amount_invalid`.
- Payment create rejects lower-case currencies with `400 currency_invalid`. Checkout session
  create, mandate create and the routing simulator still normalise them.
- Manual capture requested for a method that cannot be captured manually (UPI) is
  `422 capability_not_supported`, on create and on confirm.
- Card numbers in any field are `400 invalid_request` naming the field (REQ-PCI-001). The
  non-catalogue code `card_data_not_allowed` was removed everywhere.
- `order_id_duplicate` carries the existing payment's id in `details.payment_id`.
- Authorization runs before body validation, so denied roles get `403`, not `400`/`422`.

**Idempotency**

- Stored responses are kept verbatim (a jsonb string), so a replay is byte-identical.
- With a strong-idempotency provider, a timeout after accept (magic 06) is resolved inside the
  first request by the engine's same-key retry. TST-IDM-008 ("replay returns processing") is
  therefore tested against a weak-idempotency profile.

**Crash recovery and jobs**

- Recovery re-dispatches a `pending` operation whose `sent_at` is null, with its original
  identifiers, after 30 s, rather than inquiring first. This is safe because `sent_at` commits
  before the provider request is written, and the sender re-checks the attempt under the
  payment lock.
- An operation whose response was lost stays `unknown` in the journal; the attempt carries the
  resolution.
- Create-and-confirm commits the payment (with `payment.created` and the Idempotency-Key
  attachment) before routing. If the process dies in between, the payment stays `created` with
  no attempt and nothing was sent. The merchant's retry with the same key and body is reprocessed
  (03 §3.9): the idempotent resume calls `Engine.ResumeCreate`, which confirms the payment if it
  is still `created`, has a method, has no attempt and has not expired. Without a retry it
  expires unconfirmed; recovery never confirms on its own, because the merchant was told the
  request failed. A retry of a `confirm: false` create is not confirmed.
- Job leases are 30 s and renewed every 10 s while the job runs. A dead worker's jobs return
  within one lease (REQ-WHO-002), and long jobs never run twice concurrently.
- A job whose payload names an object of another tenant or environment is dead-lettered, logged
  with `alert=true` and counted in `paymesh_jobs_tenant_mismatch_total` (TST-TEN-005).

**Refunds and roles**

- A refund timeout with reached = maybe always becomes `unknown` and is resolved by GetRefund,
  even when the provider's refund idempotency is strong. Only provably unprocessed failures
  keep the refund `pending` and cancellable.
- TST-RCN-008 "disabled connection" means `disabled_for_new_payments` (see 10.1). A fully
  `disabled` connection refuses new refunds but still resolves inquiries and webhooks.
- Support refunds "≤ limit" (09 §9.4): the limit is the membership's `refund_limit`, set with
  `PATCH /v1/admin/users/{id} {"refund_limit": n}` (owner/admin, re-authentication, audited as
  `user.refund_limit_changed`) or from Settings → Users & roles in the dashboard. Without a limit,
  support cannot refund (fail closed). The limit caps the user's refunds over a rolling 24 hours
  (per environment and currency; failed and cancelled refunds do not count), so splitting a refund
  does not get around it. API keys have the same cap as `daily_refund_limit`, kept when the key is
  rolled and changed with `PATCH /v1/admin/api_keys/{id}` (§10.68); the keys of a roll share one budget. Both are checked under a transaction-level advisory lock per
  actor, and the re-authentication threshold applies to the rolling total too. The limit is a
  plain minor-unit number, whatever the payment's currency; the dashboard enters and shows it in
  the tenant's default currency.
- The return-URL redirect carries only the merchant's own parameters, `payment_id` and a
  non-authoritative `status` hint (TST-WHK-008).

**Database**

- Each process opens a second, small pool (4 connections) for connection-registry and tenant
  cache misses. Those reads happen while a request holds a main-pool transaction. Sharing one
  pool deadlocked the API once concurrent payment creations reached
  `PAYMESH_DATABASE_MAX_CONNS` (regression test `test/chaos` TestConcurrentCreatesBeyondPoolSize).
- The spec 16 rule that every statement on a tenant table binds `tenant_id` is enforced in tests
  (TST-TEN-003): `PAYMESH_TEST_TENANT_GUARD=1` fails a test whose tenant-scoped transaction runs
  such a statement without it (`=report` lists them; `testdb.NewGuarded(t)` forces it). CI,
  the nightly run and `make test-integration` set it; the whole suite has no violations. Row-level
  security remains the isolation boundary; the predicate is defence in depth.
- Where a scope is in hand the predicate is `tenant_id = $n AND environment = $m`. Internal loaders
  (attempts, refunds, mandates, operations, sessions, deliveries, disputes, …) take a `db.Scope`;
  saves bind the row's own tenant. `registry.ListScope` is the only connection listing.
  System-scope jobs (dispatch, retention, sweeps, stats) span tenants and are not filtered.
- Tests that prove row-level security itself filter `tenant_id = ANY(<both tenants>)`, so hiding
  the other tenant's rows is left to RLS.
- `paymesh verify invariants` also checks refund bookkeeping on payments (INV-02), that the
  immutability triggers exist and are enabled on every partition (INV-07), and that every
  attempt's routing decision exists (INV-09).
- Each invariant check runs in its own read-only transaction with a batch time limit
  (`-check-timeout`, default 30 min; 0 = none) instead of the pool's 15 s statement timeout:
  the 1M-payment run (`PAYMESH_TEST_FULL=1 TestInvariantsSyntheticDataset`) showed INV-02 and
  INV-06 exceeding 15 s. Output lines carry each check's duration.
- `sandbox_clocks` has forced row-level security with a tenant-only policy (0007).

**Keys (09 §9.1.4)**

- E-mail and phone lookup hashes use a per-tenant lookup key (`lookup_keys`, 0006), wrapped by
  the KEK like data keys and independent of DEK rotation. New hashes are
  `0x01 | u32 version | HMAC-SHA256`. 32-byte hashes from before 0006 were keyed with DEK v1; they
  still match in search while DEK v1 exists, `keys rotate-dek` re-hashes them, and DEK v1 is then
  destroyed like every other retired DEK.
- Search computes every hash a value may have (active key, a key being replaced, legacy) and
  never creates a key, so it works in read-only transactions.
- `paymesh keys reindex-lookups (--tenant|--all) [--rotate]` recomputes hashes in batches while
  the tenant is live (audited `vault.lookups_reindexed`); `keys rewrap` also re-wraps lookup keys.
- File chunks and payment-link contacts are re-encrypted by DEK rotation and counted before a
  retired DEK is destroyed (previously a second rotation could destroy a key still holding file
  contents).
- Every transaction that encrypts under the active DEK holds a per-tenant advisory lock in shared
  mode (`pg_advisory_xact_lock_shared('PMDK', hashtext(tenant))`, taken in its own statement
  before reading `data_keys`); `RotateDEK` takes it exclusively first. A rotation therefore waits
  for writers that chose the outgoing version, and writers arriving during it see the new one, so
  `DestroyRetired` can never destroy a key under which an uncommitted value is about to land. An
  advisory lock rather than `SELECT … FOR SHARE`: row locks on the one `data_keys` row per tenant
  would write WAL and multixacts on every encrypted write. This relies on READ COMMITTED (all
  PayMesh transactions); `TestDEKRotationWaitsForInFlightWriters`.

**Failover (06 §6.9)**

- Parallel attempts while unknown (06 §6.9.4) run only when the active policy allows them and,
  for the payment at hand, a duplicate is safe: manual capture, or the tenant's
  `auto_refund_duplicates`. Never for mandate executions or forced connections. The decision also
  applies the customer-reach rule, the attempt budget, the time left and the need for an
  alternate connection.
- Activating (or rolling back to) a policy version that turns `allow_parallel_on_unknown` on needs
  the owner (`tenant:dangerous`) and writes `routing_policy.parallel_on_unknown_enabled`; keeping
  it on across later versions does not. A refused activation leaves the previous version active.
- A second success is flagged `duplicate_capture` before it is saved (the
  one-primary-success index would otherwise reject it). Duplicates the provider reports itself
  (`DuplicateProviderPayments`) set `duplicate_detected` and emit `payment.duplicate_detected` but
  are not auto-refunded: there is no second PayMesh attempt to refund.
- `outcome_uncertain` clears on unknown → processing / requires_action, and when the last
  uncertain attempt is resolved, including on terminal payments.
- Expiry or cancellation waits while any attempt is unknown. A failed parallel attempt that was
  waiting on an unknown one is re-decided; a cancelled one is not.
- Failover never picks a connection that already has an attempt in flight.
- Same-operation resends back off in real time (1 s, then 3 s).
- The property test (TST-FOV-014/RTE-009) runs 48 interleavings by default and 10,000 with
  `PAYMESH_TEST_FULL=1`; the database trigger that forbids a new attempt while another is unknown
  is the authority, the test's step checker compares only with earlier attempts.

**Sandbox and scenarios**

- Inside a scenario run, provider time stands still between steps; it moves only on
  `advance_clock` and settle's jumps.
- `visibility_delay` both declares the window and, when set explicitly on a profile, simulates
  it. The 90 s default is only declared.
- `emulate` (12 §12.2.3: `razorpay-like`, `cashfree-like`, `stripe-like`, `adyen-like`,
  `payu-like`) changes only representation: `ProviderStatusRaw` on payment/refund webhook,
  inquiry and sync observations and transaction listings, and the webhook body shape, event
  names and `EventType`. Normalized states, magic values, delays, duplicates, reordering, 5xx,
  dedupe keys and sequences are unchanged. Vocabularies come from the in-tree adapters and tests
  check them against those adapters' mappings and `ParseWebhook`.
- A state a family never reports keeps the sandbox name (a stand-in), so token ↔ state is
  one-to-one. stripe-like failed is `requires_payment_method` with `last_payment_error`;
  adyen-like uses `REDIRECT_SHOPPER` and `REFUND_RECEIVED` for states Adyen never notifies;
  payu-like tokens are `status/unmappedstatus`.
- Every emulated body keeps the sandbox event id as top-level `id` (the dedupe key); sandbox-only
  fields travel in the family's metadata field; signatures, ids and pages stay sandbox (not
  branding). `ParseWebhook` picks the shape from the body, not the profile, so plain webhooks
  queued before a profile change still parse.
- An unknown `emulate` is rejected on connection create/update (manifest enum including `""`)
  and by `ValidateCredentials`; a stored legacy value is ignored at runtime with a warning (other
  profile settings kept). The scenario harness exposes `attempts.N.provider_status_raw`,
  `refund.provider_status_raw` and `observations_include` (`source:raw`).
- Magic 09 (429) fails over like a 503.
- Scenario files may carry `tags: [fast]` (the per-PR set) and `gap: <reason>` (skipped with the
  reason). `PAYMESH_TEST_FULL=1` runs every file (nightly, 12 §12.4).

**Test infrastructure**

- `PAYMESH_TEST_FULL=1` switches heavy tests to the spec's sizes: 1M rows for TST-TEN-007 and
  the invariants dataset, 10k property runs for TST-FOV-014 and TST-RTE-009, 10k decisions for
  the routing replay, and real-time waits in the chaos tests.
- The chaos tests (`test/chaos`, `make test-chaos`) need a superuser test DSN and take about
  5 min. TST-OPS-006 emulates "N-2" by migrating to all but the last two migrations, because
  this is the first release.

### 10.13 Production readiness (phase 5)

Phase 5 closes the 17 phase 12 items that can be done without outside parties.

**Sandbox in a real browser**

- The simulator pages (`/sandbox/...`) send `Referrer-Policy: same-origin` instead of the
  server-wide `no-referrer`. Under `no-referrer`, browsers post a page's forms with
  `Origin: null` (Fetch "append a request Origin header"), which `sameOrigin` refuses, so
  **Approve** failed with 403 in every browser. The check itself is unchanged and still refuses
  `null` and foreign origins. `same-origin` sends no Referer to other sites, including the
  merchant return URL the action redirects to, and the page URL holds no client secret.
- In test mode the hosted checkout page links to the UPI simulator with **Open the sandbox
  simulator**. The link comes from the sandbox adapter's `app_specific_urls.sandbox` and only its
  path is rendered (`/sandbox/upi/sbx_<kind>_<hex>`), so it always stays on PayMesh's own origin;
  any other host, query, credentials or path is dropped, and live mode never shows it. Http(s)
  links are still never rendered as UPI app buttons.
- `e2e/sandbox-simulator.spec.ts` no longer expects a failure. It clicks **Approve** in Chromium
  from the simulator page and from the hosted checkout page, checks the 303 to
  `/checkout/return/att_...` and the onward request to the merchant, and waits for `succeeded`.
  Without the header the same tests get 403.

**PHP and Java SDKs (13 §13.1)**

- The PHP (PHPUnit 11, PHP 8.5) and Java (JUnit 5, JDK 21, compiled with `--release 11`) suites
  now run. They already passed; checking the SDKs against 13.1 and the Node and Go SDKs found the
  differences below, each now covered by a test (PHP 42 → 84 tests, Java 39 → 86).
- Headers: `User-Agent: paymesh-php/<v>` / `paymesh-java/<v>` and `PayMesh-Client: php/<v>` /
  `java/<v>`, as in Node, Go and Python. No runtime version is sent.
- Retries: any transport failure (Java `IOException`, timeouts included; PHP any PSR-18
  `ClientExceptionInterface`, because Guzzle reports some resets as a plain client exception),
  409 `idempotency_request_in_progress`, 429 and 5xx; at most 2 retries with the same key and
  body; full-jitter backoff (0.5 s base, 8 s cap). `Retry-After` is honoured from 0 to 60 s;
  a larger or malformed value falls back to the backoff instead of blocking for a minute.
- Timeouts are per attempt: 10 s for GET, 30 s otherwise, overridable per request. In Java the
  deadline covers the whole exchange (`sendAsync` + `get(timeout)`), because `HttpRequest.timeout`
  stops at the response headers and a stalled body blocked the call indefinitely. In PHP they go
  through `TimeoutAwareClientInterface`, with Guzzle 7 wrapped by `GuzzleClient`.
- 402 raises `PaymentException` (a subclass of `ApiException`). A 2xx body that is not JSON raises
  `ApiException` with code `invalid_response` instead of returning an empty object.
- A trailing `/v1` in the base URL is accepted, `PayMesh-Tenant` can be set per client and per
  request, and PHP PUT/PATCH without parameters send `{}` like the other SDKs.
- Webhook tests in both suites verify signatures produced by the server's own signer
  (`internal/webhooks`), including two-secret rotation and the ±300 s tolerance.
- composer.json requires `psr/http-factory ^1.1` (and `nyholm/psr7 ^1.8.3` for tests): 1.0.0
  emits deprecations on PHP 8.4 and later.

**Shared, configurable rate limits.** See the rate-limit bullets in §10.8: limit values are now
settings, and `PAYMESH_RATE_LIMIT_STORE=postgres` makes them hold across API replicas.

**Documentation checked against the code**

- `tools/docscheck` runs in `go test ./...` and fails, with file:line, when the Markdown docs
  (spec excluded), the Help page or the PDF source name a relative link or anchor that does not
  exist, a `PAYMESH_*` variable the code does not read (or a variable `internal/config` reads
  that `docs/reference/configuration.md` does not document), a `paymesh` command or subcommand
  the CLI does not have, or an event type outside `webhooks.EventTypes`. It also requires the
  event schemas index, the OpenAPI `EventType` enum and the OpenAPI webhooks to list exactly
  `webhooks.EventTypes`. Sources of truth are read from the Go AST, not copied lists.
- Fixes it led to: the sample env file no longer sets `PAYMESH_HTTP_ADDR`; `paymesh doctor` is
  described by its real checks; `routing validate` takes a policy id; upgrades use
  `PAYMESH_IMAGE`; Redis and RabbitMQ are described as unused everywhere; the CLI `trigger` uses
  `payment.requires_action` (the old key named no real event); `dispute.evidence_due_soon`,
  which the disputes job already emitted, is in the catalogue, the schemas, OpenAPI, the SDK
  type lists and the dashboard's event picker; seven emitted error codes got reference pages.
- A rejected mandate revocation answered with the code `provider_error`, which was not in
  `apierr.Catalogue`, so it was served as a retryable 500. It is now `provider_rejected` (422,
  `provider_error` type, not retryable, so SDKs do not resend it), with a reference page.
  `TestErrorCodes` (docscheck) requires every code passed as a literal to `apierr.New` or
  `apierr.Param` to be in the catalogue, in the OpenAPI `ErrorCode` enum and in
  `docs/reference/errors/`; the enum gained the eight emitted codes it lacked.

### 10.14 Security hardening (phase 6)

Phase 6 reviewed the code against OWASP ASVS 4.0.3 Level 2 (REQ-SEC-001) and extended fuzzing
(REQ-SEC-006). Four reviewers proved each finding with a test or a run against a live instance;
every confirmed finding was fixed with a regression test. The checklist, the findings and the
requirements still open are in [the ASVS checklist](../security/asvs-l2.md). Migrations 0010 to
0015 belong to this phase.

**Request handling**

- A non-empty `/v1` body must have a JSON media type (`application/json` or `+json`), otherwise
  `415 unsupported_media_type`. Only the upload route (`POST /v1/admin/files`) takes multipart.
  The card-number filter (REQ-PCI-001) scans every other body whatever its type, so a
  `text/plain` body no longer slips past it.
- `\u0000` in a JSON string is `400 invalid_request`, and a PostgreSQL "cannot store this text"
  error (SQLSTATE 22021, 22P05) maps to `400` instead of a retryable `500`.
- A request body must arrive within 30 s (2 minutes for the streamed upload), set with
  `http.ResponseController.SetReadDeadline`; a slow client is cut off, not held.
- Login, logout and invitation acceptance (`RoutePolicy.SameOrigin`) refuse cross-site requests:
  `Sec-Fetch-Site: same-site` or `cross-site` is refused and `same-origin` or `none` accepted;
  without it, an `Origin` that is not this server is refused. `Origin: null` passes, because
  pages under `Referrer-Policy: no-referrer` send it on same-origin posts; the JSON-only rule
  already stops a cross-site form there.
- Public pages are limited per client address (a /64 for IPv6, mapped IPv4 unwrapped, after
  `PAYMESH_TRUSTED_PROXIES`) and per object, in the store `PAYMESH_RATE_LIMIT_STORE` selects
  (scope `public`). A refusal is `429 rate_limited` with `Retry-After`.

  | Route | Per address | Per object |
  |---|---|---|
  | `POST /pay/{token}` | 10/min, burst 20 | token: 1/s, burst 30 |
  | `GET /checkout/return/{attempt_id}` | 1/s, burst 30 | attempt: one per 5 s, burst 5 |
  | `POST /checkout/{cs_id}/pay` | 1/s, burst 20 | — |
  | `GET /pay/{token}`, `GET /checkout/{cs_id}`, `GET /checkout/pay/{payment_id}` | 5/s, burst 60 | — |
  | `GET /checkout/pay/{payment_id}/status` | 10/s, burst 100 | — |
  | `POST /hooks/{provider_code}/{connection_id}` | — | connection: 100/s, burst 1000 |

- Uploads: the type is sniffed from the content and the declared type ignored. Dispute evidence
  must be PDF, PNG or JPEG; reconciliation reports must be text and are stored as `text/csv`.
  `files.Service.Scan` is a hook that runs before storage (no scanner ships). Each environment
  may keep 50 000 unexpired uploads and 5 GiB (`413 payload_too_large`); concurrent uploads can
  overshoot by the files in flight.
- Merchant webhook SSRF filter: IPv4-compatible IPv6 (`::/96`, except `::` and `::1`), Teredo
  (`2001::/32`) and the local-use NAT64 prefix (`64:ff9b:1::/48`, unwrapped like
  `64:ff9b::/96`) are blocked too.

**Dashboard accounts and sessions**

- One failure counter per account covers every check: password and TOTP at sign-in, password
  and code at re-authentication, the current password at a password change and the code at MFA
  enable. Ten failures lock the account for 15 minutes. An empty code at re-authentication is
  `mfa_required` and is not counted.
- Every failure path runs a dummy Argon2id verification, so timing does not reveal whether an
  address has an account.
- New passwords (`internal/auth/policy.go`): 12 to 128 characters, no composition rules; refused
  when they are one short sequence repeated, contain "paymesh" or the e-mail address, consist of
  the letters of the e-mail's local part (repeated or not), or match the embedded list of common
  passwords (compared in lower case,
  also without trailing digits and symbols and with common substitutions undone). With
  `PAYMESH_PASSWORD_BREACH_CHECK=hibp` they are also looked up in the Have I Been Pwned range API
  (5-character SHA-1 prefix, `Add-Padding: true`, 3 s timeout, fails open with a warning).
  The policy applies to password changes, invitations that set a password, and `paymesh init`.
- Peppered password hashes (`internal/auth/password.go`):
  `$argon2id-hmac1$v=19$m=65536,t=3,p=2$<salt>$<mac>`, where mac is HMAC-SHA256 over the
  Argon2id output under HMAC-SHA256(pepper, "paymesh-password-v1"). Argon2id keeps the
  REQ-SEC-004 parameters. A legacy `$argon2id$` hash still verifies and is rewritten in the new
  format at the next sign-in, re-authentication or invitation acceptance. Without
  `PAYMESH_SECRET_PEPPER` (development) new hashes stay in the legacy format, so setting a real
  pepper later locks nobody out. Changing the pepper invalidates every peppered password.
- Sessions end after `PAYMESH_SESSION_IDLE_TIMEOUT` (default 30 min, at least 5 min) without a
  request or `PAYMESH_SESSION_MAX_AGE` (default 12 h, 15 min to 720 h) after sign-in. Over HTTPS
  the cookie is `__Host-paymesh_session`; the old name is cleared, so HTTPS sessions from before
  the upgrade end once. A session works only while its user is an active member of an active
  tenant; sign-in opens the oldest active membership.
- Invitations are bound to one user, tenant and role. A token sets a password only on a
  never-activated account created by its own tenant; joining an existing account needs that
  account's current password (and TOTP code when MFA is on). Wrong passwords count against the
  token (5 attempts) and the account lockout. Inviting an existing address answers exactly like
  a new one and adds no membership until the user accepts. Accepting deletes the tenant's other
  unused tokens for that user.
- Audit events: `user.login_failed` (reason `bad_credentials`, `locked`, `mfa_failed` or
  `tenant_inactive`; an unknown address is recorded as an HMAC), `user.locked`,
  `user.reauth_failed`, `user.mfa_failed`, `user.session_revoked`.
- Dashboard: password fields have a Show/Hide toggle, new passwords a strength meter, and
  Settings → Security lists active sessions with an End action.

**API keys and refund limits**

- Key and request-log statements filter on environment themselves instead of relying on RLS,
  and the test hook rejects statements on `api_keys` and `request_logs` that omit it.
- A key can be rolled once (`409 state_transition_invalid` after that); the old key's expiry can
  only shrink.
- Refund limits are rolling 24-hour totals (see the support refunds bullet in 10.12).

**Provider webhooks and the payment flow**

- Dedupe keys come only from signed content: Razorpay a hash of the signed body (its signed
  `created_at` is the event time), Cashfree a body hash, PayU a hash of the verified reverse
  hash (never `mihpayid` or `bank_ref_num`), Adyen `pspReference:eventCode:success` (a
  notification with more than one item is refused). Keys are kept as tombstones
  (`inbound_webhook_tombstones`, migration 0012) for max(400 days, the inbound retention); a
  webhook whose signed time is older than that is acknowledged and dropped.
- A callback in the same state never replaces a stored provider payment ID, order ID, UTR, RRN
  or ARN; a different value triggers an inquiry. A success without a provider ID is inquired.
  A PayU refund without a stored provider ID resolves it through `verify_payment`.
- The return landing skips terminal attempts and paces inquiries per payment (per process).
- Hosted pages send `Strict-Transport-Security: max-age=63072000; includeSubDomains`.

**Personal data**

`DELETE /v1/customers/{id}` anonymises the customer, blanks the display value of blocklist
entries matching its identifiers and writes the audit event in one transaction, then erases the
copies in batches of 200 (detached from the
request, at most 10 minutes; repeating the DELETE resumes). Creating a payment, a checkout
session or a mandate for a customer takes a share lock on the customer row, so an erasure
either waits for it and then erases what it wrote, or runs first and the create is refused.

| Copy of personal data | Protection | On erasure |
|---|---|---|
| `customers` | Encrypted fields, lookup hashes | Cleared; tokens detached; sticky routes dropped |
| `payments.details_enc` (customer, billing, shipping, browser, IP, VPA) | Tenant DEK | Scrubbed and re-encrypted under the same AAD |
| `checkout_sessions.customer_enc` | Tenant DEK | Cleared |
| `idempotency_records` responses | Tenant DEK (`response_enc`); secrets removed | Rewritten without the data |
| `request_logs.ip` | Clear, 7 days | Browser IPs nulled; merchant-server IPs kept |
| Mandate set-up operation payloads (VPA) | Tenant DEK | Scrubbed |
| `blocklist_entries` email, phone, VPA | Keyed hash + mask | Display value blanked; hash kept, so blocks still work |
| Exports | Tenant DEK, 7 days | Kept until they expire |
| Dispute evidence, provider-side data | Tenant DEK / provider | Kept |

Reading unmasked personal data (`expand[]=customer_pii`) writes a `customer.pii_read` audit event
in the same transaction and fails closed.

**Audit log**

- Each row carries a MAC: `0x01 | key version | HMAC-SHA256(audit key, "paymesh-audit-mac-v1"
  0 version seq hash)`. The audit key is 256 random bits wrapped by the KEK in `audit_keys`
  (migration 0011; DELETE and TRUNCATE refused by a trigger), so database access alone cannot
  sign a rewritten row. `buildKEK` registers the KEK (`audit.UseKEK`); `paymesh keys rewrap`
  re-wraps audit keys; a process that should sign fails closed instead of writing unsigned rows.
- Verify checks links, hashes, MACs and gaps, and reports MAC-checked, legacy and unsigned rows.
  If an audit key is lost, Write creates the next version and Verify fails on rows of the lost
  version.
- Deleting the newest rows leaves a valid shorter chain, so it is caught against an anchor kept
  outside the database: `paymesh audit anchor` prints one, `paymesh audit verify --anchor`
  checks it, and the hourly `audit.anchor` job logs `audit anchor` (sequence, hash and MAC
  prefixes) for the log pipeline to keep.

**Deployment and supply chain**

- Two database roles: the owner runs migrations; PayMesh runs as an application role without
  CREATE, superuser or `BYPASSRLS`, which cannot change the audit tables
  ([database roles](../operations/database-roles.md)). Compose (`db-roles` service), Helm and
  systemd use separate migration DSNs. Because PostgreSQL checks CREATE on the schema even for
  `CREATE TABLE IF NOT EXISTS`, the migrator looks `schema_migrations` up first.
- `paymesh doctor` fails on a superuser or `BYPASSRLS` role, a published pepper, a plain-HTTP
  Vault address and an audit key the KEK cannot unwrap. It warns when the role owns the tables,
  when a remote database connection does not verify the server certificate, and when the
  metrics token is unset. `serve` logs the role and TLS problems once at startup but starts.
- `PAYMESH_METRICS_TOKEN` protects `/metrics` on api and worker processes (workers now serve it).
  The Helm ingress sends `/metrics` and `/health/details` to an endpoint-less service.
- Production refuses the peppers published in this repository (`publishedPeppers`;
  `TestPublishedPeppersAreDenied` fails when a new example pepper appears anywhere without being
  added) and a Vault Transit address that is not `https` unless the host is loopback.
- The shipped Caddy and nginx configurations add security headers only when PayMesh did not set
  them, and drop client secrets, page tokens, contact values and the Authorization, Cookie,
  PayMesh-Client-Secret and Referer headers from access logs.
- CI pins every action by commit SHA (slsa-github-generator by tag, as it requires), the
  Dockerfile pins base images by digest, an `npm-audit` job covers web/dashboard, web/checkout
  and sdks/node, and Dependabot watches actions, Go modules, npm and Docker. Trivy is pinned to
  trivy-action v0.35.0 and trivy v0.69.3 (see GHSA-69fq-xp46-6x23 before moving either).
- `make compose-up` generates the pepper and both database passwords when it creates `.env`.

**Fuzzing (REQ-SEC-006).** Fifteen targets: JSON decoding (`FuzzDecodeBytes`, now with NUL seeds
and the invariant that an accepted string holds no NUL), the multipart form parser, the routing
policy parser, the reconciliation CSV parser, every adapter's webhook parser, and money and
`Retry-After` parsing in the adapter SDK. The nightly workflow discovers them and runs each for
30 minutes; `make fuzz` runs them locally.

**Changes clients and operators notice**

- API bodies must be JSON (`415`), and NUL in strings is refused (`400`).
- An Idempotency-Key retry must repeat the query string too.
- Test-mode keys cannot manage users or the tenant; only owners and admins create secret keys.
  A key can be rolled once.
- Dashboard sessions are shorter, HTTPS sessions from before the upgrade end once, and a locked
  account gets `429` on re-authentication.
- Production refuses the published example peppers and a plain-HTTP Vault address; changing the
  pepper invalidates API keys and peppered passwords.
- Compose needs `POSTGRES_APP_PASSWORD` and one `docker compose down` (fixed subnet); the
  Dockerfile no longer takes `GO_VERSION` or `NODE_VERSION`.
- Blocklist entries' `value` is deprecated (use `value_masked`); Adyen notifications with more
  than one item are refused.

### 10.15 Account security and notifications

Migration 0016. Closes the ASVS L2 findings that need code rather than an operator.

- **E-mail** (`internal/notify`): the change and its message commit together as a `notify.email`
  job whose payload is sealed with `vault.SealGlobal`, so a database reader cannot use a queued
  reset link. An address that cannot receive mail never blocks a security change.
- **Second factors**: `users.mfa_enabled` means "has an authenticator app or a security key".
  Sign-in, re-authentication, invitation acceptance and password reset take one of `totp_code`,
  `recovery_code` and `webauthn`. Changing factors needs a recent re-authentication done with the
  factor. Ten recovery codes are created with the first factor and stored hashed.
- **WebAuthn** (`internal/webauthn`): standard library only; ES256, EdDSA and RS256. Challenges are
  deleted before verification, so each works once, also after a failure. A signature counter that
  does not increase is refused.
- **Password reset**: the request only queues a job, so its answer and timing do not depend on the
  account. Links last 30 minutes, at most one is e-mailed every two minutes per account, and a
  reset never replaces the second factor. It ends every session and forgets known browsers.
- **Gates** (`sessionGate`): a generated owner password must be changed first; then a tenant's
  `require_mfa` (`off`, `admins`, `all`) must be met. API keys are not affected. Only an owner
  whose session verified a factor can change the setting, in either direction.
- **Pepper rotation, database TLS, Adyen script integrity**:
  [rotating the secret pepper](../operations/pepper-rotation.md),
  [database roles](../operations/database-roles.md#tls-to-postgresql).

**Changes clients and operators notice**

- `POST /v1/auth/mfa/enable` answers `200` (it may carry recovery codes) instead of `204`.
- Production refuses a remote database connection that does not verify the server certificate,
  unless `PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false`.
- With e-mail on, live payment links with `customer_notify.email` are sent to the customer, at
  most 500 an hour per tenant.

### 10.16 Abuse detection, checkout secrets and data lifecycle

Migrations 0017 and 0018.

- **Refused access** (`internal/api/denials.go`): audited as `access.denied` {route, code, count,
  reason?, since?} in the caller's own tenant. Writing is asynchronous; repeats are aggregated.
- **Refund bursts** (`internal/anomaly`): a job compares the last hour with the busy hours of the
  previous 28 days, by count and by value per currency, and writes `security.refund_burst`. Live
  bursts are e-mailed to the owners.
- **Reused TOTP codes** are audited with reason `totp_reused` and e-mailed to the account.
- **Lockout per browser**: wrong passwords from elsewhere no longer lock out a browser the user
  signed in from before; it has its own counter (`user_known_devices`).
- **Checkout secrets** (`internal/checkout/access.go`): the page moves the secret from the URL to a
  cookie limited to that page. One extra redirect tests for cookies, so browsers without them
  still pay. The cookie only opens the page: a payment needs the secret in the form body or header.
- **Return domains** (`return_url_domains`): checked at creation and again before a redirect. A
  domain removed later never blocks a payment; the customer sees PayMesh's result page.
- **Upload scanning** (`internal/files/clamav.go`): fails closed. An infected file is audited as
  `file.rejected`.
- **Customer retention** (`internal/retention`): the daily `retention.customers` job erases
  inactive customers with the code of `DELETE /v1/customers/{id}`, then the personal data of old
  payments without a customer (`payments.guest_erased_at`, audited as
  `payments.personal_data_erased`). A change of the period waits 24 hours. Each customer is checked
  again with its row and saved methods locked. `customers.erase_copies` completes an interrupted
  erasure.
- **Re-encryption** after a key rotation keeps `updated_at` (`db.KeepUpdatedAt`), because retention
  counts from it, and is a compare-and-set, so it cannot bring back erased data.
- **Metrics**: every name in `internal/metrics/names.go` is exported (before, most had no samples,
  so their alerts could not fire). State changes are counted through `db.AfterCommit`;
  `internal/backlog` samples the database gauges every 15 s. `tools/docscheck` fails when a metric
  is never registered or a rule uses a label it does not have.
- **Text rules** (`internal/httpx`): strings must be valid UTF-8 without control characters (tab
  and line breaks are allowed), bidirectional overrides or noncharacters.

**Changes clients and operators notice**

- Production refuses to start as a superuser or `BYPASSRLS` database role, unless
  `PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE=false`.
- JSON strings with the characters above answer `400`.
- Alerts that were silent can now fire. A Helm installation that scales workers on queue length
  needs the new prometheus-adapter query `sum(max by (kind) (paymesh_jobs_pending))`.
- Migration 0018 blocks writes to `payments` while it builds indexes; large installations can build
  them first ([upgrading](../guides/upgrading.md#migrations-that-build-indexes)).
- Custom proxies must allow 1100 KiB on `/v1/admin/files` (the shipped ones refused uploads above
  256 KiB), must not cache checkout pages, and must not log `Location` and `Set-Cookie`.

### 10.17 Contract audit, first-run walkthrough and performance

Migrations 0019 to 0021. Measured results: [performance](../operations/performance.md).

**Performance**

- **Routing counters** (`internal/payments/counters.go`): every payment updated the same
  `routing_counters` row, so payments waited for each other's provider call. Each attempt now adds
  to one of 64 rows in `routing_counter_shards`, as the last write of its transaction; readers sum
  both tables. Retention deletes counters after 7 days.
- **Wake-ups** (`db.Wake`): `NOTIFY` inside a transaction takes a database-wide lock at commit. It
  is now sent after the commit and repeats are merged. A lost wake-up costs one poll interval.
- **Connection pool** (`internal/db/acquire.go`): in `all` mode jobs use at most half the pool.
  When requests wait 2 s or longer for a connection, `/v1/*` answers `503 service_unavailable`
  with `Retry-After: 1` before doing anything. Health checks, provider webhooks and payment pages
  are always served. `PAYMESH_DATABASE_MAX_CONNS` must be at least 4.
- **Fewer round trips** (`internal/db/tx.go`): `BEGIN` and the tenant scope go out with the first
  statement of a transaction. Writes whose result nobody needs are queued with `db.Later` and go
  out with the next statement or with `COMMIT`. A queued write that fails makes the transaction
  fail, even when the caller ignored the error. A transaction without statements sends nothing.
- **Event delivery**: endpoints take turns, one that keeps failing gets two deliveries at a time,
  and the pumps and the job runner continue at once while work is left.
- **Matching provider events** (`payments.AttemptsByReference`): one index lookup per reference. The
  earlier `OR` condition read all attempts of a connection that was newer than the table's
  statistics, so each webhook got slower as the connection grew.
- **Large tables**: a payment ID carries its creation time, so lookups read one monthly partition
  first. Search, timeline and list queries use the indexes of migration 0021.

**Contract audit**

- `internal/contract` validates API responses and events against `openapi.yaml` and the event
  schemas in the Go tests.
- Request logs hold metadata only; `request_log_bodies: true` is refused.
- `connection.health_changed`: any replica may report a worse state. A better one comes from the
  replica that reported last, or from any after it was silent for a minute. Half-open breakers and
  manual overrides are not announced.
- `connection.credentials_invalid` is also sent when a live payment creation is refused; a success
  clears it after 10 minutes.
- `settlement.reported` is sent when a settlement is first seen and when its status changes. The
  `stl_` ID is a hash of the provider's reference.
- `browser_info` sent by a checkout browser never supplies the IP address or country to risk rules.
  `customer.segment` is the customer metadata key `segment`.
- `maintenance.partitions` keeps payment partitions three months ahead through the
  `SECURITY DEFINER` function `pm_create_payment_partitions`. Velocity counters are kept 48 hours.

**First-run walkthrough**

- `sandbox start` supplies local defaults only where the environment and the configuration file set
  nothing. The sandbox connection it creates has weak idempotency, so failover tests behave like a
  real provider.
- The CLI reads `PAYMESH_API_KEY`, then `PAYMESH_SECRET_KEY`. Wrong usage exits with status 2.
  `listen` stops on a 4xx answer other than 408 and 429.
- `invite_emailed` is true only when the mailer really sends.
- `tools/docscheck/samples_test.go` keeps the documented samples runnable more than once.

### 10.18 Provider audit and saved cards

Migration 0022. The six adapters were checked against the providers' documentation on 2026-12-08;
each README lists the sources and what only an account can confirm. Stripe, Adyen and Cashfree
requests were also validated against the official OpenAPI files. No provider account was used.

**Core**

- **A refused resend keeps the outcome unknown** (`failover.AfterUncertainSend`). Before, a timeout
  followed by a refused connection counted as "not processed", and failover could charge the
  customer at a second provider. Captures, voids and mandates follow the same rule.
- **P26, `failed` → `authorized`**, is not in the spec's table. It covers manual capture when the
  first card is declined on the provider's page and the next one is accepted.
- **Amounts above the payment's amount are capped** in `mergeObservation`: some providers add the
  fee the customer pays, which broke the `amount_captured <= amount` check.
- **Providers return customers to `/checkout/return/{attempt_id}/done`** (GET and POST: PayU posts
  a form, which is not read). The old path still answers GET for payments already under way.
- **Hosted pages send `Referrer-Policy: strict-origin`.**

**Saved methods (contract 2.2)**

- `payment_method_tokens.provider_customer_id` holds the provider's customer record. Only active
  methods are looked up for the next save, so detaching the last one starts a new record.
- `payment_method.remove` (`internal/payments/saved.go`) removes a detached method at the provider
  and then deletes the stored token. Its last attempt deletes the token even when the provider
  refuses, and `provider_removed_at` stays empty.
- Erasing a customer also deletes the provider's customer record, including the record of methods
  detached earlier. A method the provider saves for a customer erased meanwhile is removed again.
- `setup_future_usage` with another method than a card is refused; it used to save nothing.

**PhonePe** was rewritten for Standard Checkout v2. Its webhook authentication does not cover the
body, so `ParseWebhook` takes only the event and the reference from it and asks the status API.

### 10.19 Money outcomes after a payment is final

Migration 0023, adapter contract 2.3.

- **Failed captures** (`internal/payments/outcomes.go`). A refused asynchronous capture now ends its
  operation; before, it stayed in progress and blocked every further capture. A capture the provider
  takes back (`PaymentObservation.CaptureFailed`) sets `payments.capture_failed_at` and leaves the
  status alone, because refunds, disputes and settlements depend on `succeeded`. An older success
  delivered late does not clear it.
- **Duplicates of one provider order** are found after the first success too, and the first payment
  stays the attempt's own whatever order the provider lists them in. `refunds.provider_payment_id`
  marks a refund of a duplicate; such refunds are outside the payment's totals (also in
  `paymesh verify`).
- **Declined pages are closed** before the customer is sent elsewhere (`CloseDeclined`): once per
  attempt, at most 5 seconds, best effort. A page that cannot be closed is looked up; a paid one
  becomes a late success.
- **A queued attempt of a settled payment is not sent.** Before, a late success between the failover
  decision and the send did not stop the second charge.
- **Live tests** (`adapters/sdk/testkit/live.go`) are ready for all six providers. They have not run
  against an account.

### 10.20 Alerts and payment links in the dashboard

Migration 0024.

- **`internal/alerts`** evaluates all rules in one job a minute (spec 14 §14.3.3). A rule is a query
  that returns everything wrong now; the `alerts` table remembers what was already sent. An alert
  ends after 10 minutes unseen, so a flapping breaker does not send pairs of messages.
- **Floors** (200 finished attempts, 3 unknown outcomes) are additions to the spec's thresholds: a
  handful of payments must not raise an alert.
- **Channel URLs are secrets** (a Slack URL lets anyone post), stored in the vault under owner type
  `alert_channel`. The API returns only the host.
- **Owners are the default receivers** in live, so a new account is not silent.
- **Payment link e-mails** are counted by `payment_links.emailed_at`: one an hour for each link and
  500 an hour per tenant, for creating and sending again together.
- **A second checkout session for an order** closes the declined page of the first
  (`earlierCheckout`). The API refuses to reuse an `order_id` for payments made without checkout.

### 10.21 Connection check

Migration 0025.

- **Proofs are recorded as they happen** (`internal/payments/checks.go`), after the payment's
  transaction commits, so a failure cannot touch the payment. Searching for them later would read
  all attempts of a busy connection. Each replica remembers what is stored per `config_version`, so
  normal traffic costs no query.
- **`setup_changed_at`** rejects proofs of attempts and refunds started before the credentials or
  settings changed. The insert takes a share lock on the connection, so it cannot race a rotation.
- **A test payment** is a checkout session with `connection_id`. Its payment carries
  `routing_override.test`, which lets it use a `disabled_for_new_payments` connection. The API
  refuses the field.
- **Manual and reconciliation results prove nothing**, nor does a refund the provider made itself. A
  refund that is `processing` counts: live refunds can take days to settle.

### 10.22 Payouts

Migration 0026. Adapter contract 2.4: `Settlement.Items` and `ItemsIncluded`, for providers that send
a payout together with its transactions.

- **`settlements` holds one row per payout.** Its ID is a hash of the connection and the
  provider's ID, so every source and run finds the same row. The sums come from one source only:
  the provider's own list if there is one, otherwise the file.
- **`state` is PayMesh's word** (`in_transit`, `paid`, `failed`, `unknown`); `status` stays the
  provider's. Each run reads 7 days further back, because a paid payout can still fail.
- **PayU lists no transactions**, so its payments are reconciled from the payouts. One that is in no
  payout yet is waiting, not missing.
- **The bank check is a note by a person.** It changes no payment or payout state, is audited
  and ends the `payout_failed` alert.
- **`settlement_days`, `recon_fee_tolerance` and `recon_fee_tolerance_bps`** are core settings. Before,
  the API refused them, so they could not be set.
- **Stripe** lists the payout itself among its transactions. That entry is skipped.

### 10.23 Dispute answers

No migration: the evidence is the JSON in `disputes.evidence`. Adapter contract 2.5: `DisputeAccepter`,
`DisputeLister`, `EvidenceFile.Type`, `DisputeCaps.Rules`.

- **Nothing looks sent that was not.** A provider without an API answers `capability_not_supported`;
  `handled_externally: true` records that the merchant answered in the provider's dashboard.
- **An answer is claimed before it is sent** (`submission_pending_since`, `accept_pending_since`), so two
  requests never both reach the provider. A refusal releases the claim. Anything else keeps it until
  the sync job has asked the provider, at least 90 seconds after the request.
- **Providers report an accepted dispute as lost.** It becomes `accepted` if PayMesh was accepting it.
- **`under_review` goes back to `needs_response`** when the provider wants more evidence, but only on news
  that is newer than the dispute: webhooks arrive out of order. The sent evidence becomes a draft.
- **A poll job** runs every 6 hours and starts a list job for each connection that can list
  disputes (30 days back). Disputes of payments PayMesh did not make are skipped.
- **Cashfree** sends deadlines without a time zone. They are read as India time, which is earlier than
  UTC. Its dispute is final only once `resolved_at` is set [Unverified].

### 10.24 Provider checkouts on the hosted page, recurring payments

Migration 0027. Adapter contract 2.6: see its changelog in `adapters/sdk/contract.go`.

- **The provider's checkout runs on its own page** (`/checkout/.../provider/open`). Only there does the
  CSP allow the provider's hosts and inline styles. The client secret is not in that page.
- **Mandates have an approval page** (`/checkout/mandate/{id}`) with the terms. It shares the template,
  token and cookie rules of the payment pages. What the browser brings back is not read; PayMesh asks
  the provider.
- **The provider's mandate ID can change**: at Stripe it is the Checkout Session until the customer
  approves, then the PaymentMethod.
- **A pause belongs to who made it** (`paused_by_merchant`). The provider saying "active" does not end the
  merchant's pause, and the merchant cannot end the customer's.
- **Revocation can take time.** `revoke_requested_at` blocks debits until the provider confirms it.
- **Razorpay** has no way to look up a lost debit by key, so debits are never resent; a debit order without
  a payment after 15 minutes has failed. The INR 1 of the approval is an adjustment in reconciliation.
- **Cashfree** mandates are `ON_DEMAND` plans, so its own schedule never charges the customer.
- **Stripe** cannot debit Indian cards this way, so it is not offered for INR.

### 10.25 Subscriptions

Migration 0028, package `internal/subscriptions`.

- **Subscriptions sit on top of mandates.** The payment engine does not know them; it calls `DebitHook` and
  `MandateHook` in the transaction that changes a payment or mandate.
- **One debit for each attempt.** The row in `subscription_debits` is written before the request, with the
  order ID `{charge_id}-{attempt}`. That ID is used once (`OrderOnce`) even if the tenant allows
  repeated order IDs. After a crash the same row is sent again and finds the first payment.
- **Unknown results are never repeated** (`outcome_uncertain`). The charge is `unpaid` until the result
  arrives or the merchant decides.
- **The sweep runs every 15 seconds** and queues one job for each subscription that is due. The job locks the
  subscription, so concurrent workers send one debit.
- **UPI bank cycles** (`bank_cycles`): one successful debit in each calendar cycle and none on its last day,
  from Razorpay's documentation [Unverified with a real account].
- **No scope of its own.** A key that can debit mandates can bill subscriptions.

### 10.26 Pay links of failed subscription charges

Migration 0029, `internal/subscriptions/pay.go` and `internal/checkout/charge.go`.

- **A normal checkout session.** `/pay/{token}` opens a session with the order ID `{charge_id}-pay`, used once
  (`OrderOnce`), so two open tabs cannot both pay.
- **Never a debit and a customer payment together.** The customer's payment is linked to its session under the
  subscription's row lock before it is sent (`ClaimCharge`). A retry looks for such a payment under the same
  lock, and waits 10 minutes if there is one.
- **Lock order:** payment, checkout session, subscription. Billing locks mandate, then subscription, and
  reads payments without a lock.
- **`first_payment` is not supported by any adapter.** Razorpay and Cashfree do not document whether the
  approval payment can be the first instalment, or whether it uses up the month's UPI debit.

### 10.27 Recurring payments at PhonePe and Adyen

No migration. Adapter contract 2.7 (`MandateCaps.MaxAmount`).

- **PhonePe** subscriptions are `ON_DEMAND` and `VARIABLE`; the core enforces the terms. A debit is one order with
  `autoDebit`: PhonePe notifies, debits a day later and tries again itself, so PayMesh sends nothing twice. Only
  the order's own state counts, never a single try. `EXPIRED` is undocumented and stays unknown.
- **Adyen** stores the card in a zero-value hosted session. The `shopperReference` is the mandate ID, so one
  mandate has one token. The token is always read with `GET /storedPaymentMethods`, because webhooks do not
  sign it. A missing token does not end an active mandate: the connection may have changed accounts.
- **Adyen Auto Rescue:** a refusal with `retry.rescueScheduled` is `processing`, not failed, or a subscription
  retry could charge twice.
- **PayU was left out on purpose.** `si_transaction` has two documented contracts and no documented choice between
  them, a resend with the same `txnid` is undefined, and the signed callback does not cover whether a
  mandate exists (`payment_source`).

### 10.28 Approvals that can be started again

Migration 0030 (`mandates.approve_by`), `internal/payments/approval.go`.

- **An ended set-up is not the end of the mandate.** Until `approve_by` it stays `requires_customer_action`
  without a next action ("idle"). `POST /checkout/mandate/{id}/start` then starts a new set-up.
- **Every set-up has its own provider reference.** Providers refuse a known one, and late answers or
  webhooks about an old set-up cannot change the new one.
- **Never two reachable set-ups.** A new one starts only when the provider said the last one ended, or its
  answer was lost and nobody has the address of its page.
- **At most 20 set-ups**, and one a minute while a request is unanswered: whoever has the link can start them.
- **A withdrawn approval** (`revoke_requested_at`) that the customer still completes is revoked by the engine.

### 10.29 The customer's subscription page

No migration. `internal/checkout/subscription.go` and `internal/subscriptions/manage.go`.

- **The link is the permission**: a keyed hash of the subscription ID, as on the other hosted pages. It does not
  expire, so the page shows no personal data. It is not in events or lists.
- **The form says what the page offered** (`how`: now or later). If the subscription changed meanwhile,
  nothing happens and the page shows the new state.
- **Only their own cancellation can be taken back** by customers (`requested_by_customer`).
- Audit entries have the actor `system` and the detail `by: customer`.

### 10.30 Receipts, and a review of recurring payments

No migration. Three independent reviews of 10.24 to 10.29; every finding has a test (`review_test.go`,
`mandates_test.go`).

- **A revocation is repeated until the provider has done it** (`revokeAgain`), ever more slowly, and blocks debits from
  the first request. A mandate approved after PayMesh gave it up is revoked, too.
- **A dead-lettered job keeps its unique key.** A cron that queues jobs by key must delete the dead one first.
- **A debit created but not confirmed** (crash) is confirmed by the next billing run (`ResumeCreate`).
- **Payments nobody reports on** (`manual_review`) end as `outcome_uncertain` charges (`GiveUp`, hourly).
- **Creates are tied to their Idempotency-Key** through the request context (`idempotency.Key`).
- **Receipt links** have their own token: it opens no other page. A receipt e-mail never stops a payment from being
  recorded.

### 10.31 A review of one-time payments

Migration 0031 (`locks`, `jobs.rerun_at`). Three independent reviews of the engine, checkout, webhooks, API, adapters
and reconciliation.

- **Locks are rows, not PostgreSQL session locks** (`db.TryLock`). A session lock keeps a pool connection during the
  provider call; as many customers as connections pressing Pay at once stopped the whole process.
- **Jobs:** a dead-lettered job starts over when its key is queued again (a sweeper waits 10 minutes). A job queued for
  later while it runs, also by itself, runs again (`rerun_at`).
- **Authorizations** (`internal/payments/authorization.go`): the payment ends with its authorization. One that arrives
  after the payment has ended, or beside another, is voided. An open capture or void is asked about for 7 days.
- **A refund given up as not found** can still succeed later. If it was repeated meanwhile, the alert `refunded_twice` says so (10.32).
- **"In progress" answers are never stored** for an Idempotency-Key.
- **Adapter contract 2.8:** `TxnRecord.BalanceCurrency`, for payments the provider converted.

### 10.32 A review of accounts, administration and the dashboard

Migrations 0032 (accounts) and 0033 (audit index, caps per currency, `draft_version`). Three independent reviews; most
findings have a test (`internal/api/accounts_review_test.go` for accounts).

- **Argon2id never runs in a transaction** and only a few times at once (`internal/auth/password.go`). The result counts
  under the account's lock, so guesses sent together cannot get past the lockout.
- **Nobody gets a key that can do more than they can**, by creating or rolling (`mayHandOut`). No wildcard grants
  `platform:act_as` or `tenant:dangerous`.
- **Sign-in limits:** a browser known to the account has its own budget; IPv6 clients count by /64.
- **An invitation may choose the password** of an account that was never activated once no other tenant's can.
- **Incidents** that only the merchant can solve go to the audit log (`incident` in `internal/payments`), which
  raises the alerts `refunded_twice` and `money_held`.
- **Adapter contract 2.9:** pages count unreadable records instead of failing. Ten or more with nothing readable on the
  page still fail the run: the provider changed its format.
- **Migrations** have no statement timeout and a 5 s lock timeout with retries. A replica is ready when the database is
  ahead of it.
- **Half-open and degraded connections** get about one payment per window (`Probe`), or they could never recover.
- **The dashboard** keeps the page when the session ends (hidden behind the sign-in dialog) and repeats the request with
  the same key. Links carry `?mode=…&account=…`.

### 10.33 Tax invoices

Migration 0034, packages `internal/invoices` and `internal/tax`, guide `docs/guides/invoices.md`.

- **Made by a job** (`payments.JobInvoice`), queued in the transaction that records the money: the payment's success
  (with `invoicing.automatic`) or a refund's. A refund of a payment without an issued invoice does nothing; issuing
  the invoice later credits the refunds made so far.
- **One invoice per payment.** The row is inserted as a draft with `ON CONFLICT DO NOTHING` and then locked, so two
  workers or a worker and the API cannot make two. Credit notes are made under the invoice's row lock.
- **Numbers without gaps.** `invoice_counters` gives out the next number in the transaction that issues the
  document; a rollback gives it back. The series holds the financial year (India: April to March) of the issue date
  in the account's time zone.
- **Issued documents never change**: a trigger refuses any change except `amount_credited` and the re-encryption of
  the buyer's details. They are kept when a customer is erased: tax law needs them. **[Legal review]**
- **Tax is inside the amounts.** CGST and SGST are computed as one rounded half and doubled, so they are always equal.
  Credit notes compute the tax of what was credited so far minus what was credited before, so all credit notes of an
  invoice add up to its tax exactly.
- **Drafts** wait for what Indian law needs (the customer's state; from INR 50,000 the name and address of a buyer
  without a GSTIN). The customer completes them on the invoice page, whose token opens nothing else.
- **Not done:** e-invoices (IRN), cess, reverse charge, SEZ, currency conversion, debit notes.

### 10.34 Analytics in the account's time zone

Migration 0035 (granularity `local_day`).

- **Local days are a granularity of their own**, folded by a second rollup pass with its own cursor. On upgrade that
  cursor starts at the beginning, so earlier attempts are counted again for local days only.
- **The bucket is the local date at 00:00 UTC**, not an instant. A day counted before the account changed its time
  zone keeps its date; an instant would no longer be a midnight and the day would disappear from charts.
- **Days are used** for `interval=day` and for summaries of whole local days or of more than 31 days. Hours stay UTC:
  India's half-hour offset does not divide them.
- **A review of 10.33** found 16 defects; the fixed ones have tests in `internal/invoices/found_test.go`. The customer's
  page only fills in what is unknown and cannot make an export; every refund is credited, also those made while
  invoicing was off (the refund job always runs); invoicing cannot be removed once set up; a draft of a payment
  refunded in full is deleted; the `invoices` export reads issued documents by `issued_at` and masks the buyer on
  download.

### 10.35 Plan changes with proration

Migration 0036, `internal/subscriptions/prorate.go`.

- **What a change owes waits for the next payment.** A mandate allows one debit a period (UPI: one a calendar
  month), so nothing is debited at the change. The unused time of the price the period is paid at
  (`period_amount`, which a change without proration keeps) is credited, the rest of the period at the new price
  charged, each rounded half up by seconds left.
- **The mandate's limit is checked at the change** against the next payment, so its debit can never be refused for
  its amount. Fixed-amount mandates cannot prorate.
- **A credit larger than a payment pays it** (amount 0, no debit, no payment) and the rest carries over as a pending
  line.
- **Invoices take the lines of the charge** (`invoices.Service.Items`). An invoice has no negative lines: a credit is
  shared out over the others in proportion, and the note states it.

### 10.36 Coupons

Migration 0037, `internal/subscriptions/coupons.go`.

- **A discount is a line of the charge**, after the plan line, so payments, receipts and invoices show it; invoices
  share it out over the other lines as they do credits. Proration lines are not discounted.
- **A discount only lowers a debit**, so the mandate always allows it; the limit checks of plan changes ignore it, as
  the coupon may end before the payment. A fixed-amount mandate cannot take one.
- **Redemptions are counted under the coupon's row lock**, with a CHECK as the last guard, so a limited coupon cannot
  be over-redeemed by requests arriving together. Giving a subscription another coupon redeems it again; nothing is
  given back.
- **The terms never change** once created (only name, active and metadata), because subscriptions were sold with them.
- **A review of 10.34 and 10.35** found 11 defects. Fixed with tests: a payment paid by credit now settles the
  subscription (it can be the last); a prorated change needs a paid running period and a next payment; a period billed
  early is prorated as a whole; subscriptions from before 0036 get their period price (0037 and on the first change);
  a day whose midnight a clock change skips starts at 01:00; analytics answers carry `counted_until` while local days
  are still being counted. 0035 and 0036 hold their table's lock while validating: they were released, so this is
  documented instead of changed.

### 10.37 Out-of-process adapter plugins

`adapters/plugin` (protocol, Go plugin side, core client), `internal/plugins` (host), `cmd/paymesh/plugin.go`,
[ADR 0006](../adr/0006-plugin-protocol-json.md), [plugins guide](../guides/plugins.md). No migration.

- **JSON over HTTP instead of gRPC** (ADR 0006): one POST route per contract method on a Unix socket or mutual-TLS
  TCP, with a bearer token. One reflection codec turns the `adapters/sdk` types into snake_case JSON; it sends every
  exported field whatever its JSON tag says (a plugin needs `SavedToken.Token`, which the public API hides), and a
  test fills every field of every protocol type and requires it back unchanged. The wire reference
  (`docs/reference/plugin-wire-types.md`) is generated from the same code and checked by a golden test.
- **Optional interfaces are known at run time**, so the core asks `sdk.Optional[T](provider)` instead of a type
  assertion (the plugin proxy has every method; `sdk.Dynamic` says which the plugin implements). `CheckInterfaces`
  uses it too. Every assertion in `internal/` was changed.
- **Reach follows the transport**: refused before the adapter ran (401, 400, 404, 413, plugin down) is not sent;
  a connection lost after the request was written, including a plugin crash, is `ErrTimeout` with reach maybe
  (`sdk.Do` already classified it so). A panic inside a Go plugin's adapter is a protocol error with reach maybe.
- **Supervision**: health check every 10 s, three failures or process exit take the plugin down (calls fail at once,
  routing moves on), restarts back off from 1 s to 1 min. The registry keeps the manifest of the first handshake,
  so a restarted plugin that sends another manifest or other interfaces stays down until PayMesh restarts.
- **Launched plugins get nothing of PayMesh's environment**, a private socket directory, their own process group,
  optionally another OS user, and a stdin pipe whose end-of-file tells them PayMesh died. Their output is logged with
  card numbers masked. Files are checked (SHA-256 pin, Ed25519 signature) before every launch; production requires
  one of the two.
- **The egress proxy** (CONNECT only, port 443, manifest hosts only, a password per plugin and per process) is
  the "core's egress proxy" of §5.6. It does not stop a plugin that ignores `HTTPS_PROXY`: the network must.
- **An independent review** found 9 defects, fixed with tests: a plugin output line over 64 KiB stopped the log
  reader and then froze the plugin; launched plugins shared one directory, so with `user` the last one owned every
  socket (now one 0700 directory per plugin); children outlived their plugin, and one holding its output hid the
  exit and hung shutdown (own pipes, group killed at exit); a 40 MiB answer of empty objects took about 7 GiB to
  decode (messages are limited to 200,000 values); a plugin refused after its handshake kept running; restart
  backoff never grew for a crash loop; a data race in the proxy; `plugin check` passed with a plugin that did not
  start; a plugin coded `sandbox` was accepted. After it, the egress proxy also refuses non-public addresses and
  every call carries a deadline.
- Not built: Sigstore signing, gRPC, launching on Windows. Merchants see a plugin's state, never its errors
  (they name the operator's files and hosts).

### 10.38 Adyen disputes, report download and saved cards

Migration 0038 (run origin `provider_report`). Adapter contract 2.10: `DefenseReasoner`, `EvidenceRequest.Reason`,
`EvidenceFile.ProviderType`, `EvidenceRules.NoText`/`.ContentTypes`, `Disputes.StatusByWebhook`, `ReportFetcher` and
`ObsReport`. Facts and sources: `adapters/adyen/README.md`.

- **Defence reasons come from the provider each time** (`GET /v1/disputes/{id}/defense_reasons`): they depend on the
  dispute and Adyen may change them. The evidence keeps the chosen code and a provider document type per file; the
  adapter checks both against a fresh list, and the file sizes and types, before it uploads anything.
- **Adyen has no dispute status call.** `StatusByWebhook` stops the daily refresh. An answer whose result was lost
  cannot be confirmed by asking, so after five minutes the claim is released and the merchant may send again; Adyen
  answers a second defence with "Dispute already defended.", which the adapter takes as success. Documents are only
  handed in by `defendDispute`, so a failed upload is "not submitted".
- **`disputeStatus` is unsigned**, and Adyen defines `Pending` only for `CHARGEBACK_REVERSED`, so it may only
  say that a `CHARGEBACK` is over (`Lost`/`Accepted`); it never ends the time to respond. A defended dispute
  that a later event reopens is answered "already defended" when sent again.
- **Report download follows the signed name, not the URL.** `REPORT_AVAILABLE` signs `pspReference` (the file name)
  but not `reason` (the URL), so the adapter builds the address from the name and the connection's merchant
  account, and only batch settlement details reports are taken. The webhook enqueues a report job (`recon.JobReport`),
  which stores the file like an upload (same deduplication by checksum) and starts a run covering the rows'
  dates. A file stored before but without a run gets one, so a crash in between loses nothing.
- **The report key is a separate credential** (`report_api_key`, a Report user), because Adyen documents report
  download only for that user type. Capabilities always declare `Settlement.Reports` (the registry checks
  interfaces once per adapter); without the key the adapter ignores the webhook.
- **Saved cards**: one `shopperReference` per saved card (the attempt's reference), so a lookup returns exactly
  that card and removing it touches no other. The token is read with `GET /storedPaymentMethods` because webhooks
  do not sign it; the unsigned metadata hint or shopper details only decide whether to look. A webhook whose card
  is not visible yet is retried only within five minutes of its event time, so the payment's state is never held
  back long. `off_session` is refused in INR; charging with the customer present needs `one_click_without_cvc`.

### 10.39 Review of coupons, plugins and the Adyen work

Three independent reviews of phases 28 to 30 (coupons, adapter plugins, Adyen disputes, reports and saved cards).
Each finding has a test in a `review31_test.go` file of its package. No migration, no contract change.

- **Coupons.** A charge records the period's price after its coupon discount (`period_amount`); a prorated
  change credits unused time at that price, so a period a coupon made free gives no credit (before, a 100% coupon
  followed by a downgrade credited almost the whole price). Subscriptions billed by a8624ff keep the undiscounted
  price until their next charge. `max_redemptions` above the int4 range is a 400, not a 500, and codes that look
  like ids (`cpn_…`) are looked up as codes unless they are well-formed ids. Customer e-mails now quote the next
  payment as a charge would take it (`nextPayment`), and a PATCH applies its coupon before the plan change and the
  cancellation undo, so their e-mails include it.
- **Plugins.** A plugin can no longer claim the core's observation sources (`manual`, `reconciliation`): a
  "manual" active mandate observation resumed a mandate the merchant had paused. Manifest deadlines are capped at
  2 minutes; error and failure text is bounded; durations out of range are refused; manifests may declare at most
  32 credentials and 64 egress hosts per environment, without a wildcard over a single label; the code `plugin` is
  reserved (dispute errors show an adapter's own wording by its `<code>: ` prefix). The egress proxy refuses IPv6
  zones (`[addr%25.acme.example]` matched a wildcard and dialled `addr`), judges NAT64 and 6to4 addresses by their
  IPv4 address, and refuses more reserved ranges. Not changed: the file is verified and executed by path (a copy
  would break interpreted plugins that find files beside themselves), sidecar sockets are not authenticated back.
- **Adyen saved cards.** An off-session charge first reads the card: a card stored for `CardOnFile` only (saved
  with `on_session`) is refused before `/payments`. A lookup that fails sends nothing.
- **Webhook retries.** `inbound_webhooks.attempts` is shared by every kind of failure and a parse failure is
  final at 5. Adyen fails `ParseWebhook` on purpose while a saved card is not visible yet, so after four Apply
  failures one such failure ended a payment's only success webhook. A `ParseWebhook` error of a passing class
  (timeout, connect, rate limited, provider unavailable) is now retried like other passing failures (up to 20);
  the adapter's `tokenWait` still bounds the wait.
- **Migration 0038's comment is wrong** and stays: it says the NOT VALID check avoids a write lock, but the DROP
  in the same transaction takes one anyway. The table has one row per run, so the lock is short. The file was
  released with 3072fea and migrations are checksummed, so it is not edited.

### 10.40 Payment links: reference, payment in parts, reminders, changes

Migration 0039. Guide: `docs/guides/payment-links.md`. Code: `internal/checkout/links.go`, `linkpay.go`, `linkupdate.go`,
`reminders.go`.

- **A ledger counts link payments** (`payment_link_payments`, keyed by payment). `uses` and `amount_paid` follow it,
  so a success seen twice counts once, and a payment that succeeds after its session expired now counts too: the
  money was received. Before, it was only logged. Only captured payments count (before, an authorization did): an
  authorization may still be voided, and a link paid in parts would complete unpaid. While it is not captured its
  amount stays held. Refunds do not reduce `amount_paid`.
- **Review** (independent, this phase): five defects fixed with tests in `internal/checkout/review32_test.go`: a deadlock
  when two payments of one link were counted at once (link rows are now locked `FOR NO KEY UPDATE`, which the ledger's
  foreign key does not conflict with), opposite lock orders between holding an amount and the payment hook (session
  row first now), a postponed last reminder dropped, a comma read as a thousands separator ("1,50" became 150.00), and
  a link used up while expired or inactive never completing. Then: a payment that could not be started gives its
  hold back at once (`releaseUnstarted`), and a reminder that keeps failing is retried hourly instead of blocking the
  batch.
- **Payment in parts reserves before it pays.** The customer types the amount on `/pay/{token}` (at least
  `min_partial_amount` unless it is what is left, at most what is due). The session is created for that amount.
  When the payment starts, `reserveLinkAmount` locks the link row and checks that what is paid plus what other open
  sessions hold (`checkout_sessions.link_reserved`) leaves room. A failed payment gives its amount back; a session
  that closes stops holding it. Links not paid in parts are not locked. Only a late success of a payment PayMesh
  had given up on can overpay; it is logged. `max_uses` and parts do not combine (a CHECK in the table).
- **Reminders** are days after creation (up to three, 1–60) and/or a day before expiry, e-mailed to
  `customer_notify.email` for live links by the cron `checkout.link_reminders` (every minute) through the same path as
  the first e-mail, so the per-link hour and the tenant's 500 an hour apply; over the tenant limit a reminder waits
  an hour. `next_reminder_at` is stored and recomputed after every send, change or payment. After an outage the
  missed reminder goes once, late. Test links are never e-mailed, so they get no schedule.
- **PATCH changes what customers do not hold.** Amount, currency, methods and `return_url` are fixed; a completed
  link is final; an expired link with a later (or no) expiry takes payments again; an inactive one needs
  `activate`. Removing the address or the expiry drops the reminders that need them unless the request sets them.
- **Events** `payment_link.paid` (with `data.payment`), `payment_link.completed` and `payment_link.expired`, sequenced
  by the link's new `version`. Expiry moved from one system-wide UPDATE to one tenant transaction per link, so that
  each expiry and its event commit together.
- **Not done:** SMS or WhatsApp delivery (`customer_notify.phone` is still only stored), a customer-chosen amount
  without a total (donations), and reducing `amount_paid` by refunds.

### 10.41 Subscription revenue metrics (MRR)

Migration 0040, `internal/subscriptions/mrr.go` and `metrics.go`, guide section "Revenue metrics" in
`docs/guides/subscriptions.md`.

- **A ledger, written where subscriptions are saved.** `save()` is the only path that writes a subscription's
  status, price, coupon or cycles after its insert (the sweep and customer erasure only set `next_run_at`), so it
  computes the subscription's MRR and, when that changed, writes one movement (`subscription_mrr_movements`:
  kind, delta, MRR after, ±1 subscriber) in the same transaction, and stores the new value in
  `subscriptions.mrr`. Nothing can change a subscription without its movement; MRR at any moment is the sum of
  the movements before it, so any range is answered from the ledger without snapshots.
- **One movement per transaction.** One change can save a subscription several times (resume sets it active,
  then `settle` finds the charge that went unpaid during the pause). A later save replaces the movement the same
  `*sub` wrote earlier, from the MRR before the transaction, or deletes it when MRR is back where it was: no
  reactivation and churn pair for a resume that ends unpaid.
- **Rolling upgrade.** Replicas of the previous version keep saving subscriptions after 0040 without `mrr`. A
  subscription they end, pause or leave unpaid would keep its MRR for good (nothing saves an ended subscription
  again), so the billing sweep saves subscriptions with `mrr > 0` and a status that does not count
  (`repairMRR`, partial index `subscriptions_mrr_stale`, empty in normal operation), which writes their churn
  when the repair runs. A price or first period they wrote is corrected, late, by the next save.
- **Definition.** A subscription counts from its first billed period (`cycles > 0`) while `active` or `past_due`,
  at the price of its next payment after its coupon, normalised to a month with exact fractions (weekly 13/3) and
  rounding half up. Trials, approvals and prorated differences do not count. Paused, unpaid, cancelled and
  completed are churn; coming back is reactivation (per subscription). The price of the *next* payment is used
  because that is what the subscription is worth from now on: the movement of a coupon that ends appears with its
  last discounted charge.
- **Backfill in SQL.** Migration 0040 computes the same figure for subscriptions that count (the same coupon and
  rounding formulas), with one `new` movement at their first charge. `TestMRRBackfillMatchesCode` runs the
  migration's statement against subscriptions the code priced and compares. Earlier history is not rebuilt:
  outbox events are pruned, so they cannot be replayed.
- **Metrics** per day, week (Monday) or month in the account's time zone, one currency at a time, at most 400
  periods; churn rates are fractions rounded to four places, null when the period started with nothing. Periods
  are stepped by calendar day, not with `AddDate` from the previous start: where the clocks skip midnight
  (America/Santiago, Asia/Beirut) a day starts when the offset changes, and the days after it at midnight again.

### 10.42 Customer-chosen link amounts; Java SDK tests without Maven

Migration 0041, `internal/checkout/linkpay.go` (`checkChoice`, `choiceAmount`), guide section "The customer chooses the
amount" in `docs/guides/payment-links.md`.

- **`amount_type: customer_choice`** keeps `amount` as the suggestion (the column stays NOT NULL and positive, so
  nothing that reads `amount` changes) and adds optional `min_amount`, `max_amount` and up to four `presets`, all
  checked to contain the suggestion. The page reuses the amount field of payment in parts; presets are submit
  buttons named `amount`, so they work without JavaScript, and the browser sends the pressed button's value before
  the text field's. No holds are needed: every payment is independent. It does not combine with payment in parts
  (a CHECK in the table); bounds and presets can change later, the suggestion cannot.
- **Java SDK tests run without Maven.** `scripts/test-java-sdk.sh` downloads the jars `pom.xml` declares (Jackson, and
  JUnit's console launcher for the declared JUnit version) from Maven Central into `~/.cache/paymesh-sdk-deps`,
  checks Maven Central's SHA-1, compiles with `--release 11 -Xlint:all -Werror` and runs the tests;
  `make sdk-test` uses it when Maven is missing. The PHP SDK still needs Composer.

### 10.43 Passkey sign-in

Migration 0042, `internal/auth/passkeys.go`, `internal/webauthn` (`PasskeyCreationOptions`, `PasskeyRequestOptions`,
`Discoverable`), routes `POST /v1/auth/passkey/options` and `/v1/auth/passkey/login`, dashboard sign-in page and
Settings → Security.

- **A passkey is a security key added with `passkey: true`.** The options ask for a discoverable credential with
  user verification; registration refuses one whose authenticator did not verify the user or says (`credProps.rk`)
  it does not keep the credential. With attestation "none" these answers are the authenticator's own, so the
  protection is who may register: a session re-authenticated with its second factor, as for any security key.
  Keys added before stay second factors; nothing converts them.
- **Sign-in names no account.** The options carry no `allowCredentials`; the challenge belongs to no user
  (`webauthn_login_challenges`, single use, five minutes, at most 20 open per client address and no table-wide
  cap, so nobody can fill it for everyone). The account is the passkey's owner, and the returned user handle must
  equal its handle (WebAuthn §7.2 step 6); user verification is required at every sign-in, and the signature
  counter is checked for clones (`passkey_cloned`).
- **It counts as two-step verified and skips the password lockout:** possession plus PIN or biometric, and nothing
  to guess, so others cannot keep the owner out with wrong passwords. Every other gate stays: disabled users,
  inactive tenants, removed memberships, the password-change gate. Failures answer like a wrong password and are
  audited as `user.login_failed` with `via` `passkey`.
- **Sessions remember their passkey** (`user_sessions.passkey_id`): removing a passkey ends the other sessions it
  opened, as a password change ends the other sessions.
- **Review** (independent, this phase): two defects fixed with tests in `internal/api/review35_test.go`: a
  table-wide cap on open challenges let one attacker refuse every passkey sign-in, and removing a passkey left its
  sessions signed in. Adding a passkey sends its own notice ("signs in without your password").
- **Not done:** autofill (conditional mediation) would spend the sign-in rate limit and a stored challenge on every
  page load; stateless MAC-signed challenges would allow it later. Passkeys are not removed on a password reset.

### 10.44 Customer portal

Migration 0043, `internal/checkout/portal.go`, template "portal", guide `docs/guides/customer-portal.md`, threat model
T36.

- **A short-lived bearer link to one customer.** `POST /v1/customer_portal/sessions` stores a hash of a 40-character
  secret; the link works up to 24 hours (default one hour) or until revoked. The page reuses the hosted-page access
  helpers: the secret moves into a path-scoped cookie on the first visit, and the remove forms carry it, so a cookie
  alone cannot remove anything.
- **A hub, not a copy.** The portal lists subscriptions, payments and invoices of the session's customer only, and links
  to their existing pages (subscription page, receipt, invoice) with those pages' own tokens, so cancelling, paying a
  failed charge and completing invoice details work exactly as before. Saved methods are removed with the same
  `DetachToken` as the API, which also removes them at the provider. Queries are scoped by tenant, environment and
  customer; checkout reads the subscriptions and invoices tables directly (it serves those pages already).
- **It hands out nothing its creator lacks** (review): opening a portal needs `customers:write`, `payments:read` and
  `mandates:write`; invoice links appear only when the creator had `customers:read_pii` (`invoice_links`). The stored
  idempotent response drops the link's query, so a replay returns no working secret. Authorized payments show as
  pending without a receipt; amounts are the captured ones.
- **Retention:** sessions are deleted with abandoned checkout sessions, 30 days after their link stopped working.
- **Not done:** portal-bound expiring tokens for the linked pages, adding a payment method. (A list of a customer's
  links and editing contact or tax details came with §10.69; the `payment_method.detached` event with §10.45.)

### 10.45 Customer data exports and saved method events

Migration 0044, `internal/exports/customerdata.go`, `internal/customers` (`emitMethod`), guide `docs/guides/customer-data.md`,
threat model T37.

- **An access request is an export.** `POST /v1/customers/{id}/data_export` queues an export of the object
  `customer_data` in the new format `json`, so the file has the same lifecycle as every export (job, encrypted file,
  7-day expiry, audited download). Creating it needs `exports:write` and `customers:read_pii`, and its download is
  refused without `customers:read_pii`: there is nothing to mask a customer's data to.
- **One streamed JSON document.** Sections (payments, refunds, disputes, checkout sessions, mandates, subscriptions,
  invoices, saved methods, portal sessions) are read in pages by id, each page in its own read transaction, and
  written as they come, so a customer with a long history needs no memory for it. Columns ending in `_enc` are
  decrypted with their table's key binding; only columns that hold JSON (`details`, a session's customer, an
  invoice's address) stay JSON (review: a tax number that reads as a number must stay text). A mandate's UPI ID comes
  from its set-up operation's payload, as erasure finds it. What is left out is listed in the document's `note`,
  the API description and known limitations.
- **Saved method events.** `payment_method.attached` when a method is saved for a customer and
  `payment_method.detached` when it is detached by the merchant, by the customer in the portal or with the customer's
  erasure (only methods that were active), in the same transaction, with sequences 1 and 2. A token saved for an
  already erased customer (`DiscardToken`) has no event.
- **Review** (independent): three gaps fixed with tests in `internal/exports/review37_test.go`: sessions created
  for the customer were missing, text values that read as JSON changed type, and a mandate's UPI ID was missing. A
  retried read transaction now restarts its page in both export paths.

### 10.46 SMS and WhatsApp through the merchant's endpoint

Migration 0045, package `internal/messages`, guide `docs/guides/customer-messages.md`, threat model T38.

- **No provider of PayMesh's.** India's SMS rules (DLT-registered sender and templates) and WhatsApp's approved
  templates tie messages to the merchant's own accounts, and an open-source server cannot hold either. So the
  merchant registers a message endpoint per channel; PayMesh posts each message there, signed like a webhook (same
  headers and secret scheme, same address rules and dialler as webhook endpoints), with ready SMS text (plain
  characters, at most 640) and a template named after its kind with variables for WhatsApp.
- **Messages ride on the existing notices.** Payment links (`customer_notify.phone`, also for reminders and Send),
  subscription notices (`notify_customer`, the customer's phone) and receipts (the phone given with the payment) call
  `messages.Send` next to the e-mail, in the same transaction but inside a savepoint, so a message never fails the
  change. An endpoint lists the kinds it wants; nothing is sent without one. Unlike e-mail, messages go in test mode
  too: the endpoint is the merchant's own, and that is how they try it.
- **Content lives only while it travels.** Each message is a `customer_messages` row whose phone number and text are
  encrypted (`payload_enc`, in `vault.EncryptedColumns`, now checked complete by a test) until it is delivered or
  given up; the record with the masked number is kept 90 days. Delivery is a job with about a day of retries; 4xx
  answers other than 408 and 429 are final. Payment links record SMS sends in `messaged_at`, so they do not use up
  the e-mail limit, and a link is sent again at most hourly by either.
- **Review** (independent): five defects fixed with tests in `review38_test.go` files: queued messages of an erased
  customer were still delivered (erasure now gives them up), the endpoint test could send twice, testing a paused
  endpoint left a queued message behind, deleting an endpoint left queued content, and reminders that sent nothing were
  counted. Merchant text is cleaned of control and bidi characters.
- **Not done:** message language and formatting (English, plain text), a list of messages per customer in the
  customer data export (records hold masked numbers only), a lock on the hourly counts (concurrent sends can overshoot
  by the transactions running at once).

### 10.47 Business analytics

Package `internal/analytics` (`business.go`, `breakdown.go`, `customers.go`), guide `docs/guides/analytics.md`. No
migration.

- **Exact, from the records.** Revenue, breakdowns, customers and funnels read payments, refunds, disputes, checkout
  sessions and payment links directly, not the attempt rollups. The rollups keep neither refunds nor customers nor
  method details, and a merchant's revenue must add up to the cent. A read is one read-only transaction with a 60 s
  statement timeout. Ranges cover at most 366 days, so a revenue request with its comparison reads at most two years.
  The queries use the `(tenant_id, environment, created_at)` indexes and the monthly payment partitions.
- **What counts when.** Payments count when they are created, refunds when they are made (succeeded only) and
  disputes when they are opened (warnings excluded). Days, weeks (Monday) and months are the account's, computed by
  grouping local dates in SQL and folding them into periods in Go. Clock changes are handled like local-day rollups
  (`instant`). Estimated fees come from the local-day rollups, so they are by whole days of attempt completion;
  provider-reported fees come from the payment's latest attempt.
- **One currency.** Amounts are always of one currency, the account's default unless one is given. The funnel counts
  every currency, because it has no amounts.
- **Dimensions are a closed list** mapped to fixed SQL (`dimensionKey`); user input never reaches the SQL text. The
  method details are the provider-reported ones on `current_attempt_id`. `source` is derived in this order:
  subscription charge, mandate, checkout session with a payment link, checkout session, saved token, API. Time
  dimensions return every key; the others return the top `limit` and sum the rest into `other`.
- **Customers.** New means the customer's first succeeded payment in the currency falls in the range. Lifetime value
  covers everything to date. Names stay encrypted; top customers carry the id and reference.
- **Measured** (`TestBusinessAnalyticsScale`, opt-in with `PAYMESH_ANALYTICS_SCALE=250000`): a year of 250,000
  payments per account, with a second account in the same tables, on a laptop with local Postgres. A year's revenue
  by month took 0.76 s, 30 days by day 0.27 s, a year's breakdowns 0.09–0.45 s, customers 0.50 s and the funnel
  0.09 s. The data has payments only: no refunds, disputes, subscription charges or checkout sessions, and nothing
  in the comparison year.
- **Not done:** cohorts and retention curves, analytics by payment-link or plan, scheduled reports, and caching
  (each request computes; for very large accounts a monthly rollup of these figures would be the next step).

### 10.48 End-to-end and load check of payments

Results: [performance](../operations/performance.md). Defects found while taking payments at load, with their tests:

- **A deleted webhook endpoint no longer fails the dispatch of everybody's events.** The dispatcher read the
  endpoints, the merchant deleted one, and the insert of its deliveries failed with a foreign key violation: up to
  500 events of all tenants waited for the job's retry. The endpoints are now read `FOR KEY SHARE`
  (`TestDispatchWhileEndpointIsDeleted`).
- **A mandate debit or a non-portable saved card always routes to its own connection** (`routing.Evaluate`). Before,
  a policy rule that listed other connections excluded that one as `not_in_strategy`, and every other as
  `mandate_bound`: every subscription renewal failed with `routing_no_eligible_provider` after the merchant pointed
  UPI at another provider (`TestBoundConnectionOutsideTheStrategy`). A connection forced by the request still wins.
- **A checkout session cannot send two payments when its lock is lost** (`newPayment`). The session lock lasts 45 s
  and is renewed through the database pool, so a request stalled by an overload could wake up beside the next one.
  With `order_id_unique` turned off (on by default) both payments were sent. A payment is now linked only if no other
  was linked since the request read the session; the later one is cancelled unsent and the request answers 409
  (`TestPaySessionWithALostLock`).
- **Tests:** `seed.sql` had an interval PostgreSQL refuses; two tests of customer messages and one of payment links
  broke the tenant guard (`make test-integration` hung); the checkout harness now has the server's separate lookup
  pool, without which a cache miss during many simultaneous payments could deadlock the single test pool.

### 10.49 Payment pages and batches

Migration 0046. Guides: `docs/guides/payment-pages.md`, `docs/guides/bulk-operations.md`. Threat model T39 and T40.

**Payment pages** (`internal/checkout/paypage.go`, `pageorder.go`, `pageform.go`):

- **A page opens checkout sessions, like a link.** The customer's form becomes an order (`payment_page_orders` with
  its lines) and a session for the total, in one transaction; everything after that is the existing checkout. A
  session knows its page (`payment_page_id`), and the payment hook marks the order paid, counts the sales and sends
  `payment_page_order.paid`. As for links, only captured payments count.
- **Orders snapshot what was bought** (name, price, quantity), so later changes of a page do not change them. Items
  left out of an update are only marked `removed`.
- **Stock is held while a payment runs**, not by ordering: an order holds its items (`reserved`) from the start of
  its payment until it is paid or fails. The items are locked in id order, after the session, in both the
  reservation and the hook, which keeps them from deadlocking. The hook counts on the page before it locks the items,
  because a change of the page locks the page and then its items. Items without stock are never locked at payment start.
- **Buyers are guests.** What they enter is encrypted on the order, erased with the payment's other personal data
  (`eraseAround`), and shown only with `customer_pii`. Events carry neither the customer nor the answers.
- **Card numbers in the form** are refused by the page itself, with an explanation, so the route skips the generic
  body scan, whose JSON error a customer would not understand.
- **Not done:** pictures (the page's CSP allows none and there is no public file hosting), discounts, shipping, tax
  at checkout, frames on other sites.

**Batches** (`internal/batches`):

- **Exactly once, by one transaction.** `payments.RefundParams.Within` and `checkout.CreateLinkWithin` run the
  batch's step inside the transaction that creates the object; the step sets the row to `created` only while it is
  `pending`. No idempotency key or lock has to survive a crash. The batch lock only saves work: `TestBatchOfRefundsOnce`
  deletes it while four workers run (without the step, 12 payments got 23 refunds).
- **Permission is looked up while it runs** from `api_keys` or `memberships`, before every row: a key revoked,
  a member removed or an account suspended stops the batch at the next row (`TestReview43BatchStopsAtTheNextRow`).
- **At most four batches run at once** over all replicas, so they cannot take every worker, and at most two of one
  account and mode, so one account's queue does not keep the others waiting. A job runs 45 seconds and then lets
  others in. A sweep restarts batches whose job gave up.
- **A refund row records what was refunded** (amount, currency, payment) in the refund's transaction: a row may name
  only an order, or no currency, and the dashboard showed such amounts in the account's currency.
- **1,000 rows and 256 KiB**, the API's normal body limit, so that existing proxies need no change.
- **Not done:** partial submission (valid rows of a request with mistakes), CSV on the server (the dashboard reads
  it), scheduled batches.

### 10.50 Discount codes on payment pages

Migration 0047 (committed before this phase's tests, so a schema fix would need a new migration), code
`internal/checkout/pagecoupon.go`, guide section "Discount codes" in `docs/guides/payment-pages.md`.

- **The account's coupons, not a second kind.** Coupons get `applies_to` (`subscriptions` default, `payment_pages`);
  subscriptions now refuse a coupon without `subscriptions`. A page coupon needs a code, since customers type it.
- **Once per order, off the total.** The discount is computed like a subscription's (half up, never more than the
  total) and stored on the order (`coupon_id`, `discount`); the session is for the total after it. A discount that
  would make the order free is refused: an order without a payment would need its own completion path.
- **`max_redemptions` is held like stock.** At payment start the coupon row is locked after the items and the orders
  whose payment runs with it are counted; the hook counts the use after the items when the order is paid, and never
  beyond the limit (a late success is logged). `TestPaymentPageCouponOnce` holds the coupon in another transaction
  and checks that both payments wait for it, which removing the lock makes fail.
- **Honoured once given.** A code deactivated or expired after the customer continued still applies to that order;
  only one used up meanwhile is refused at the payment.
- **Not done:** discounts on single items, a minimum order, one use per customer (buyers are guests).

### 10.51 Scheduled reports

Migration 0048, package `internal/reports`, guide `docs/guides/reports.md`, threat model T41.

- **Members, not addresses.** Recipients are user ids. That rules out the easiest leak (a schedule that mails the
  figures or the records outside the company) without a list of allowed domains. Who may receive a kind of report
  is the role's scope (summary: `analytics:read`, export: `exports:write`) in the schedule's mode, checked again for
  every report; changing a schedule re-checks only a changed recipient list, so a member who left does not lock it.
- **Exactly once per period.** The minute cron locks due schedules (`SKIP LOCKED`), inserts the report's run (unique
  on schedule and period start, except "send now") and moves the schedule on in one transaction; the e-mails are
  queued in the transaction that marks the run sent. An export is created with `exports.CreateParams.Within`, which
  stores its id on the run in the export's transaction, so a retried job never makes a second export.
- **Local calendar.** Periods are the account's day, Monday-to-Sunday week or calendar month; times are computed with
  the account's location. A skipped hour (spring clock change) runs at the hour after it; Go's `time.Date` would put
  it before (found by `TestScheduleTimes`). After an outage only the latest period is sent.
- **The summary reuses business analytics** (revenue compared with the calendar period before, `BusinessParams.Before`,
  not with as many days; method and failure breakdowns, customers)
  and the amount formatting of hosted pages (`checkout.FormatAmount`). It holds no customer names.
- **Not done:** HTML e-mail, other languages, Slack or webhook delivery, attaching files, custom periods.

### 10.52 Review of payment pages, batches, discount codes and scheduled reports

Three independent reviews (server: pages and codes; server: batches and reports; dashboard and SDKs) of phases 40 to
42, each finding fixed with a test that fails without the fix (`review43_test.go` in `cmd/paymesh`,
`internal/checkout`, `internal/subscriptions`; dashboard tests next to the components). No migration.

- **A coupon's last use held by a page payment went to a subscription** (`max_redemptions` exceeded): subscriptions
  now count the uses held by running page payments (`checkout.HeldCoupon`), under the coupon row lock.
- **A percentage that took nothing off** a small order still used up a redemption: refused like a code that would
  make the order free.
- **A batch ran on for up to 45 seconds** after its creator lost the permission: checked before every row.
- **Reports:** after an outage the first missed period was sent instead of the latest; the account-wide limits (10
  sends an hour, 20 schedules) could be exceeded by requests at the same moment (now under an advisory lock per
  account and mode); a month was compared with as many days before it, not the month before; a report whose schedule
  changed while it waited was named after the new frequency; renaming a schedule skipped a report that was due; one
  member with an unusable address failed everyone's report.
- **Batches:** a refund row records what was refunded; two of the four places at most for one account.
- **Dashboard:** refund amounts of rows without a currency were shown in the account's currency (now looked up, or
  shown in minor units); the CSV reader split a quoted field after spaces (`499, "Invoice, 7"`). SDK docs gave the
  schedule limit per kind instead of per account.
- **Left as they are:** a page or link hold can be given back while another request's payment is about to start only
  if the session lock (renewed every 9 seconds) lapses for 45 seconds; a deleted and re-created schedule starts its
  "send now" count again; a schedule's name is mailed as written (only members with `exports:write` set it); codes
  that expired or are used up say so, which shows they exist (page posts are rate-limited).

### 10.53 UPI QR codes

Migration 0049, package `internal/qrcodes`, adapter contract 2.11 (`QRCoder`, `ObsQRCode`), guide
`docs/guides/qr-codes.md`, threat model T42. Razorpay and the sandbox make codes.

- **Payments PayMesh did not start.** `payments.RecordQRPayment` records a provider payment made with a code in one
  transaction: a row of `qr_code_payments` (primary key: connection and provider payment id), the payment
  (`processing`, `qr_code_id`), a routing record (`strategy: qr_code`), an attempt already `request_sent` whose
  reference is the provider's payment id, then the provider's success through the usual `apply`. Events, the
  journal, counters, refunds, reconciliation and analytics therefore treat it like any payment. A provider payment
  seen again takes the usual observation path. `TestQRCodePaymentRecordedOnceUnderRace` holds the code row so that a
  webhook and a listing record the same payment at once; without the ledger the unique attempt reference refuses the
  second (two safeguards). Only succeeded or authorized payments are recorded.
- **Creating without idempotency.** Razorpay has no idempotency key for codes. The code is stored `creating` before
  the call; after a lost answer the job looks it up by PayMesh's id in the provider's notes (`FindQR`) before asking
  again, at most three times, then fails it; a code whose lookup keeps failing fails after a day (it was never shown, having
  no image yet; `TestReview44QRCodeStuckCreatingFails`). The sandbox keys codes by PayMesh's id.
- **Expiry is PayMesh's.** Razorpay sends no event when a code closes by itself and refuses `close_by` on
  multiple-use codes, so the minute job (`qr_codes.check`) closes codes at `expires_at`. Razorpay's docs disagree on
  `close_by` limits; the adapter declares the narrowest reading (15 minutes to 2 hours), checked before the call.
- **Missed webhooks.** The job lists each active code's payments (every 15 minutes when new or paid in the last day,
  else every 6 hours, from the last listing minus 10 minutes) and a closed code's once more after 30 minutes. Codes
  are claimed by moving `check_at` forward (`SKIP LOCKED`), so replicas share the work. A full page (100) is followed
  from its last payment's time without the overlap, else 100 payments within 10 minutes were listed again and again
  (`TestReview44QRListingPagesPastBursts`); adapters report a listed payment at its time at the provider.
- **Scopes.** Codes ask for payments like payment links and payment pages: `payments:write` or
  `payment_links:write`. No new scope.
- **Capabilities follow the interface.** Razorpay always declares `QRCodes` (REQ-ADP-002 matches interface and
  declaration per connection); an account without the feature gets `failed` codes with Razorpay's error code. Plugins
  cannot offer codes yet: the plugin client does not implement `QRCoder`, so a plugin declaring them is refused.
- **Review (phase 44)** fixed four defects with `review44_test.go`: the listing paging (above), the sandbox's payment
  time, codes stuck `creating` (above), and test payments on an expired code (409); a sandbox clock ahead of PayMesh's
  is a 409 too.
- **Known limits:** Razorpay lists a code's payments newest first and the adapter reads at most 1,000 since the last
  listing, so after a long outage on a very busy code the oldest of them are left to their webhooks; a payment that was
  not yet successful when listed is not listed again (Razorpay's QR payments arrive captured); `amount_received` counts
  authorized payments too; a code asked for again hours after a lost answer may exist twice at Razorpay (the copy was
  never shown); the dashboard shows Razorpay's image as a link, because its CSP allows images only from itself.
- **Not done:** codes at Cashfree (its static QR is part of Auto Collect, a separate product with its own keys),
  Bharat QR (cards), GST invoice fields on Razorpay codes, codes per customer listed in the customer portal, a
  printable poster.

### 10.54 Virtual accounts

Migration 0050, package `internal/vaccounts`, adapter contract 2.12 (`VirtualAccounter`, `ObsVirtualAccount`,
`MethodDetails.TransferMode`/`PayerAccountLast4`/`PayerIFSC`), guide `docs/guides/virtual-accounts.md`, threat model
T43. Razorpay (Smart Collect) and the sandbox open accounts.

- **One path for payments the customer starts.** `RecordQRPayment` and the new `RecordVAPayment` both go through
  `recordReceived` (ledger row, payment, routing record, attempt already sent whose reference is the provider's payment
  id, then the usual apply). Ledger and column names are constants. A UPI credit is a `upi` payment, any other a
  `bank_transfer` payment (`kind: virtual_account`).
- **Personal data.** The payer's name and full account number are dropped in the adapter; only the last four digits
  and the IFSC reach the payment (`payment_method.details.bank_transfer`). The account's own number and IFSC are not
  secret: the merchant gives them out.
- **Same lifecycle as QR codes** (§10.53, with its review fixes from the start): `creating` until confirmed, looked up
  by PayMesh's id in the notes after a lost answer, failed after three tries or a day of failed lookups; expiry closed
  by PayMesh; listing every 15 minutes or 6 hours, paging past full pages without the overlap.
- **Closed by the provider without an event.** Razorpay closes accounts unused for 90 days and says nothing, so each
  check of an active account also reads it (`FindVA` by id); a closed one becomes `closed` with the provider's reason
  (`idle` from the sandbox; Razorpay's says only closed or expired). `TestVirtualAccountClosedByProviderAndExpiry`
  fails without that read. A closure PayMesh did not ask for, reported as plain `closed` by a provider that declares
  `IdleClose`, after that long without a credit, is `idle` (`providerReason`; review 45).
- **Review 45.** A credit's `order_id` cut the reference by bytes and could split a character, which Postgres refused:
  no credit to such an account (or QR code) was recorded. A transfer mode outside NEFT/RTGS/IMPS/UPI is left out rather
  than published outside the API's enum.
- **Bank transfer details in listings** come from one extra call per bank transfer (`/payments/{id}/bank_transfer`),
  best effort: a credit without them is still recorded.
- **Not done:** an expected amount and matching credits to invoices, allowed payer accounts (Razorpay TPV), Cashfree
  Auto Collect (separate product and keys), plugins, refunds that need the payer's bank details.

### 10.55 Transfers (split payments)

Migration 0051, package `internal/transfers`, adapter contract 2.13 (`Transferrer`, `ObsTransfer`), guide
`docs/guides/transfers.md`, threat model T44. Razorpay Route and the sandbox make transfers.

- **Money out is never sent twice.** Unlike QR codes and virtual accounts, a transfer or reversal whose answer was
  lost is never asked for again: the job looks for it by PayMesh's id in the provider's notes, and after a day fails
  it (`provider_unconfirmed`) with a message to check the provider. A second transfer would pay the seller twice; a
  transfer the merchant makes again after checking costs nothing. A definitive refusal (nothing processed) fails at
  once, so the merchant can retry.
- **Never more than captured.** `POST /v1/payments/{id}/transfers` locks the payment row while it adds up the
  payment's transfers (less reversals, failed ones left out) against `amount_captured`.
  `TestTransfersNeverExceedTheCapturedAmountUnderRace` holds the row so that two requests count at once.
- **Separate charges and transfers.** Transfers are made after the capture, at the connection that captured the
  payment, to recipients of that connection; not at order creation (Razorpay order transfers would tie them to one
  provider, while PayMesh may capture elsewhere after failover). A payment with refunds is refused, as Razorpay does.
- **Recipients** are the provider's account ids with a label; the seller's KYC stays at the provider. Adding or
  enabling one needs `connections:write` and, in live mode, a recent password for dashboard users; transferring
  needs `payments:write`, so a key that may move money cannot add its own destination.
- **States only go forward** (creating, pending, processed, partially reversed, reversed; failed only from creating
  or pending). Reversals done at the provider (e.g. a refund with `reverse_all` in Razorpay's dashboard) arrive as a
  larger `amount_reversed` in events or reads and are taken over. A reversal PayMesh records sets `amount_reversed`
  to at least the sum of its succeeded reversals, never to `amount_reversed` plus its amount: a read made while its
  answer was lost (a hold's answer) may have counted it already, and counting it twice would free captured money that
  was never taken back (`TestReview46ReversalCountedOnceAfterAProviderRead`). The cost is an amount shown too low
  after a provider-side reversal, until the next read. Holds can be changed on pending, processed and partly reversed
  transfers.
- **A late sighting wins.** A transfer failed as `provider_unconfirmed` that the provider shows later (an event or a
  read) takes the provider's state and counts against the payment again: the money moved
  (`TestTransferSeenAfterGivingUp`). Matching a provider's answer by position (no notes) also requires the amounts to
  agree.
- **Idempotent retries after a crash** answer with what the request made: the transfers of one create request share
  their creation time and are attached as `xfrl_<first id>`; recipients, reversals, and (since this phase) QR codes
  and virtual accounts have resume resolvers too, which were missing.
- **Not done:** transfers planned at payment creation and made at capture, opening linked accounts by API (KYC data
  would pass through PayMesh), Cashfree Easy Split, direct transfers from the balance, settlement reports per
  recipient, reversing transfers as part of a refund.

### 10.56 Split plans

Migration 0052, `payments.Plans` (implemented by `internal/transfers`), guide `docs/guides/transfers.md` ("Split
automatically"). `transfers` on payments, checkout sessions and payment links; `GET /v1/payments/{id}/transfer_plan`;
event `transfer_plan.failed`.

- **Pinned to the recipients' connection.** A payment with a plan routes only to the connection its recipients belong
  to (`RoutingOverride.ConnectionID`), since transfers are made where the money was captured; a `routing` that points
  elsewhere is refused. The checkout page of a split session offers only the methods of that connection
  (`eligQuery.Pinned`), so a customer cannot pick one that would fail.
- **Never blocks a customer.** Plans are checked strictly when the merchant creates a payment, session or link
  (recipients active, amounts within the payment, percents only for links whose amount varies). A payment created
  from a checkout session only resolves the connection: a recipient disabled since makes the plan fail
  (`transfer_plan.failed`), not the customer's payment.
- **Carried out once.** The minute job (`transfers.check`) claims pending plans of captured payments and makes their
  transfers through the same code as `POST /v1/payments/{id}/transfers` (`makeTransfers`), whose transaction also
  marks the plan done, only while it is pending; a second run finds it taken and rolls its transfers back. Percents
  are of `amount_captured`, rounded down (`shareOf`, which cannot overflow); a share that rounds to nothing is left
  out. Fixed amounts are counted against the payment one by one, so their sum cannot wrap around.
- **Late success.** A plan skipped because its payment failed, expired, was cancelled or was not captured in 30 days is
  made pending again (`ReopenPlan`) in the transaction that records the payment's success, so a late success is split
  too; only a skipped plan, which made no transfers, is reopened.
- **Known limits:** a split payment can only be captured at its recipients' connection, so if that connection is
  disabled after a link or session was made, its customers cannot pay (the page offers no method); a refund started
  before the plan runs fails the plan for good (providers do not transfer a payment with refunds); an authorized
  payment's plan is looked at every 5 minutes for up to 30 days. A connection that cannot be read for a moment makes
  the plan wait, not fail.
- **Not done:** editing a link's plan, rules per item. Payment pages and subscriptions: §10.60.

### 10.57 Transfers at Cashfree (Easy Split)

Adapter contract 2.14 (`TransferCaps.Idempotent`, `TransferCaps.MinDelay`), `adapters/cashfree/transfers.go`, guide
`docs/guides/transfers.md`. No migration.

- **Idempotent providers are asked again.** Cashfree takes an `x-idempotency-key` on Easy Split calls, and returns no
  tags when splits are read, so looking a lost split up cannot work. For a connection that declares
  `TransferCaps.Idempotent`, the job sends the same request again (the transfers of one request, which share their
  creation time, with the same key) instead of only looking; reversals likewise. Razorpay keeps the look-only path.
  `TestTransfersIdempotentProviderIsAskedAgain` fails without the re-send. The request asked again must be the very
  same set of ids, or Cashfree takes it as a new split: a request takes the next microsecond when another request of
  the payment has its creation time (`TestReview48ResendKeepsEachRequestApart`), the whole request is sent again even
  when part of it was recorded meanwhile, and only the transfers still creating take the answer
  (`TestReview48ResendSendsTheWholeRequest`); the adapter sends the split in the ids' order.
- **A re-send is never trusted to fail.** Cashfree's replay answers are not documented: a request repeated after one
  that went through could be refused (the split exists, the balance is used). So a definitive refusal of a re-sent
  transfer or reversal leaves it creating (`send`/`reverse` with `retry`), and re-sending stops 30 minutes after the
  transfer was created (`resendWindow`), well inside any key lifetime, so a late repeat is never taken as new. After
  that the job only looks, as for Razorpay, and gives up after a day with `provider_unconfirmed`. Cashfree's split
  details carry no PayMesh id, so the lookup never matches: a transfer still unanswered after 30 minutes waits, then
  fails asking the merchant to check Cashfree's dashboard.
  `TestTransfersResendRefusalIsNotFailure` fails without either safeguard.
- **A delay after the capture.** Cashfree refuses a split for about 2 minutes after the payment. With
  `TransferCaps.MinDelay` the API answers 409 with the time to try again before storing anything, and a split plan
  reschedules itself to that time (`tooEarly`). The capture time is approximated by `payments.updated_at`, which only
  errs late. `TestTransfersWaitForTheProvidersDelay`. The 409 carries `Retry-After`, and a 409 with `Retry-After` does not
  keep the `Idempotency-Key`: the same request can be sent again then (`TestReview48TooEarlyLeavesTheIdempotencyKeyFree`).
- **Cashfree's shape.** A split has no id: `split:<order_id>:<vendor_id>:<PayMesh id>`. A reversal is a balance
  adjustment from the vendor (no reversal API); holds are not offered (Cashfree's settlement delays are dashboard
  settings). The sandbox's `sandbox_profile` gains `transfer_idempotent` and `transfer_delay` to test both paths.
- **Not done:** vendors created through PayMesh (KYC would pass through it), Cashfree's settlement-eligibility date as a
  hold, `VENDOR_SETTLEMENT_*` events (per settlement batch, not per split), refunds with `refund_splits`.

### 10.58 Refunds that take transfers back

Migration 0053, `internal/transfers/refunds.go`, `RefundParams.ReverseTransfers`, guide `docs/guides/transfers.md#refunds`.

- **After the refund, never before.** `reverse_transfers` stores a `refund_transfer_reversals` row in the transaction
  that creates the refund (`Plans.SaveRefundReversal`, which refuses a payment with no transfer left to reverse). The
  transfers job reverses only once the refund has succeeded: a refund that fails or is cancelled ends the row
  `skipped` and took nothing from the recipients. The transaction recording a refund's end makes the row due
  (`Plans.RefundSettled`), and `CreateRefund` tries at once for a refund that succeeded synchronously.
  `TestRefundTakesTransfersBack` fails if the reversal does not wait for the refund.
- **How much.** Each transfer gives back `amount × refund ÷ captured`, rounded down (big integers: both factors may be
  up to 10^15), capped at what is left of it (less reversals still being made); when the payment is refunded in full
  by this refund and every refund up to it asked for `reverse_transfers`, all that is left (the rounding of earlier
  shares). A refund without it is the merchant's alone, so a final refund with it takes only its own share
  (`TestReview49FinalRefundTakesOnlyItsShare`). "In full" counts the own-charge refunds that succeeded up to this one in
  `(completed_at, id)` order, not `amount_refunded` when the job runs: a later refund without `reverse_transfers` would
  otherwise make an earlier partial one take everything back, depending on the job's timing
  (`TestReview49FullRefundIsCountedUpToTheRefund`). The refund is read again under `FOR SHARE` once the transfers
  are locked, so one reversed by the bank meanwhile takes nothing (`TestReview49RefundReversedMeanwhileTakesNothing`);
  a `skipped` row is `pending` again when a refund given up as `not_found_at_provider` is reported made after all
  (`RefundSettled`, `TestReview49RefundFoundLaterTakesTransfersBack`). Transfers still `creating` or `pending` are waited for
  (no transfer can be added after a refund started, so the set is final). Reversals of a duplicate charge's refund
  are refused: it was never transferred.
- **Once.** The transfers are locked (`FOR UPDATE`, in id order, as `POST /v1/transfers/{id}/reversals` locks one), and
  the reversal rows are stored in the transaction that moves the row from `pending` to `reversing`; a second run finds
  it taken and rolls back. The reversals then follow the ordinary path (stored before the provider is asked, looked
  for after a lost answer, never sent twice; `refund_id` on each). The row ends `done` when none failed, `failed` with
  `refund_transfer_reversal.failed` when one did (the refund stands; the merchant settles it with the recipient).
- **Permission.** `reverse_transfers` also needs `payments:write`, which reversing a transfer needs
  (`TestTransferPermissions`).
- **Not done:** the provider's own refund-with-reversal (Razorpay `reverse_all`, Cashfree `refund_splits`): PayMesh's
  reversals work at every provider with transfers and keep one path for lost answers. Explicit amounts per transfer
  (use `POST /v1/transfers/{id}/reversals`), giving shares back to recipients when a succeeded refund is later reversed
  by the bank. (`reverse_transfers` in batch refunds: §10.61.)

### 10.59 Statements of recipients

Migration 0054 (`transfer_entries`, trigger `pm_transfer_entries`), `internal/transfers/entries.go`, guide
`docs/guides/transfers.md#statements`.

- **A ledger, not a sum over transfers.** `transfers.amount_reversed` is a running total without times, and a reversal made
  in the provider's dashboard has no row at all, so a period's statement could not be computed and an old one would
  change. Each movement is an entry at the time PayMesh recorded it; entries of a transfer add up to `amount -
  amount_reversed` (`ledgerAgrees` in the tests).
- **Written by the database.** The trigger covers every path that changes a transfer, and replicas of the previous version
  during a rolling upgrade. It computes what is missing from the entries there are, so a change seen twice adds
  nothing. It also names the reversal on its entries: a read of the transfer may have counted the amount before the
  reversal's answer came (`TestTransferEntryOfALostReversal`), and after a reversal in the provider's dashboard
  `amount_reversed` rises only by the difference, so one reversal can have several entries (`review50_test.go`). Only
  a dashboard reversal of the same amount within a minute of PayMesh's can be named wrongly; the sums cannot be wrong.
- **No foreign key on `reversal_id`.** It would lock `transfer_reversals` after `transfers`, the opposite order of
  `reversed()`, and the upgrade deadlocked. The migrator now also tries again after a deadlock (40P01), as after a lock
  timeout.
- **The past.** The migration creates the trigger first (which blocks changes to transfers until it commits), then enters
  transfers at `processed_at`, succeeded reversals at their last change, and the rest of `amount_reversed` at the
  transfer's last change (`TestTransferEntriesBackfill`).
- **Half-open periods** (`from` included, `to` not), unlike `created[gte]`/`[lte]`: months that follow each other must
  add up.
- **Order ids** are read from `payments` within the time bounds in the payment ids, so a page touches only the
  partitions it needs. Exports leave them out for that reason and carry `payment_id`.
- **Not done:** e-mailing statements to sellers (a recipient has no contact details), the commission the merchant kept,
  and the provider's payouts to a recipient's bank.

### 10.60 Split plans on subscriptions, mandate debits and payment pages

Migration 0055 (`transfer_plan` on `subscriptions` and `payment_pages`), adapter contract 2.15
(`TransferCaps.MandateDebits`), `internal/payments/plans.go` (`CheckPlan`, `CheckMandatePlan`), guide
`docs/guides/transfers.md#payment-pages-and-subscriptions`.

- **Percent only** on pages and subscriptions: coupons, proration, credits and the cart change the amount, so a fixed share
  could exceed a payment long after the plan was accepted. A debit through `POST /v1/mandates/{id}/executions` has its
  amount, and takes both.
- **On the subscription, not on the billing plan.** The seller differs by subscription more often than by price; a
  default on the billing plan can be added without changing this.
- **The plan of when a payment starts.** Debits, retries and the customer's payment link of a failed charge read the
  subscription's plan then, and the payment keeps its own copy (`transfer_plans`). An open checkout session of a page
  or a failed charge keeps its plan.
- **Checked when saved, never at the debit.** A debit passes `PlanChecked`: a recipient disabled since must not stop a
  customer's payment, so the plan fails afterwards with `transfer_plan.failed`
  (`TestSplitSubscriptionDebitsWithADisabledRecipient`). The check runs before the subscription is locked, since it
  reads through its own connection.
- **The mandate fixes the connection.** A new subscription's mandate is created at the recipients' connection; an
  existing mandate must be there already.
- **A failed charge can always be paid.** Its link prefers the recipients' connection; when that offers no method
  (disabled, too large an amount), the session falls back to every connection and the payment is created with
  `PlanChecked`, so it is not pinned: the plan fails, not the customer
  (`TestSplitChargeIsPaidWithoutTheRecipientsConnection`). Links, pages and sessions stay pinned: nothing is owed there
  yet, and an unsplit payment would be a surprise to the merchant.
- **`payments:write` for every plan.** A key with only `mandates:write` could otherwise send the money of debits to a
  recipient; links, batches of links and sessions had the same gap since 0052 and are closed too
  (`TestSplitPlanPermissions`).
- **Strict on PATCH.** `transfers` is kept raw to tell `null` from absent; `httpx.DecodeField` refuses unknown fields inside
  it, or a misspelled `hold_days` would release money at once. `nullable` uses it for every field.
- **`MandateDebits` is declared, not assumed.** Cashfree splits an order, which its subscription payments lack
  (its [static split configuration](https://www.cashfree.com/docs/api-reference/payments/latest/split/configuration/static-split.md)
  covers them, per account); a plan there would fail at every debit, so it is refused when saved. Razorpay's
  [Route documentation](https://razorpay.com/docs/payments/route/) names no exception for recurring payments; untested
  against a real account.
- **Not done:** a default split on a billing plan, splitting the payment that sets up a mandate, the page's own plan at
  creation in the dashboard's page editor (added on the page's detail). Rules per item and editing a link's plan came
  with §10.61.

### 10.61 Splits per item, editable link plans, transfers taken back in bulk refunds

Migration 0056 (`payment_page_items.transfer_plan`), `internal/checkout/pagesplit.go`, guide
`docs/guides/transfers.md#a-split-per-item-of-a-page`.

- **In place of the page's plan, not on top of it.** Adding both up would need a rule for more than 100%, and "the potter
  gets 90% of pots" would silently become 90% plus the page's share. The page's plan covers what is paid for the
  items without one.
- **One plan of amounts per order.** A payment has one plan (`payment_transfer_plans`) and the provider takes one list of
  transfers, so `orderPlan` works the items out when the session is opened and stores amounts; carrying out, refunds and
  statements need no change. Where no item has a plan the page's percent plan is passed on as before, so it
  still follows `amount_captured`. An order is always captured in full; should less be captured, the plan fails and
  says so rather than shorting one recipient.
- **Discounts by amount, exactly.** `netAmounts` takes the discount off cumulatively, so the parts add up to what is paid
  whatever is rounded (`TestNetAmounts`), in `big.Int`: 20 items of 100 × 10^15 overflow a product.
- **Checked together when saved.** Every order must fit one payment, so the page's and all items' plans are checked as one
  list: one connection, at most 10 different transfers and at most what the provider takes. Recipients on equal
  terms are one transfer.
- **Absent keeps, `null` ends.** Unlike an item's other fields: `items` is the whole list, so an older SDK, or a form opened
  before someone else's change, would otherwise end a plan or restore a former recipient without a word. The dashboard
  sends an item's plan only when it was changed there.
- **Plans as they were are not checked again** (`PlanCheck.InUse`): a recipient or connection disabled since must not stop a
  change of price, or the end of another split. A new plan is checked in full, and with the others for what they share.
- **The check reads outside the transaction** (its own connection), so the page's plans are compared again under the row
  lock; a change in between answers 409 (`splitState`).
- **Permission by effect.** `items` without a change of any plan needs no `payments:write`, or a key for pages could not
  change a price any more; ending a plan, or removing an item that has one, does (`splitsChanged`,
  `TestSplitPlansOfPageItemsPermissions`).
- **Links:** what the check of a plan depends on (amount, its type, currency, `accept_partial`) never changes, so it runs before
  the link is locked. Open sessions keep their plan, as on pages.
- **Batches** look up `payments:write` again when they run: a creator who lost it since fails the rows with `transfers` or
  `reverse_transfers`, not the batch (`TestBatchRefundsTakeTransfersBack`).
- **Not done:** fixed amounts per item (an item has a fixed price, but a discount can make it less than the share), a split
  column in the CSV of bulk links, different connections within one page.

### 10.62 What each provider needs (contract 2.16)

All six adapters were compared with the providers' official documentation again on 2026-12-19. The calls matched;
what was missing was on the setup side.

- **The manifest explains itself**: `help`, `prefixes`, `pattern` and `after_webhook` per credential, and `setup` steps. The
  dashboard and `GET /v1/admin/adapters` show them, so a plugin gets the same form as a built-in adapter.
- **Formats are checked before the provider is called** (`CredentialField.CheckFormat`, issue `invalid_format`). Only documented
  prefixes are declared, because every other value is refused. The message never repeats the value.
- **Webhook secrets issued after the URL** (Stripe, Adyen): creating a connection demanded a secret that did not exist
  yet. Now it is added with `rotate_credentials`. Without it every webhook is refused (`ErrMissingSecret`), never
  accepted unverified, and the connection check says what is missing.
- **Settings are fields built from the schema.** Nested settings (the sandbox's profile) stay JSON. The dashboard sends
  text also for numbers and booleans, which `validateSettings` accepts; only what changed is sent.
- **Rotation of one credential**: the API always took a subset, the dashboard demanded all.
- **Live tests refund up to 100.00 instead of 1.00**: PayU's test server fails every refund below INR 100.
- **Run against real test accounts on 2026-12-20:** Razorpay (live suite, and a card payment in a browser from PayMesh's checkout,
  looked up and refunded) and Stripe (live suite with disputes and mandates, and a hosted card payment with currency conversion,
  refunded). This showed that `.pm-alert` ignored `hidden`, so the handoff page always showed "could not be opened".
- **Not done:** the other four, which need a merchant's own test accounts (no provider publishes keys meant for
  everybody), and webhooks delivered by the providers themselves, which need a public address.

### 10.63 Live connections are proved before customers use them

Asked for before launch: no gateway goes live untested. The connection check (§10.62 and before) only warned; now it decides.

- **Where:** at the two moments a live connection becomes open to customers: created `active`, and `enable`. Both answer
  `connection_not_verified` (409, `details.open_checks`) until `GET .../verification` says `verified`. The check is read in the
  same transaction that holds the row lock, so a check reset by a rotation cannot slip through.
- **Not retroactive:** active connections stay active, also when new credentials start the check again. Closing a working
  provider because a key was rotated would stop payments; the check page shows what is open.
- **Skipping is a decision, not a default:** `skip_check` needs a `skip_check_reason` (10 to 500 characters) and, for a dashboard
  user, a recent re-authentication. The audit event keeps the reason and the open checks. A reason without `skip_check` is
  refused, so a typo cannot pass for a decision. Test connections are never held back.
- **Created live without a status:** refused instead of quietly made `disabled_for_new_payments`: a script that expects an active
  connection would otherwise fail later with no eligible provider, far from the cause.
- **SDKs:** `enable` keeps its signature; skipping is a separate method (`EnableSkippingCheck`, `enableSkippingCheck`), and keyword
  arguments in Python.

### 10.64 Go-live report

The going-live checklist was a manual list of about fifty items. Many of them PayMesh can answer itself, so it does.

- **Where:** `internal/golive`, `GET /v1/admin/go_live`, and the dashboard page **Go live** (`/go-live`). It reads the live
  environment and the instance settings in one read-only transaction; nothing is stored, so the page is always current.
- **Always live:** the report is about going live, so it reads live mode whatever mode the request or the dashboard is in. A
  test-mode API key is refused, like other routes that would show live data to a test credential; dashboard owners, admins
  and developers, and unrestricted live secret keys may read it.
- **Fail or warn:** an item fails only when real payments cannot work or are unsafe: no reachable https address, development
  mode, no live connection taking payments, keys refused by the provider, failing deliveries to the merchant's endpoint.
  Everything else is a warning, so the report never blocks a launch the merchant has decided on (`ready` means no failure).
- **Connection check:** reused from §10.63 through `connections.Service.States`, so the report and the connection page agree.
  A connection enabled with `skip_check` is a warning naming the open steps.
- **Routing policy:** only a warning with two or more live connections. With one, routing has nothing to decide.
- **Instance items** come from the process configuration (`golive.Instance`); their `fix` is empty, since they are environment
  variables, not dashboard settings.
- **Not checked:** provider KYC, settlement accounts, legal pages and backups. The report links to the checklist for them.

### 10.65 Go-live from the command line and the Home page

The go-live report (§10.64) is only useful when someone looks at it. Two more places now show it.

- **`paymesh go-live`:** an API command like `paymesh payments`, so it works against any installation with a live secret key
  and needs no database access. Exit statuses are for pipelines: `0` ready, `3` not ready (`--strict`: also with warnings),
  `1` an error, `2` usage. Items of a group the CLI does not know (a newer server) are printed under "Other", not dropped.
- **`paymesh doctor`:** the server items come from `golive.InstanceItems`, the same function the API uses, so both always
  agree. They only warn: doctor runs on development machines too, where development mode and a local address are right.
- **Home:** a notice only while an item must be fixed, not for warnings, so the Home page does not nag every visit. It asks
  only for the roles that may read the report, and stays silent when the report cannot be loaded.
- **Self-hosting guide:** "Use your own PostgreSQL": where the data lives, and the five steps for a managed or existing
  database. PayMesh never creates the database or roles itself.

### 10.66 Outside monitoring (heartbeat)

PayMesh's alerts (§14.3) come from the worker and the database, so they cannot report that either is down. A dead man's
switch outside PayMesh can.

- **As a job, not a goroutine:** `heartbeat.ping` is a cron job, so a ping proves that PostgreSQL answers, the cron scheduler
  runs and a worker claims jobs, and there is one ping per interval for the whole installation. A goroutine would keep
  pinging from a process whose job runner had stalled.
- **Keeping up, not just alive:** before pinging it reads the age of the oldest undispatched outbox event and of the most
  overdue unclaimed job (the heartbeat's own row is claimed, so it does not count). Above `PAYMESH_HEARTBEAT_MAX_LAG` it
  stays silent, or pings `PAYMESH_HEARTBEAT_FAIL_URL` with the problems when that is set.
- **Never retried:** a monitor that is down is logged and counted (`result="error"`); the next interval pings again. Retries
  would only pile up late pings.
- **The URL is a secret:** monitors put their token in the path. It is never logged (transport errors drop the URL),
  `doctor` shows `[set]`, redirects to another host are not followed, https is required outside development except for a
  monitor on this host, and a user name or password in it is refused.
- **Body:** `status`, `problems`, both lags, replica and version. No tenant data, so a third-party monitor learns nothing
  about payments.
- **Go-live:** a new server item, `outside_monitoring`, a warning without a heartbeat. Deploy files: Compose variables,
  Helm `heartbeat.*` with Secret keys.

### 10.67 Batch rows made at once

A batch made one row at a time, so 1,000 refunds at a provider answering in 600 ms took ten minutes of one worker.

- **Four at a time per batch** (`batches.Service.Parallel`). Each chunk of 50 pending rows is split into groups; workers take
  whole groups. A group is the rows that refund one payment (`payment_id`) or one order (`order_id`), in row order: the
  payment row lock would make them safe anyway, but whether the second refund of a payment fits must not depend on which
  goroutine wins. Payment links are independent rows.
- **First problem stops the chunk:** rows already started finish, none starts after it. The error (retry later, a limit to wait
  for, a row PayMesh failed) or the halt (the creator lost the right) is handled as before, once.
- **Refund limits:** unchanged and already safe: the 24-hour sum is read under an advisory lock per actor and currency.
- **Pool:** the batches of one process share seats for a quarter of its database pool (5 of 20), so payments keep the rest.
  The installation-wide limits stay (4 batches at once, 2 per account and mode, through advisory locks), so at most 16 rows
  are made at once in the whole installation, and fewer on a server with a small pool.
- **Test:** `TestBatchRowsInParallel` gives the sandbox 400 ms per call: 18 rows take about 2 s instead of more than 7 s,
  rows 17 and 18 (one payment) are made in order, and a key's limit admits exactly three of six rows made at once.

### 10.68 Changing API keys, and rolls that keep their budget

A key's `daily_refund_limit` was set at creation only, rolling a key gave the new key an empty 24-hour budget, and a batch
stopped when the key that created it stopped working, even after a roll had replaced it.

- **`PATCH /v1/admin/api_keys/{id}`** changes `name`, `daily_refund_limit` (`null` removes it) and `ip_allowlist` (`[]`
  removes it). Scopes and kind never change. Only an active key that was not rolled is changed (409 otherwise). Lifting a limit
  (raising or removing the refund limit, allowing addresses the allowlist did not) goes through `mayHandOut`, as creating such
  a key would; any change of a limit is refused to a key that has limits itself (`refuseLimitedKey`). Live keys need
  re-authentication (`keyManager`). Audited as `api_key.updated` with `from`/`to` per field; an update that changes nothing
  writes nothing.
- **Key family** (`auth.KeyFamily`): the keys linked by `rolled_to`, walked both ways with a recursive query (index
  `api_keys_rolled_to_idx`, migration 0057), oldest first. The refund limit is summed over the refunds of the whole family and
  serialised on the oldest key's advisory lock (`RefundParams.RefundBudgetActors`), which a later roll does not change. An
  update writes the refund limit and the allowlist to every key of the family, so an old key in its overlap follows them.
- **Update vs roll:** both lock the key row (`lockKey`, `FOR UPDATE`) first, so a roll never copies a limit from before an
  update that committed after it read the key.
- **Batches** follow the roll only when it handed over (`auth.HandedOver`, column `roll_handover`, migration 0057): set by a roll
  with an overlap, cleared when the old key is revoked. A roll with no overlap is the runbook's step for a leaked key, so the
  batches a thief started with it stop, as before. The key reached that way is checked (validity, scopes, limit): a revoked
  replacement stops the batch, even while the creator still works in its overlap.
- **Not covered:** the limit is read before the advisory lock, so a refund being checked while the limit changes uses the old one.
- **Tests:** `TestKeyFamilyAndUpdate`, `TestUpdateAPIKey`, `TestAllowlistNarrows`, `TestReview40BatchOfARolledKey`, the SDK request
  tests and `ApiKeysTab.test.tsx`.

### 10.69 Customers update their details in the portal, and portal links are listed

Migration 0058, `internal/checkout/portal.go` (`handlePortalDetails`, `ListPortalSessions`), `customers.EmitUpdated`,
guide `docs/guides/customer-portal.md`, threat model T36.

- **Opt-in per link.** `allow_details_update` is stored on the session (default false); the form and its POST route
  (`POST /portal/{cps_id}/details`) exist only for such a link (404 otherwise). Opening the portal already needs
  `customers:write`, which is what the change does, so no new scope.
- **Masked, not shown.** The form shows the current values masked with the same helpers as `Render(false)`; the page never
  holds the details in full, so a link with the form discloses no more than one without it. Empty fields are left as
  they are; there is no way to clear a field from the portal.
- **Same rules as the API.** The form builds `customers.Params` and calls `Store.Update` (validation, normalisation). A tax
  number sent without an address is checked as a GSTIN when the stored address is in India or missing, as the API does
  with the stored country. A validation error maps its `param` to a message on the page (`?problem=`); anything else
  shows a general one. The secret comes from the form, as for removing a method, so a cookie alone changes nothing.
- **`customer.updated` event and audit.** Emitted by both `PATCH /v1/customers/{id}` (`via: api`) and the portal
  (`via: customer_portal`) in the same transaction as the update, with the masked object and the sorted
  `changed_fields`; `Sequence` is `updated_at` in microseconds. Audited with the portal link as system actor and the IP.
- **Rate limits** (`policy.go`): 10 saves a minute per IP and 10 an hour per link.
- **List.** `GET /v1/customer_portal/sessions?customer=&status=open` (scope `customers:read`), keyset by `(created_at, id)`
  newest first, without `url`. `status` is computed when read (`open`, `expired`, `revoked`); `last_used_at` is set when the
  page is opened. The dashboard lists open links on the customer's page with **Expire**.
- **Not covered:** a customer cannot clear a field or add a payment method; issued invoices keep the details they were
  issued with.
- **Tests:** `TestCustomerPortalDetails`, the contract test, the SDK request tests and `CustomerPortal.test.tsx`.

### 10.70 Daily plans

Migration 0059 (plans frequency check), `internal/subscriptions/schedule.go` (`periodStart`, `retryDelays`, `closesCycle`,
`dailyMandate`), guide `docs/guides/subscriptions.md#daily-plans`.

- **Periods** are `anchor + n days` in the subscription's time zone, so the billing hour survives a clock change (a 23- or
  25-hour period). Charge lines name the day the period starts (`dates`).
- **UPI uses `as_presented`.** A daily UPI mandate has a bank cycle of one day, and the debit requested today is executed
  after the next-day pre-debit notice, in tomorrow's cycle, where tomorrow's own debit then fails; moving the request a day
  earlier (as `closesCycle` does at month ends) is impossible when every day ends a cycle. So a subscription that creates
  its mandate asks for `as_presented` when the plan is daily and the method UPI (`bank_cycles` false), and `checkMandate`
  refuses a given daily plan's UPI mandate with bank cycles. Cards keep a daily mandate; providers that do not list daily in
  `MandateCaps.Frequencies` (Razorpay cards) refuse it at mandate creation.
- **One retry, 6 hours later.** Three retries over days would run into the next periods (the existing "never on or after the
  next billing date" rule would drop them anyway); after the retry fails the subscription is `unpaid`, so a customer who
  stopped paying is not debited daily. E-mail and SMS quote the retry's time for daily plans.
- **MRR:** a daily price counts 365/12 a month (`monthsPer`); migration 0040's backfill never saw daily plans.
- **Not covered:** no daily pre-debit summary for the customer beyond what the bank sends; one invoice per paid day.
- **Tests:** `TestDailySchedule`, `TestDailyPlan`, `TestDailyPlanRefusesCycledUPIMandate`, `TestMonthly`,
  `TestDailySubscriptionMail`, the SDK request tests and `Subscriptions.test.tsx`.

### 10.71 Payment page items back into stock

Migration 0060 (`payment_page_order_lines.restocked` with a check `0 <= restocked <= quantity`), `internal/checkout/restock.go`,
guide `docs/guides/payment-pages.md#put-items-back-into-stock`.

- **Explicit, not on refund.** A refund cannot tell which items it is for (partial refunds, a discount spread over the lines),
  and a merchant may refund without getting the item back, so stock changes only through
  `POST /v1/payment_page_orders/{id}/restock` (`payments:write` or `payment_links:write`). Without `lines` everything left goes
  back.
- **Nothing twice.** The order row is locked first (`FOR NO KEY UPDATE`), so restocks of one order queue; the remaining
  quantity is read under that lock, and the check constraint backs it. Items are then locked in id order, as `countPageOrder`
  does after locking the order and the page, so a payment and a restock cannot deadlock. `sold` never goes below 0.
- **Only paid orders** (`409` otherwise): an open order's hold ends when its payment fails or its session closes.
- **Unchanged:** the order's status, the payment, `orders_paid` and `amount_paid` (money, not items). Audited as
  `payment_page_order.restock` with the lines; no webhook event (the caller made the change).
- **Tests:** `TestRestockPageOrder` (incl. parallel restocks), the contract test, the SDK tests and `PaymentPages.test.tsx`.


### 10.72 Security review fixes

A review of authentication, tenant isolation, hosted pages, webhooks, money movement, secrets and deployment.
What it changed (threat model T45 to T49, and T6, T7, T13, T22 corrected):

- **Return links:** `Engine.ReturnLink` / `MandateReturnLink` add `rt=<exp>.<HMAC(TokenKey, id, exp)>` (2 h,
  previous pepper accepted). `Return` and `MandateReturn` put the page token into the redirect only for a valid `rt`;
  otherwise they redirect to the clean page, which needs its cookie. The provider SDK page uses the signed link too.
- **ULIDs:** within one millisecond the random part grows by 1 + 48 random bits instead of 1 (still increasing; on an
  80-bit overflow, about one in 2^32 ids per millisecond, a fresh random part).
- **Chargebacks:** `newRefund` subtracts disputes not `won`/`warning_closed` from the refundable amount under the
  payment lock; transfers refuse a payment with such a dispute.
- **Webhook binding:** `notThisPayment` keeps a webhook from marking an attempt paid when it names another provider
  order or less than the attempt's amount; an inquiry is queued instead (`resolving_by_inquiry` observation).
- **Idempotency:** `idempotency_records.caller` (migration 0061) holds the first caller's actor id. `Begin` takes the
  caller ids; another caller gets `OtherCaller` (`422 idempotency_key_reused`) before any hash, replay or resume. The
  API retries once with the key's roll family. Records without a caller replay to anybody.
- **Scopes:** test payment needs `checkout:write` too (+ live re-auth); live webhook endpoint create, URL change and
  secret rotation need re-auth; customer `email`/`phone` filters need `customers:read_pii`; report recipients are
  masked for test API keys; `tenantActive` refuses new payments, confirmations and mandate set-ups of a suspended
  account (mandate executions excepted).
- **Payment page codes:** `codeGuard` per service: 30 wrong codes per account and environment, one more per 30 s;
  while empty no code is checked.
- **Smaller:** the audit cursor is tenant-scoped; `backup restore` needs `--allow-unencrypted-legacy` for v1 archives;
  dev mode without a pepper requires a localhost base URL; the Helm chart requires `trustedProxies` with an ingress and
  the server warns once about an untrusted private proxy; Compose Prometheus drops `--web.enable-lifecycle`.
- **Left as they are (documented):** sync with read scopes, invoice buyer data after erasure, Compose fallback
  passwords of the optional local-only services, `gopkg.in/yaml.v3` (archived; moving needs a new module download).
- **Tests:** `TestULIDNotGuessable`, `TestOwnRedirectsCarryTheCookie`, `TestMandatePage`, `TestNoRefundOfChargedBackMoney`,
  `TestTransfersSplitAPayment`, `TestWebhookForAnotherOrderOrLessMoneyIsInquired`, `TestReplayOnlyToTheCaller`,
  `TestLiveEndpointChangesNeedReauth`, `TestTestPaymentNeedsCheckoutWrite`, `TestCustomerPIIReadsAreAudited`,
  `TestSuspendedAccountTakesNoPayments`, `TestPaymentPageCodeGuessing`, `TestCodeGuardRefills`, `TestListEnvironment`,
  `TestBackupLegacyFormat`, `TestUntrustedProxyWarnedOnce`.

### 10.73 Moving a subscription to another mandate

- `subscriptions.pending_mandate_id`, `pending_owns_mandate`, `pending_mandate_until` (migration 0062; a partial
  unique index keeps one subscription per pending mandate, like `subscriptions_one_per_mandate`).
- `mandate_change` locks the mandate (existing) or creates it (`CreateMandate` with `OnCreate`), then the
  subscription, in one transaction. `checkSwitch` refuses the same mandate, another customer's, a revoked or ended
  one, a cycled UPI mandate for a schedule not kept in bank cycles, and what `checkMandate` refuses. A new UPI mandate
  is `as_presented` when the subscription has no bank cycles. A replaced pending mandate PayMesh made is withdrawn.
- `onMandate` looks up `pending_mandate_id` first. Active: `switchMandate` swaps `mandate_id`, `owns_mandate`,
  `bank_cycles`, revokes an old mandate PayMesh made (after `revokeGrace`, 3 days, while a charge is `processing`;
  a debit keeps its order id, so it is never sent again on the new mandate), pulls retries forward and resumes a
  subscription paused for its mandate. Revoked/expired/failed: the move is dropped.
- The current mandate ending while a move waits pauses the subscription (`mandate`) instead of ending it; `bill`
  drops a move past `pending_mandate_until` (7 days) and then ends a subscription whose mandate is gone.
- **Closing charge (security review, billing):** a `next_payment` proration followed by a cancellation at the period
  end never reached a next payment, so the upgrade was free. `bill` now writes a last charge of `pending_amount`
  (period start = end = the billing date) and clears `next_billing_at`; `settle` ends the subscription once no charge
  is open (`closing()`). Plan, coupon, cycle and un-cancel changes and pause are refused meanwhile. The customer's
  cancellation e-mail names the amount.
- **Tests:** `TestMandateChange`, `TestMandateChangeCancelExpiryAndRefusals`, `TestMandateChangeOldMandateEndsFirst`,
  `TestMandateChangeNeverApprovedAfterTheOldEnds`, `TestProrationOwedAtCancellation`; dashboard
  `Subscriptions.test.tsx` (two mandate-change tests).

### 10.74 Security review, second round

Four read-only reviews (billing, files and exports, the first round's fixes, crypto, SDKs and denial of service);
threat model T45 to T48 revised, T50 to T56 added.

- **Webhooks:** `notThisPayment` also compares the reference's currency; Razorpay `noteReference` trusts
  `notes[paymesh_ref]` only on payments with an `order_id`. A generic "attempt has an order, webhook none → inquire"
  rule was not added: Cashfree and Stripe payment webhooks carry no order id, and Adyen has no inquiry.
- **Chargebacks:** money-taking statuses only (`needs_response`, `under_review`, `lost`, `accepted`), same currency,
  per charge (dispute insert records the provider payment id in `disputes.metadata`; older disputes count against
  the main charge); dispute insert and status/amount updates lock the payment row. Transfer plans postpone by 6 h
  while a chargeback is open (fail after 150 days, or on lost/accepted).
- **Return links:** mandates until `ApproveBy` + 1 h (≥ 2 h, ≤ `MaxApproval` + 1 h; `CheckReturn` bounds by id
  prefix); `handleMandateProvider` signs; Cashfree `fitURL` drops `rt` past 250 characters (logged).
- **Mandate frequency:** `checkDebitFrequency` under the mandate lock in `Create`; calendar periods (IST for INR);
  reuses `mandate_not_active` with `reason=frequency_exceeded`; test-mode subscription debits exempt
  (`anyFrequency`); index `payments_mandate_executions` (migration 0063).
- **Reconciliation:** non-`provider_api` runs queue `attempt.inquire` / bring `refunds.next_status_check_at`
  forward instead of applying.
- **Exports:** `MaxActive` 3 (transaction lock per tenant; report exports excluded), `MaxRange` 366 days.
- **Denial of service:** stream caps (5/key, 20/tenant, seed 20k); `RateLimits.AuthFailure` peeked before
  authentication, taken on refusal; `LoginNetwork` (/24, /48); a reserved Argon2 slot for known browsers; coupon
  guard per client + per account with atomic `reserve`; memory limiter evicts fullest buckets.
- **Keys and dev mode:** `deriveKey` returns nil without a pepper, so token and page keys are random per process;
  `LocalOnly` requires a loopback listener; `sandbox start` defaults to `127.0.0.1:8080`.
- **Smaller:** `backup verify --scratch-database-url` needs `--allow-unencrypted-legacy` for v1; Helm guard covers
  LoadBalancer/NodePort and refuses `/0`; plugin `docs_url` https only (dashboard links only https); SDKs refuse
  remote `http://` and `.`/`..` ids; subscription closing charge (§10.73).
- **Not done:** binding purpose/owner into the KEK wrap AAD — needs a read-both release before a write-new one so a
  binary rollback can still unwrap; export files still outside the storage quota.

### 10.75 Changing a subscription's frequency

- `planChange` accepts a plan of another frequency without proration, for a billing subscription with a next
  billing date and no planned cancellation. `checkMandate` keeps the mandate rule (`covers`, and no daily plan on a
  cycled UPI mandate).
- `reschedule` re-anchors at the unshifted start of the next period (`periodStart(anchor, old, tz, next_period)`),
  sets `next_period` 0 and the new frequency, then `schedule()` applies the bank-cycle shift. Earlier charges keep
  their periods; `cycles` and `total_cycles` count payments of both plans. `save()` now writes `frequency`.
- MRR is recomputed from the new price and frequency at the change, like a price change. The price e-mail says how
  often it is paid (`NewFrequency`). `plan_change_preview` returns `frequency` and no proration for such a change.
- **Tests:** `TestFrequencyChange`, dashboard `Subscriptions.test.tsx`.

### 10.76 Security review, third round

- **Mandate frequency:** `payments.debit_at` (0064) holds the debit date (now, or a later requested date);
  `checkDebitFrequency` counts `coalesce(debit_at, created_at)`. Subscription debits (`OrderOnce`) are exempt.
- **Auth limiter:** `acceptedCredentials` remembers a sha256 of credentials accepted in the last 15 minutes
  (at most 100k); `authFailureGate` is skipped for them, so one bad client cannot lock out a shared address.
- **Scopes:** coupons whose old or new `applies_to` lists `payment_pages` need a page scope (`allowPages`);
  `exports.RequireRead` checks the read scope per object in exports, downloads and report schedules.
- **Invoices:** `Make` and `CreditNote` attach the idempotency key inside their transaction.
- **Transfers:** the used sum counts failed transfers with `codeUnconfirmed`.
- **Mandate moves:** `revoke` skips a mandate a live subscription uses (or is moving to); create refuses a
  pending mandate; `checkSwitch` refuses the pending id again; moving back to a mandate whose metadata names
  the subscription keeps it owned; `nextDebit` (price plus positive pending amount) sets the limit;
  `switchMandate` gives up a move to a mandate another subscription holds; `dropPending` ends a subscription
  paused for its mandate when that mandate is gone.
- **Tests:** `TestMandateChangeReview`, `TestPageCouponsNeedPageScope`, `TestExportNeedsReadScopes`,
  `TestMandateFrequencyLimitsDebits`, `TestAuthFailuresLimitedPerAddress`, `TestTransferSeenAfterGivingUp`.

### 10.77 Refunding a subscription's credit

- `POST /v1/subscriptions/{id}/refund_credit` (credit.go) refunds the credit an ended subscription had left
  (`-pending_amount`), from its paid charges newest first. Each refund is `Engine.CreateRefund` with the new
  `RefundParams.UpTo` (refund what is refundable, at most UpTo); payments that cannot be refunded
  (`payment_not_refundable`, `refund_window_expired`) are skipped, any other error stops and the answer lists
  what was made.
- `subscription_credit_refunds` (0065) links each refund to the subscription. `refundable_credit` is computed in
  `subCols` (only for ended subscriptions with a credit): credit minus linked refunds that are not failed,
  cancelled or reversed, so a refund that fails gives its part back without a hook.
- The link is written in `RefundParams.Within`, in the transaction that locks the payment, after locking the
  subscription (payment → subscription, the order of the debit hooks); the refund is dropped if it exceeds the
  credit left, so concurrent or retried requests never refund more than the credit.
- Refund controls: `api.RefundMaker` modules get `Server.RefundControls` (scope, support limit, key budget,
  live re-authentication), the same code `POST /v1/refunds` now uses; without it the endpoint refuses.
- **Tests:** `TestRefundCredit`, contract test call, dashboard `Subscriptions.test.tsx`, SDK request tests.

### 10.78 Security review, fourth round

- **Receipts:** `PaymentInvoice` and the receipt's invoice link are gone; invoices are reached only through
  PII-gated paths. Caddy drops `rt`. Subscription page actions are exactly `cancel` or `keep`.
- **Refunds:** `checkActorRefunds` sums every currency; a money-taking dispute in another currency counts as the
  whole captured amount of its charge (logged at ingest). `shareOfRefund` takes floor(t·(before+this)/captured) −
  floor(t·before/captured), before being earlier succeeded refunds of the charge with `reverse_transfers`.
- **Subscriptions:** `period_frequency` (0065) is the frequency the running period was billed at; `planChange`
  refuses `next_payment` while it differs from `frequency`, and the preview shows no proration then.
- **Messages:** `requireManage` (webhooks:write + customers:read_pii + mandates:write + live re-auth).
- **Connections:** live re-auth for settings/methods/experimental changes, audit with old and new values, adapter
  hook `CheckSettings`; Cashfree `hosted_checkout_url` limited to Cashfree hosts.
- **Events:** `eventscopes.go` maps event types to read scopes; endpoints, lists, streams, gets and redeliveries
  respect them. **Users:** `invite_url` only when the invitation is not delivered by mail.

