# Adapter development

An adapter teaches PayMesh to talk to one payment provider. Every provider implements the same
contract (adapter contract **2.10**, Go package `adaptersdk` in `adapters/sdk`). The core never
imports provider packages, and adapters never import the core.

## What an adapter does and does not do

An adapter **does**: translate normalized requests into provider API calls; translate provider
responses and webhooks into normalized **observations**; verify provider webhook signatures; map
provider errors; declare capabilities; respect provider rate limits and timeouts.

An adapter **does not**: decide payment state (the state machine does), choose providers, retry
across operations on its own, write to the database, log secrets, or read other tenants' data.

## Module boundary

- Provider code lives only under `adapters/<provider>/` (REQ-ARC-004).
- An adapter imports only the Go standard library and `github.com/paymesh/paymesh/adapters/sdk`
  (plus `gopkg.in/yaml.v3` via the SDK for the manifest).
- Nothing under `adapters/` may import `github.com/paymesh/paymesh/internal/...`, and core code
  under `internal/` may import only `adapters/sdk`, `adapters/all` and `adapters/plugin` (the
  out-of-process protocol), never a provider package.
  These rules are enforced by `depguard` in [`.golangci.yml`](../../.golangci.yml) and fail CI
  (REQ-ARC-003).
- Built-in adapters register themselves through `adapters/all`:

  ```go
  // adapters/all/acmepay.go
  package all

  import (
      "github.com/paymesh/paymesh/adapters/acmepay"
      sdk "github.com/paymesh/paymesh/adapters/sdk"
  )

  func init() { Register(func() sdk.Provider { return acmepay.New() }) }
  ```

## The contract

```go
type Provider interface {
    Code() string                 // stable lowercase identifier, e.g. "acmepay"; never changes
    Info() AdapterInfo            // version, docs URL, reviewed API version, maintainer
    Capabilities(ctx context.Context, conn Connection) (Capabilities, error)
    ValidateCredentials(ctx context.Context, conn Connection) error

    CreatePayment(ctx context.Context, conn Connection, req CreatePaymentRequest) (PaymentObservation, error)
    GetPayment(ctx context.Context, conn Connection, ref PaymentRef) (PaymentObservation, error)

    CreateRefund(ctx context.Context, conn Connection, req CreateRefundRequest) (RefundObservation, error)
    GetRefund(ctx context.Context, conn Connection, ref RefundRef) (RefundObservation, error)

    // Authenticity only; must not parse business fields. Returns a dedupe key.
    VerifyWebhook(ctx context.Context, conn Connection, in WebhookInput) (VerifiedWebhook, error)
    // Converts a verified webhook into zero or more observations.
    ParseWebhook(ctx context.Context, conn Connection, v VerifiedWebhook) ([]Observation, error)
}
```

Optional interfaces, detected by type assertion and cross-checked against `Capabilities` (a
mismatch fails registration): `Capturer`, `Voider`, `Canceller` (`CancelPending`),
`MandateProvider`, `SettlementReporter`, `TransactionLister`, `DisputeProvider`, `DisputeAccepter`, `DisputeLister`,
`DefenseReasoner`, `ReportFetcher`. `HealthProber` and
`MethodRemover` need no capability flag.

