# Sandbox and failure simulator

The sandbox lets you build and test a complete integration offline, including the failures that
are hardest to reproduce with real providers: timeouts after acceptance, duplicate and
out-of-order webhooks, late success, outages, rate limits and refund reversals.

Guarantees:

- Runs with no network access and no provider credentials.
- Cannot be enabled on a live-environment connection.
- Every sandbox object has `livemode: false` and `simulated: true`.
- Outcomes are deterministic for a given input and scenario. Time-based behaviour uses an
  injectable clock that you advance explicitly.

The sandbox is enabled by `PAYMESH_SANDBOX_ENABLED` (default `true` when
`PAYMESH_ENVIRONMENT_MODE=development`, `false` otherwise).

`paymesh sandbox start` runs everything on your machine. It needs only an empty PostgreSQL
database in `PAYMESH_DATABASE_URL`; it applies the migrations, creates a tenant, owner, test keys
and sandbox connection, prints them, and serves API, worker and dashboard. Later starts reuse
what exists. The master key and uploaded files are kept in `~/.paymesh` unless you configure
other places.

## What the simulated provider includes

- Its own state store (`sandbox_*` tables) and its own signed webhook sender
  (`PayMesh-Sandbox-Signature`, same HMAC format as outbound PayMesh webhooks).
- Hosted pages under `/sandbox/...` (test environment only): a provider checkout page for
  redirect methods, a UPI approval page and a 3-D Secure challenge page. While a payment waits for
  the customer, each page offers **Approve**, **Decline** and **Abandon (close without
  answering)**; after success it offers **Open a dispute (chargeback)** and **Refund at the
  provider**. After an action the browser goes back through PayMesh to the payment's
  `return_url`, as it would after a real provider page.
- In test mode, PayMesh's hosted checkout page (`checkout_url`) links to the UPI approval page
  with **Open the sandbox simulator**, because there is no real UPI app to approve in. Redirect
  methods (cards, net banking) reach the provider checkout page through the page's usual
  **Continue to ...** button. UPI QR payments show the same simulator link under the code, and so
  does the embedded checkout (checkout.js). UPI collect payments have none: use a magic VPA such as
  `success@sandbox`, or a scenario `customer` step.

## Magic values

The last two digits of the amount (in minor units) select the behaviour.

| Trigger | Example | Outcome |
|---|---|---|
| Amount ending `00` | `250000` | Success after customer action |
| Amount ending `01` | `250001` | Immediate decline: `card_declined` (cards) / `upi_customer_declined` (UPI) |
| Amount ending `02` | `250002` | `insufficient_funds` |
| Amount ending `03` | `250003` | Success after a 30 s delay (pending → succeeded) |
| Amount ending `04` | `250004` | Failure after a 30 s delay |
| Amount ending `05` | `250005` | Timeout **before** the provider accepts (connect error) → failover-eligible |
| Amount ending `06` | `250006` | Timeout **after** the provider accepts → `unknown`; status inquiry later returns succeeded |
| Amount ending `07` | `250007` | Same as `06`; status inquiry returns failed |
| Amount ending `08` | `250008` | Provider 503, definitive (not processed) |
| Amount ending `09` | `250009` | Provider 429 with `Retry-After: 2` |
| Amount ending `10` | `250010` | Duplicate webhook ×3 |
| Amount ending `11` | `250011` | Out-of-order webhooks (succeeded, then processing) |
| Amount ending `12` | `250012` | Late success: fails, then succeeds 5 minutes later (clock-driven) |
| Amount ending `13` | `250013` | Webhook never sent; only status inquiry reveals the outcome |
| Amount ending `14` | `250014` | Malformed webhook (bad signature, claiming the payment failed) followed by the valid one |
| Amount ending `15` | `250015` | Status inquiry returns not-found for 60 s, then succeeded (visibility delay) |
| Amount ending `16` | `250016` | 3DS challenge required |
| Amount ending `17` | `250017` | `authentication_required` soft decline, then success with 3DS: a create without 3DS data is soft-declined; PayMesh's 3DS re-attempt on the same connection (or a create with `browser_info`) gets the 3DS challenge page, which `approve` completes. Debits of a mandate are declined, and the customer can pay a subscription charge of this amount themselves |
| Amount ending `18` | `250018` | Manual capture: authorized; capture succeeds |
| Amount ending `19` | `250019` | Authorization expires after 7 simulated days |
| Amount ending `20` | `250020` | `upi_bank_unavailable`, definitive, reported a few seconds after the customer was asked to pay |
| Amount ending `21` | `250021` | Risk rejected by provider (`risk_rejected_by_provider`) |
| Amount ending `22` | `250022` | Provider duplicates the capture (two provider payments for one reference; the second is reported in `duplicate_payment_ids`) |
| VPA `success@sandbox` | | UPI approve |
| VPA `fail@sandbox` | | UPI decline |
| VPA `invalid@sandbox` | | `upi_vpa_invalid` |
| VPA `slow@sandbox` | | Approve after 90 s |
| Refund amount ending `01` | | Refund fails |
| Refund amount ending `06` | | Refund times out after acceptance → `unknown` → succeeded |
| Refund amount ending `12` | | Refund succeeds, then is reversed (`refund.reversed`) |
| Header `PayMesh-Sandbox-Scenario: <name>` | | Overrides magic values with a named scenario |