`Connection` gives you the connection ID, tenant, environment, a `CredentialAccessor` (secrets are
decrypted lazily per call), validated `Settings`, the core-provided `HTTPClient`, an injectable
`Clock`, and `NotifyURL` (this connection's `/hooks/{provider_code}/{connection_id}` URL).

### References

Send the attempt ID (or a deterministic derivative within the provider's maximum reference length
and charset) to the provider as the merchant reference/receipt/order ID, and derive refund
references from the refund ID. This is what makes status inquiry possible after a lost response
(REQ-DOM-002, REQ-RFD-009). Declare the limits in `PaymentCaps.ProviderReferenceMaxLen` and
`ProviderReferenceCharset`.

### Business outcomes versus errors

Return Go errors **only** for transport or protocol problems. A decline is a
`PaymentObservation` with state `failed` and a normalized failure, and a `nil` error.

Errors are `*AdapterError` values:

| Field | Meaning |
|---|---|
| `Class` | `ErrTimeout`, `ErrConnect`, `ErrRateLimited`, `ErrProviderUnavailable`, `ErrAuthentication`, `ErrBadRequest`, `ErrNotFound`, `ErrProtocol`, `ErrUnsupported`, `ErrCanceled` |
| `ReachedProvider` | `ReachNo`, `ReachYes`, `ReachMaybe` |
| `RetryableSameOp` | Safe to resend the same operation with the same idempotency key |
| `RetryAfter` | From the provider's `Retry-After` (use `ParseRetryAfter`) |
| `ProviderHTTPStatus`, `ProviderCode` | Raw diagnostics |
| `Err` | Wrapped error; must not contain secrets or PII |

`ReachedProvider` decides whether PayMesh may fail over, so get it right:

| Situation | ReachedProvider |
|---|---|
| DNS failure, TCP connect refused, TLS handshake failed | No |
| Documented "not processed" rejection (400 validation, 401, 429) | Yes, treated by the core as a definitive failure |
| Timeout after any request bytes were written | Maybe |
| Connection reset after write | Maybe |
| 5xx response | Maybe, unless the provider documents 5xx as "not processed" |
| Unparseable 2xx | Maybe |

The core's HTTP client records whether the request body was written (`httptrace.WroteRequest`),
so use `conn.HTTPClient` and the SDK helpers rather than guessing.

### Status and error mapping

Write mappings as data, not if-chains, and make them total over the provider's documented values:

```go
var statusMap = map[string]adaptersdk.AttemptState{
    "PAID":    adaptersdk.AttemptSucceeded,
    "ACTIVE":  adaptersdk.AttemptRequiresAction,
    "EXPIRED": adaptersdk.AttemptExpired,
    // every documented status; a test asserts the map is total
}
```

Every documented provider error code maps to a normalized failure code
([error reference](../reference/errors/README.md)). Unmapped codes map to `unknown`, increment
`paymesh_adapter_unmapped_code_total`, and are never failover-eligible (REQ-ERR-001/002).

## Capabilities

`Capabilities` declares methods and flows (with per-method maturity), currencies, countries,
payment features (manual/partial/multiple capture, void, cancel pending, 3DS, save method),
refund features (partial, multiple, instant, status inquiry, window), webhook scheme, idempotency
strength, status inquiry support, and optional mandates, settlements and disputes.

Two declarations matter most for safety:

- `IdempotencyCaps.CreatePayment` / `CreateRefund`: `strong` (the provider documents that a
  repeated request with the same key never creates a second side effect and returns the original
  result), `weak` (duplicate reference rejected, original result not returned; the core uses status
  inquiry), or `none` (never resend).
- `StatusCaps.ByProviderReference` and `VisibilityDelay`: whether, and after how long, a lost
  request can be found by our reference.

Rules:

- A capability is declared `true` only after its conformance test passes against the provider's
  test environment or a dated recorded fixture (REQ-ADP-001).
- The registry refuses an adapter whose optional interfaces do not match its capabilities
  (REQ-ADP-002).
- In live mode, capabilities below `test_account_verified` are excluded from routing unless the
  connection sets `allow_experimental: true` (REQ-ADP-003).

### Saved methods: `Payment.SaveMethod` (contract 2.2)

Declare `SaveMethod` only if the provider can save the card without PayMesh seeing its number and
PayMesh can charge the token later, server to server.

- **Save.** `SetupFutureUsage` is `on_session` or `off_session`. `ProviderCustomerID` is the
  provider's customer record from an earlier save, or empty. A record you create must hold no
  personal data: a payment that never completes leaves it behind.
- **Return** `PaymentObservation.SavedMethodToken` once the payment is authorized or succeeded, in
  the create response or in `GetPayment`. A webhook may leave it out; the core then inquires.
- **Charge.** `SavedMethodToken` and `ProviderCustomerID` come back as you returned them. With
  `OffSession` nobody can answer a challenge: report `authentication_required` as a failure.
- **Remove.** Implement `MethodRemover`. A method the provider no longer knows is a success. With
  `EraseCustomer`, delete the provider's customer record too; `Token` can then be empty.

### Mandates: `Capabilities.Mandates` (contract 2.6)

Declare what the provider can do (methods, flows, currencies, frequencies); the core picks the
connection by it.

- **Create** returns `requires_customer_action` with a next action. PayMesh shows it on its own page.
  `ReturnURL` leads back to that page. Use the `mdt_` reference to recognise your own objects.
- **GetMandate** is also called once a day for active mandates. Return no `State` when you cannot tell,
  and never `revoked` only because the provider does not know the mandate.
- **Execute**: nobody is there, so report a request for authentication as a failure. `GetPayment`,
  `CancelPending` and refunds of a debit get `PaymentRef.Mandate`.
- **Revoke** may return no `State`: the provider accepted it and confirms it later.

### 3-D Secure: `Payment.ThreeDS` and `RequestThreeDS` (contract 2.1)

`CreatePaymentRequest.RequestThreeDS` asks the provider to authenticate the cardholder with 3-D
Secure for this attempt (frictionless or challenge, as the issuer decides). The core sets it on
exactly one kind of request: the re-attempt, on the same connection, of a card payment (card, or
EMI on a card) that was soft-declined with `authentication_required` (06 §6.9.5). It never sets it
for mandate executions or saved-card payments.

- Declare `Payment.ThreeDS: true` only if `CreatePayment` maps `RequestThreeDS` to the provider's
  per-payment "request 3DS" parameter for every card flow you declare, for example Stripe
  `payment_method_options[card][request_three_d_secure]=any`, Adyen
  `authenticationData.attemptAuthentication=always`. 3DS that the provider's hosted page runs on
  its own does not count: without the flag the re-attempt would be soft-declined again.
- When the provider wants a challenge, return `RequiresAction` with the usual redirect or SDK
  `next_action`; a refusal maps to `authentication_failed` or the decline code as usual.
- Prove it with `testkit.CheckThreeDSRequest` (the request carries the 3DS parameter exactly when
  `RequestThreeDS` is set) and keep non-card methods unaffected.
- The core only sends `RequestThreeDS` to adapters that declare `ThreeDS` **and** target contract
  2.1 or later (`adaptersdk.CanRequestThreeDS`): before 2.1 the flag had no request field behind it.

## Manifest

Every adapter ships `manifest.yaml`, embedded and parsed at registration
(`adaptersdk.MustParseManifest`), and shown in the dashboard and in `GET /v1/admin/adapters`:

```yaml
code: acmepay
display_name: AcmePay
version: 0.1.0
contract: "2.16"
maturity: experimental           # planned | experimental | sandbox_verified | test_account_verified | production
provider_api_version: "2026-01-01"
docs_url: https://docs.acmepay.example/
docs_reviewed_at: 2026-11-29
maintainer: your-team
security_contact: security@acmepay-adapter.example
egress_hosts:
  test: [sandbox.acmepay.example]
  live: [api.acmepay.example]
credentials:
  - name: key_id
    label: Key ID
    secret: false
    help: Settings > API keys.   # where to find it
    prefixes: { test: [ak_test_], live: [ak_live_] }  # a key of the other environment is refused
  - name: key_secret
    label: Key secret
    secret: true
  - name: webhook_secret
    label: Webhook secret
    secret: true
    webhook: true
    after_webhook: true          # issued once the provider has the webhook URL; added later
    pattern: "^whsec_"           # documented format (RE2)
setup:                           # what the merchant does in the provider's dashboard, in order
  - Add the webhook URL under Settings > Webhooks and choose the events below.
settings_schema:
  type: object
  properties:
    payment_session_mode: { enum: [hosted, sdk], default: hosted }
rate_limits:
  create_payment: { rps: 20, burst: 40 }   # conservative until confirmed with the provider
  get_payment:    { rps: 20, burst: 40 }
deadlines:
  create_payment: 10s
```

`help`, `prefixes`, `pattern`, `after_webhook` and `setup` need contract 2.16. Declare a prefix or pattern only
when the provider documents it: PayMesh refuses every other value. The dashboard builds the settings form from
`settings_schema`, so give every setting a `description`.

Maturity levels, lowest to highest: `planned`, `experimental`, `sandbox_verified`,
`test_account_verified`, `production`. New adapters start at `experimental`; promotion requires a
passing conformance report attached to the release.

## What the core provides

| Concern | Provided by the core | Your obligation |
|---|---|---|
| HTTP client | Egress allowlist from `egress_hosts`, TLS 1.2+, 3 s connect timeout, deadline from `ctx` | Use only `conn.HTTPClient` |
| Tracing | Span per call with redacted attributes | Add the `provider.operation` attribute |
| Logging | Redacting logger | Never log bodies directly |
| Rate limiting | Token bucket per (connection, operation class) from `rate_limits` | Return `ErrRateLimited` on 429 |
| Concurrency | Semaphore per connection | None |
| Clock | Injectable clock | Use `conn.Clock` / `conn.Now()` |
| Secrets | `CredentialAccessor` | Never copy secrets into long-lived memory or errors |
| Fixtures | Fake provider server, fault transports (`adapters/sdk/testkit`) | Ship fixtures for every mapped status and error |

Default deadlines (overridable in the manifest, bounded by tenant settings):

| Operation | Deadline |
|---|---|
| CreatePayment | 10 s |
| GetPayment / GetRefund | 5 s |
| CreateRefund | 10 s |
| Capture / Void | 10 s |
| VerifyWebhook | 50 ms CPU budget, no network |
| ValidateCredentials | 10 s |

## Webhooks

`VerifyWebhook` runs synchronously in the inbound webhook handler, before anything else reads the
body (REQ-WHI-001). It must use the current secret and, during rotation overlap, the previous one;
enforce the scheme's replay window if it has a timestamp; and return a stable dedupe key (the
provider event ID, or a hash of a stable subset). `ParseWebhook` runs later in a worker; unknown
event types return no observations, not an error.

## Conformance suite

```bash
paymesh adapter test --adapter acmepay --suite offline                         # fixtures only
paymesh adapter test --adapter acmepay --env test --suite full --live-test-account
```

| Suite | Test IDs | Checks |
|---|---|---|
| Registration | CNF-REG-01..05 | Manifest valid, code unique, optional interfaces match capabilities, egress hosts declared, settings schema valid |
| Credentials | CNF-CRD-01..04 | Valid credentials accepted; invalid → `ErrAuthentication`; no secret in error strings or logs |
| Create | CNF-CRT-01..12 | Per declared method/flow: request mapping (amount conversion, reference length/charset, URLs; `RequestThreeDS` when `ThreeDS` is declared), response mapping to each normalized state, `next_action` correctness |
| Status | CNF-STS-01..08 | By reference and by ID; not-found with visibility delay; each provider status maps to exactly one normalized state |
| Reach | CNF-RCH-01..06 | Connect refused → No; timeout after write → Maybe; 5xx → Maybe unless documented; 429 → RateLimited with RetryAfter |
| Idempotency | CNF-IDM-01..04 | strong: resend returns the same provider ID; weak: duplicate reference rejected and detectable; none: core never resends |
| Webhooks | CNF-WHK-01..10 | Valid signature accepted; tampered body, wrong secret rejected; old secret accepted during overlap; replay outside window rejected; stable dedupe key; every subscribed event parses; unknown types ignored; out-of-order handled; no panic on fuzzed input |
| Refunds | CNF-RFD-01..08 | Full, partial, multiple partials, over-refund mapping, status inquiry, refund webhooks |
| Capture/void | CNF-CAP-01..06 | If declared |
| Errors | CNF-ERR-01..03 | Every documented error code has a fixture; unmapped → `unknown` |
| Redaction | CNF-RED-01..03 | No PAN patterns, CVV fields or secrets in logged fixture bodies |
| Money | CNF-MNY-01..04 | Exact conversion for exponents 0, 2 and 3; unsupported exponents rejected |
| Performance | CNF-PRF-01 | `VerifyWebhook` < 1 ms p99 on a 64 KiB body |