What to expect from PayMesh for the failure cases (for example: `05` and `08` fail over, `06` never
creates a second attempt, `12` emits `payment.succeeded` with `late_success: true`) is explained in
[failover behaviour](failover-behaviour.md#testing-failover-in-the-sandbox).

Example: test a timeout after acceptance.

```bash
curl -X POST http://localhost:8080/v1/payments -H "Authorization: Bearer $PAYMESH_SECRET_KEY" \
  -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"amount":250006,"currency":"INR","order_id":"order_'$(date +%s)'","payment_method":{"type":"upi","upi":{"flow":"intent"}},"return_url":"https://merchant.example/r"}'
# status: processing, outcome_uncertain: true; a status inquiry then finds it at the provider
```

This depends on the provider's idempotency. The sandbox connection that `paymesh init` and
`paymesh sandbox start` create has `idempotency: weak` ([profiles](#simulated-provider-profiles)),
like most real providers. With `strong`, the default of sandbox connections you add yourself,
PayMesh safely repeats the request at the same provider and gets the original answer, so the
payment never becomes uncertain. Installations from before this setting have a `strong` connection.

## Moving the clock

Scenarios with delays (`03`, `04`, `12`, `15`, `19`, expiry) use the sandbox clock of the test
environment:

```bash
paymesh sandbox clock advance 10m --tenant ten_...   # runs where PayMesh runs: it reads the server configuration
```

or over the API (any machine with a test secret key):

```http
GET  /v1/admin/sandbox/clock
POST /v1/admin/sandbox/clock/advance
{ "duration": "10m" }
```

The clock affects only the test environment of the tenant; live data is never touched.

The sandbox clock moves **simulated provider time** only: scheduled provider-side transitions
(delayed outcomes, late successes, authorization expiry, refund settlement) and simulated webhooks
become due. PayMesh's own timers (payment expiry, status-inquiry schedules, webhook retries) keep
real time, exactly as they would against a real provider whose clock you cannot move. To see a
delayed outcome right away, advance the clock and then call `POST /v1/payments/{id}/sync`.

## Simulated provider profiles

A sandbox connection can emulate a provider's semantics (status vocabulary and webhook shape, not
branding) to test the core against weak provider behaviour. The profile is the
`sandbox_profile` key of the connection's `settings`. Set it when you add a sandbox connection, or
later with a test secret key (this replaces the connection's `settings`):

```bash
curl -X PATCH http://localhost:8080/v1/admin/connections/conn_... \
  -H "Authorization: Bearer $PAYMESH_SECRET_KEY" -H "Idempotency-Key: $(uuidgen)" \
  -H "Content-Type: application/json" \
  -d '{"settings":{"sandbox_profile":{"idempotency":"weak","visibility_delay":"30s"}}}'
```

All keys, as a scenario file writes them (in JSON the names and values are the same):

```yaml
sandbox_profile:
  emulate: razorpay-like     # status vocabulary and webhook shape only
  idempotency: weak          # none | weak | strong
  status_by_reference: true
  visibility_delay: 30s
  webhook_delay: 2s..10s
  webhook_duplicate_rate: 0.05
  webhook_reorder_rate: 0.02
  error_rate_5xx: 0.0
  latency_p50: 300ms
  latency_p99: 2s
```

For example, with `idempotency: none` and `status_by_reference: false`, a timeout after acceptance
must never produce a second provider payment.

`visibility_delay` both declares the provider's window to PayMesh and, when you set it, keeps new
payments invisible to status inquiry for that long (without it, the default 90 s window is only
declared).

### Provider families (`emulate`)

`emulate` makes the simulated provider speak a provider family's language, so you can see how
PayMesh handles that family's status names and webhook bodies before you have an account with
it. The supported families are `razorpay-like`, `cashfree-like`, `stripe-like`, `adyen-like` and
`payu-like`; leave `emulate` empty (the default) for the sandbox's own vocabulary. Any other
value is rejected when you create or update the connection, with the supported families listed.

A family changes exactly two things:

- **Raw provider status.** The provider status PayMesh records for an attempt or refund (on
  webhook, status-inquiry and synchronous observations, and in the attempt timeline) is the
  family's word for the state, as in the tables below.
- **Webhook body shape.** Simulated webhooks use the family's event names, envelope, object
  location, and amount and currency format (minor units, or decimal amounts for `cashfree-like`
  and `payu-like`). Sandbox data the family has no field for travels in the family's metadata
  field (notes, order tags, metadata, additionalData or extra fields).

Everything else is unchanged: normalized states, events, amounts, magic values, scenarios,
delays, duplicates, reordering, 5xx rates, dedupe keys and ordering. **Emulation is not
branding.** Webhooks still carry sandbox ids (`sbx_pay_...`, `sbxevt_...`) and are signed with the
sandbox signature headers (`PayMesh-Sandbox-Signature`, `PayMesh-Timestamp`); customer pages and
URLs stay the sandbox's own, and no provider name or logo is shown to customers. Webhooks queued before a profile change are still
accepted in their original shape.

Mandates always use the sandbox vocabulary. Disputes use the family's vocabulary and webhooks only
for `stripe-like` and `adyen-like`; the other families have no dispute webhooks in PayMesh, so
dispute webhooks keep the sandbox shape. A state the provider never reports keeps the sandbox's
name (marked *sandbox* below).

| State | `razorpay-like` | `cashfree-like` | `stripe-like` | `adyen-like` | `payu-like` |
|---|---|---|---|---|---|
| payment `requires_action` | `created` | `NOT_ATTEMPTED` | `requires_action` | `RedirectShopper` | `pending/initiated` |
| payment `processing` | `attempted` | `PENDING` | `processing` | `PENDING:true` | `pending/pending` |
| payment `authorized` | `authorized` | `authorized` (*sandbox*) | `requires_capture` | `AUTHORISATION:true` | `authorized` (*sandbox*) |
| payment `succeeded` | `captured` | `SUCCESS` | `succeeded` | `CAPTURE:true` | `success/captured` |
| payment `failed` | `failed` | `FAILED` | `requires_payment_method` | `AUTHORISATION:false` | `failure/failed` |
| payment `cancelled` | `cancelled` (*sandbox*) | `VOID` | `canceled` | `CANCELLATION:true` | `cancelled` (*sandbox*) |
| payment `expired` | `expired` (*sandbox*) | `EXPIRED` | `expired` | `EXPIRE:true` | `expired` (*sandbox*) |
| refund `processing` | `pending` | `PENDING` | `pending` | `received` | `pending` |
| refund `succeeded` | `processed` | `SUCCESS` | `succeeded` | `REFUND:true` | `success` |
| refund `failed` | `failed` | `FAILED` | `failed` | `REFUND:false` | `failed` |
| refund reversed | `failed` | `FAILED` | `failed` | `REFUNDED_REVERSED:true` | `failed` |
| dispute `needs_response` | | | `needs_response` | `NOTIFICATION_OF_CHARGEBACK` | |
| dispute `under_review` | | | `under_review` | `INFORMATION_SUPPLIED` | |
| dispute `won` | | | `won` | `PREARBITRATION_WON` | |
| dispute `lost` | | | `lost` | `SECOND_CHARGEBACK` | |

`payu-like` statuses are `status/unmappedstatus`; `adyen-like` ones are `eventCode:success`.

| Family | Webhook body | Event names |
|---|---|---|
| `razorpay-like` | `{"entity":"event","event":...,"payload":{"payment":{"entity":{...}}}}`; refunds under `payload.refund.entity` | `payment.<status>`; `refund.created`, `refund.processed`, `refund.failed` |
| `cashfree-like` | `{"type":...,"event_time":...,"data":{"order":{...},"payment":{...}}}`; refunds under `data.refund` | `PAYMENT_<STATUS>_WEBHOOK`; `REFUND_STATUS_WEBHOOK` |
| `stripe-like` | `{"object":"event","type":...,"data":{"object":{...}}}` with a payment intent, refund, dispute or (expiry) checkout session | `payment_intent.*`, `checkout.session.expired`, `refund.created`/`updated`/`failed`, `charge.dispute.created`/`updated`/`closed` |
| `adyen-like` | `{"live":"false","notificationItems":[{"NotificationRequestItem":{...}}]}` | the `eventCode` (`AUTHORISATION`, `CAPTURE`, `REFUND`, ...; `REDIRECT_SHOPPER` and `REFUND_RECEIVED` for states Adyen does not notify) |
| `payu-like` | a flat object of string fields (`mihpayid`, `txnid`, `status`, `unmappedstatus`, `amount`; refunds `request_id`, `amt`) | `payment:<status>`, `refund:<status>` |

The `emulate-*` scenarios in `test/scenarios/` run a payment and a refund for each family and
assert the raw statuses (`attempts.0.provider_status_raw`, `refund.provider_status_raw`,
`observations_include`).

Every magic value and profile setting above is exercised by a scenario in `test/scenarios/`
(`magic-*`, `vpa-*`, `refund-magic-*`, `profile-*`, `emulate-*`, `sandbox-scenario-header-*`); a
test fails when a value has no scenario.

## Scenarios

Scenarios are YAML files (versioned in `test/scenarios/`) that drive the simulator step by step
and assert the result. Run one file or a whole directory against a development database:

```bash
export PAYMESH_DATABASE_URL=postgres://user:password@localhost:5432/paymesh   # migrated
export PAYMESH_ENVIRONMENT_MODE=development
paymesh sandbox scenario run test/scenarios/
paymesh sandbox scenario run my-case.yaml --json      # machine-readable reports for CI
```

Each run creates a fresh test tenant named `Scenario: <name>` with its own sandbox connections,
so scenarios never see each other's data. The command refuses to run in production mode. It
exits 0 when every scenario passes and 1 otherwise.

```yaml
name: upi-timeout-after-accept-then-webhook-success
tenant: { connections: [cashfree_sbx: {profile: {idempotency: weak}}, razorpay_sbx: {}] }
routing: { strategy: priority, connections: [cashfree_sbx, razorpay_sbx] }
steps:
  - create_payment: { amount: 250000, currency: INR, method: { type: upi, upi: { flow: intent } } }
  - provider: cashfree_sbx
    on: create
    do: accept_then_drop_response
  - expect:
      payment.status: processing
      payment.outcome_uncertain: true
      attempts: 1
      provider_calls: { cashfree_sbx.create: 1, razorpay_sbx.create: 0 }
  - advance_clock: 20s
  - provider: cashfree_sbx
    do: send_webhook
    with: { status: SUCCESS }
  - expect:
      payment.status: succeeded
      events: [payment.created, payment.processing, payment.requires_action, payment.succeeded]
      merchant_webhooks_delivered: 4
      provider_calls: { razorpay_sbx.create: 0 }
```

During `advance_clock` the status inquiry finds the UPI intent waiting for the customer, so the
payment passes through `requires_customer_action` before it succeeds.

### File reference

| Key | Meaning |
|---|---|
| `tags` | Labels. Files tagged `fast` run on every pull request; the nightly build (`PAYMESH_TEST_FULL=1`) runs every file. |
| `gap` | A known product gap: the file states the specified behaviour but is reported as skipped (`SKIP`, with the reason) instead of run. |
| `tenant.connections` | Named sandbox connections, as a list or a map. Each may set `profile` (the provider profile above), `methods`, `currencies` and `sandbox_scenario` (a named scenario applied to every payment created on that connection, like the `PayMesh-Sandbox-Scenario` header but per connection; for example a healthy `success_after_action` second provider in a failover test). Default: one connection named `sandbox`. |
| `routing` | `strategy` (`priority`, `weighted`...), `connections` (order) and `weights`. Default: priority in declaration order. |
| `steps` | The story, one action per step. |

| Step | Arguments |
|---|---|
| `create_payment` | `amount` (required), `currency`, `order_id`, `confirm` (default true), `capture_method`, `scenario` (a named sandbox scenario), `expires_in`, `method` / `payment_method`, `browser_info` (`user_agent`, `accept_header`, `language`, `screen_width`...; with it the sandbox runs 3-D Secure instead of soft-declining amounts ending `17`; without it the soft decline is followed by PayMesh's 3DS re-attempt) |
| `confirm` | optional `payment_method` |
| `capture` | `amount`, `final` |
| `cancel` | `reason` |
| `refund` | `amount`, `speed` |
| `cancel_refund` | none: cancels the latest refund if it has not been sent to the provider |
| `sync` | none: asks the provider for the current status |
| `advance_clock` | a duration (`20s`, `5m`): moves PayMesh's timers and the simulated provider time |
| `settle` | none: waits until background work (webhooks, polling, deliveries) is done |
| `provider` + `on` + `do` | arms a fault for the next call of an operation (`always: true` for every call; `do: none` with `always` clears it) |
| `provider` + `do` | a provider-side action on the current payment: `send_webhook` (`with: {status: SUCCESS|FAILED}`), `approve`, `decline`, `abandon`, `dispute`, `provider_refund` |
| `customer` | `approve`, `decline` or `abandon` (for example the 3-D Secure or UPI step) |
| `expect` | assertions, below |

Any action step can carry `expect_error: <code>` to assert that it fails with that API error code.

Fault steps written directly after an action are armed *before* that action runs, so a file
reads in the order you would tell the story.

Inside a scenario run, simulated provider time stands still between steps: provider-side delays
(the 2 s of `success@sandbox`, the 30 s of amounts ending `03`...) elapse only through
`advance_clock`, and `settle` moves it just far enough to deliver webhooks already scheduled. A
step therefore always observes the same intermediate state, however slow the machine.

Operations (`on`): `create`, `status`, `refund`, `refund_status`, `capture`, `void`, `cancel`,
`mandate_create`, `mandate_execute`.

| Fault (`do`) | What happens | Can PayMesh fail over? |
|---|---|---|
| `connect_refused` | nothing reaches the provider | yes |
| `http_503_not_processed` | the provider answers 503 and documents it as not processed | yes |
| `rate_limited` | 429 with `Retry-After` | yes |
| `credentials_invalid` | 401 | yes |
| `timeout_before_accept` | the request times out before the provider took it | no: outcome unknown |
| `accept_then_drop_response` | the provider processes it; the response is lost | no: outcome unknown |
| `http_502_ambiguous` | a gateway error after the request was forwarded | no: outcome unknown |
| `unparseable_response` | the provider processes it; the 2xx body cannot be parsed | no: outcome unknown |

| Assertion | Meaning |
|---|---|
| `payment.<field>` | a field of the payment object, such as `payment.status` or `payment.amount_refunded` |
| `attempts`, `refunds` | a number checks the count; `attempts.0.status` reads one attempt |
| `refund.<field>` | the latest refund created by the scenario |
| `provider_calls: {name.op: n}` | calls PayMesh made to that connection, faulted ones included |
| `provider_payments: {name: n}` | payments that exist at the simulated provider for this payment |
| `events: [...]` | the exact sequence of events for the payment |
| `events_include: [...]` | events that must appear, in any order |
| `merchant_webhooks_delivered: n` | the payment's events received and verified by the scenario's webhook endpoint |
| `refund_events: [...]` | the exact sequence of events for the latest refund |
| `provider_webhooks_sent: n` | simulated provider webhooks sent for the payment (duplicates and forged copies included) |
| `audit_include: [...]` | audit log actions that must exist for the tenant |
| `attempts.0.provider_status_raw`, `refund.provider_status_raw` | the provider's raw status last recorded for the attempt or refund |
| `observations_include: [...]` | observations recorded on the payment's attempts, as `source:raw status` (for example `webhook:captured`) |

After the last step every run also checks the domain invariants: no over-refund, at most one
succeeded attempt per payment, and never two successful provider payments for one attempt (the
provider's own duplicate of amount `22` excepted).

To run a named scenario from an API call instead of a magic amount, send
`PayMesh-Sandbox-Scenario: <name>` on the create request.

## Webhooks in the sandbox

Sandbox provider webhooks are generated inside PayMesh, so you need no public URL. To receive
PayMesh's own events on your machine, use `paymesh listen --forward-to <url>`
([webhooks](webhooks.md#local-development)). `paymesh trigger payment.succeeded` emits a test event.