The suite writes `conformance-report.json`.

### Live tests

`TestLive` in each adapter's `live_test.go` runs `testkit.RunLive` against the provider's **test**
account: good and wrong credentials, create, resend, status and cancel. It skips without
`--live-test-account` and refuses live keys. Every credential and setting of the manifest is an
environment variable named `PAYMESH_<ADAPTER>_<NAME>`:

```bash
export PAYMESH_RAZORPAY_KEY_ID=rzp_test_...
export PAYMESH_RAZORPAY_KEY_SECRET=...
export PAYMESH_RAZORPAY_WEBHOOK_SECRET=...
paymesh adapter test --adapter razorpay --suite full --live-test-account --report razorpay.json
```

To test several providers at once, `sh scripts/test-providers.sh` creates `.env.providers` (ignored by
git) for your test keys, then runs these tests for every provider that has keys.

Stripe's test cards pay without a browser, so `TestLiveCharge` also covers charge, decline, refund,
capture and void. For the other providers a person pays first, and `TestLivePaid` then looks the
payment up and refunds up to 100.00 of it (pay at least INR 100 at PayU: its test server fails smaller refunds):

1. Pay a test payment through PayMesh with a test connection of the same account.
2. Copy the IDs from the payment's attempt into `PAYMESH_<ADAPTER>_PAID_REFERENCE`,
   `_PAID_PAYMENT_ID` and `_PAID_ORDER_ID`.
3. Set `_PAID_AMOUNT` (minor units) and, if it is not INR, `_PAID_CURRENCY`.

Adyen adds `-manual` or `-direct` to its references and reports results only by webhook, so check
its webhooks in the dashboard as well.

Money: never use floating point. Amounts are integer minor units with exponents from the ISO 4217
table shipped with the binary; convert to provider formats (for example a decimal rupee string)
with integer arithmetic and string formatting only.

## Workflow

1. Scaffold from `adapters/template`:

   ```bash
   paymesh adapter new --code acmepay
   ```

   This creates the manifest, mapping tables, fixtures directory and tests.
2. Fill in the **provider research record** from the provider's official documentation: API
   version, authentication, idempotency semantics, status-by-reference support, webhook signature
   scheme, error codes, rate limits, refund window. Record documentation URLs and the review date.
   Mark anything not confirmed against a test account as **[Unverified]**.
3. Implement the `Provider` methods, starting from recorded fixtures and `testkit`'s fake provider
   server and fault transports.
4. Implement the status and error mapping tables as data.
5. Run `paymesh adapter test --adapter acmepay --suite offline` and `go test ./adapters/acmepay/...`.
6. Get a provider test account; run with `--live-test-account`; commit the recorded fixtures (the
   recorder scrubs secrets).
7. Open a pull request with the conformance report. Maturity starts at `experimental`.

## Out-of-process plugins

An adapter can also run **outside** the PayMesh process, as a plugin: a separate program that answers
the [plugin protocol](../reference/plugin-protocol.md) (spec 05 §5.6). Use one for a provider you do
not want to compile into `paymesh`, for an adapter written in another language, or for third-party
code you would rather not run with the core's privileges. The [plugins guide](plugins.md) explains how
to run, pin, sign and isolate them.

- A Go adapter becomes a plugin with one call: `adapterplugin.Serve(acmepay.New(), manifestYAML)`
  (package `github.com/paymesh/paymesh/adapters/plugin`). Everything in this guide applies unchanged:
  the same contract, manifest, capabilities and tests.
- In another language, implement the protocol directly. [`adapters/plugin/examples/demopay`](../../adapters/plugin/examples/demopay)
  is a complete plugin in Python with the standard library only, with a mock provider and tests.
- `paymesh plugin check --file plugins.yaml` starts the plugins and runs the registration checks
  (handshake, manifest, capabilities against implemented interfaces).

A compiled-in adapter still runs **inside the PayMesh process with the same privileges as the core**:
it can reach every connection's decrypted credentials, the key-encryption key, the pepper and the
database connection, and the manifest's `egress_hosts` allowlist is applied only by the SDK HTTP
client (`sdk.NewHTTPClient`), which a malicious adapter can simply not use. Review compiled-in adapter
code like core code. Third-party code belongs in a plugin, run as its own user with its egress
restricted. If an adapter is suspected, follow the
[malicious adapter runbook](../operations/runbooks/malicious-adapter-plugin.md).

## Versioning

- Adapter semver: major = mapping semantics changed (for example a status now maps differently);
  minor = new capability; patch = fix.
- Attempts record `adapter_version`, but status inquiries for old attempts use the current
  adapter, so mapping changes must stay backward compatible for in-flight attempts or include a
  migration.
- The core supports the current and previous contract major version at the same time.
- Within a major, contract minors only add optional fields and capabilities: the core loads an
  adapter that declares an older minor of its major (for example a `2.0` adapter on a `2.1` core)
  and treats it as not knowing the newer fields; it refuses a newer minor than its own.
- Contract changelog: **2.10** adds `DefenseReasoner` (`Disputes.Reasons`: evidence needs a defence reason
  from the provider's list and a provider document type per file, `EvidenceRequest.Reason` and
  `EvidenceFile.ProviderType`), `Disputes.StatusByWebhook` (the core never calls `GetDispute`),
  `EvidenceRules.NoText` and `.ContentTypes`, and `ReportFetcher` (`Settlement.Reports`) with the
  `ObsReport` observation: a webhook names a report file, the adapter downloads it, the core imports it;
  **2.5** adds `DisputeAccepter`, `DisputeLister`, `EvidenceFile.Type` and
  `DisputeCaps.Rules` (the provider's limits for evidence); **2.4** adds `Settlement.Items` and `ItemsIncluded`, for providers that send a
  payout together with its transactions; **2.3** adds `PaymentObservation.CaptureFailed` (a confirmed capture that did
  not go through) and `Refund.ByPayment` (a refund names one provider payment, not an order);
  **2.2** adds saved methods with a provider-side customer record
  (`ProviderCustomerID`, `OffSession`, `MethodRemover`) and `BillingAddress`/`ShippingAddress`;
  **2.1** adds `CreatePaymentRequest.RequestThreeDS` and redefines
  `Payment.ThreeDS` as "honours `RequestThreeDS`"; **2.0** is the initial contract of this major.
