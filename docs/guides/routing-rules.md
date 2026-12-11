# Routing rules

Routing decides which of your provider connections takes each payment, and in what order the
others are tried if failover is allowed. It is configuration, not code: changing a policy never
requires a merchant code change.

Routing never overrides correctness. A policy can choose *where* a payment goes; it cannot make an
unsafe failover happen (see [failover behaviour](failover-behaviour.md)).

## Pipeline

```text
payment context
  [1] Hard eligibility filter  environment, connection enabled, method/flow, currency, amount
                               limits, capability maturity, token portability, mandate binding
  [2] Risk engine              allow / review / block (blocked payments never route)
  [3] Policy rules             first matching rule → strategy + candidate set
  [4] Health filter            breaker open → excluded; half-open → limited share
  [5] Strategy ordering        priority | weighted | lowest_cost | best_success_rate | hybrid | fixed
  [6] Caps and stickiness      daily volume caps, customer stickiness
→ ordered candidates [c1, c2, c3] + explanation; c1 takes attempt 1, the rest are failover candidates
```

Every stage records included and excluded connections with a reason code in the routing decision.

## Policy document

```json
{
  "name": "default-india",
  "description": "UPI to Cashfree, domestic cards to Razorpay, international cards to Stripe",
  "defaults": {
    "max_attempts": 3,
    "failover": {
      "enabled": true,
      "on_codes": ["provider_unavailable", "provider_rate_limited", "upi_bank_unavailable",
                   "netbanking_bank_unavailable", "amount_limit_exceeded",
                   "not_found_at_provider", "provider_configuration_error"]
    }
  },
  "rules": [
    {
      "id": "upi",
      "when": { "all": [ { "field": "payment_method.type", "op": "eq", "value": "upi" } ] },
      "strategy": { "type": "priority", "connections": ["conn_cashfree", "conn_razorpay", "conn_payu"] }
    },
    {
      "id": "domestic-cards",
      "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "card" },
        { "field": "card.issuer_country", "op": "eq", "value": "IN" }
      ] },
      "strategy": { "type": "priority", "connections": ["conn_razorpay", "conn_cashfree"] }
    },
    {
      "id": "international-cards",
      "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "card" },
        { "field": "card.issuer_country", "op": "neq", "value": "IN" }
      ] },
      "strategy": { "type": "priority", "connections": ["conn_stripe", "conn_razorpay"] }
    },
    {
      "id": "big-netbanking-split",
      "when": { "all": [
        { "field": "payment_method.type", "op": "eq", "value": "netbanking" },
        { "field": "amount", "op": "gte", "value": 1000000 }
      ] },
      "strategy": { "type": "weighted", "weights": { "conn_razorpay": 70, "conn_payu": 30 } }
    }
  ],
  "fallback": { "type": "lowest_cost", "connections": "all_eligible" }
}
```

This document is the body of `POST /v1/admin/routing_policies`. Connection IDs in a real policy are
full IDs (`conn_01JD...`). Rules are evaluated in order; the
first matching rule wins. "Cashfree unavailable → Razorpay" is simply the priority list plus the
health filter: when Cashfree's breaker is open, Razorpay becomes first.

The failover settings in `defaults.failover` also accept `after_customer_action` (allow a new
attempt inside an open checkout session after the customer saw a `next_action`) and
`allow_parallel_on_unknown` (off by default; see the failover guide).

## Condition fields

| Field | Type | Source |
|---|---|---|
| `amount` | int (minor units) | Request |
| `currency` | string | Request |
| `payment_method.type` | enum | Request |
| `payment_method.flow` | enum | Request (`upi.flow`, card flow) |
| `card.network` | enum | Token metadata or BIN lookup |
| `card.issuer_country` | ISO 3166 alpha-2 | BIN metadata |
| `card.type` | `credit` / `debit` / `prepaid` | BIN metadata |
| `card.bin` | string (6–8 digits) | Simulation only: PayMesh does not see card numbers, so it never matches a real payment |
| `netbanking.bank_code` | string (IFSC prefix, e.g. `HDFC`) | Request |
| `wallet.provider` | string | Request |
| `customer.id`, `customer.segment` | string | Customer object / metadata |
| `metadata.<key>` | string | Request metadata |
| `time.hour_local`, `time.weekday` | int | Tenant time zone |
| `is_recurring`, `is_mandate_execution` | bool | |
| `channel` | `web` / `app` / `pos` / `api` | Request |

Operators: `eq`, `neq`, `in`, `not_in`, `gt`, `gte`, `lt`, `lte`, `between`, `prefix`, `exists`.
Combinators: `all`, `any`, `not`. Maximum nesting depth 4; maximum 200 rules per policy. A condition is
one combinator or one field: to combine `all` with `any`, nest them. Conditions that can never match,
such as `prefix` with a number, are refused when you activate the policy.

Routing decisions never store personal data: customer fields used in conditions are recorded as
matched / not matched, not as values.

## Strategies

| Strategy | Behaviour | Edition |
|---|---|---|
| `priority` | Ordered list; first healthy eligible connection is c1 | Community |
| `weighted` | Weighted random among healthy eligible connections; the remainder ordered by weight for failover | Community |
| `lowest_cost` | Ordered by estimated fee ascending; ties by priority | Community |
| `best_success_rate` | Ordered by the Wilson lower bound of success rate in the segment | Community (static) / Enterprise (adaptive) |
| `hybrid` | Score = w1·success + w2·(−cost) + w3·(−latency), weights merchant-set | Enterprise |
| `fixed` | Exactly one connection, no failover | Community |

Weighted selection is deterministic per payment: the draw is `H(payment_id ‖ policy_version)`, so
re-evaluating the same payment (for example a confirm retry) picks the same connection, and
simulations are reproducible.

Optional controls per connection: caps (`cap: { daily_amount, daily_count }`, excluded with
`cap_reached` when hit), stickiness (`sticky_by: customer.id` with `sticky_ttl`), and gradual ramps
(`weighted` with a `ramp` schedule; see [switching providers](switching-providers.md)).

- `daily_amount` is counted for each currency separately, in minor units. A cap of 100000 lets through
  INR 1,000.00 and JPY 100,000. `daily_count` counts the payments of all currencies.
- The day is the UTC day. In India it starts at 05:30.
- `min_amount` and `max_amount` of a connection's `limits` apply to every currency, in its minor units.

### Cost

Fees are what you enter per connection; PayMesh never assumes them. The rule that names the most
properties of the payment (method, currency, network and so on) applies:

```
estimated_fee          = floor(amount × percent_bps / 10000) + fixed
estimated_fee_with_tax = estimated_fee + floor(estimated_fee × tax_bps / 10000)
```

Reconciliation compares estimates with the provider's actual fees
(`GET /v1/admin/reconciliation/fee_audit`).

## Eligibility exclusion reasons

A connection is excluded (and the reason recorded) when: `environment_mismatch`,
`connection_disabled`, `method_not_supported`, `currency_not_supported`, `amount_out_of_range`,
`capability_unverified` (maturity below `test_account_verified` in live without
`allow_experimental`), `capability_missing`, `token_not_portable`, `mandate_bound`,
`excluded_by_request`, `previously_failed`, `cap_reached`, `maintenance_window`, and from the
health filter `breaker_open`.

A mandate debit, and a saved card that is not portable, always stay with their own connection, even
when the matching rule lists other connections: only that connection can charge them.

If nothing is left, the API returns
[`routing_no_eligible_provider`](../reference/errors/routing_no_eligible_provider.md) (422) with the
per-connection exclusions in `error.details.exclusions`.

## Per-request overrides

The `routing` field on `POST /v1/payments`:

- `{ "connection_id": "conn_..." }` forces a connection (recorded as `forced_by_request`).
- `{ "policy_id": "rtp_..." }` selects a specific policy.
- `{ "exclude": ["conn_..."] }` excludes connections.

Use these sparingly; they bypass the benefits of central configuration.

## Lifecycle: draft, validate, simulate, activate, roll back

| Step | API | CLI |
|---|---|---|
| Create | `POST /v1/admin/routing_policies` | |
| Edit draft | `PUT /v1/admin/routing_policies/{id}` | |
| Validate | `POST /v1/admin/routing_policies/{id}/validate` → `{valid, issues:[{path, code, message}]}` | `paymesh routing validate rtp_...` |
| Simulate | `POST /v1/admin/routing/simulate` with `{payment:{amount, currency, payment_method, ...}, policy_id?, document?}` | `paymesh routing simulate simulation.json` |
| Activate | `POST /v1/admin/routing_policies/{id}/activate` (creates an immutable version) | `paymesh routing activate rtp_...` |
| History | `GET /v1/admin/routing_policies/{id}/versions` | |
| Roll back | `POST /v1/admin/routing_policies/{id}/rollback` with `{"version": 3}` | |
| Inspect decisions | `GET /v1/admin/routing/decisions?payment_id=pay_...`, `GET /v1/admin/routing/decisions/{id}` | |
| Replay | `POST /v1/admin/routing/decisions/{id}/replay` | `paymesh routing replay rtd_...` |

The CLI commands call these endpoints with `PAYMESH_SECRET_KEY` (or `PAYMESH_API_KEY`). `validate` and `activate` take
the ID of a policy you created through the API or the dashboard; `simulate` takes the request
body as a JSON file (`-` reads standard input). The CLI does not read YAML.

Activation rejects a policy that references a connection of another environment or tenant, has a
rule that can never match (simple cases), a strategy with no connections, weights that do not sum
to more than 0, or no fallback while some enabled (method, currency) combination has no rule. The
previous version stays active when validation fails. In-flight payments keep the version they were
routed with. Activating a live policy from the dashboard requires recent re-authentication.

Simulation runs the real evaluation without persisting anything and returns the decision record:

```json
{
  "policy_id": "rtp_01JD...",
  "policy_version": 7,
  "matched_rule": "upi",
  "strategy": "priority",
  "candidates": [
    { "connection_id": "conn_cashfree", "rank": 1, "health": "closed", "estimated_fee": 0 },
    { "connection_id": "conn_razorpay", "rank": 2, "health": "closed", "estimated_fee": 0 }
  ],
  "excluded": [
    { "connection_id": "conn_payu", "reason": "breaker_open", "since": "2026-11-29T06:58:00Z" },
    { "connection_id": "conn_stripe", "reason": "method_not_supported" }
  ],
  "random_draw": null,
  "evaluation_ms": 0.4
}
```

Routing evaluation is a pure function of its inputs; replaying a stored decision reproduces it.

## Health and circuit breakers

Health is tracked per (connection, method). Only provider-side failures count (timeouts, connect
errors, provider 5xx, rate limits, protocol errors, `provider_error` failure codes); customer
declines and abandonment never do.

| Parameter | Default |
|---|---|
| Window | 60 s rolling (10 × 6 s buckets), at least 20 requests to evaluate |
| Open | provider-failure ratio ≥ 0.5, or 5 consecutive connect errors |
| Open duration | 30 s, doubling on each re-open up to 5 min |
| Half-open | max 5% of eligible traffic, at least 1 and at most 10 requests per window; closes after 5 consecutive successes |
| Degraded | p95 latency > 3 × the 1-hour baseline for 2 windows: deprioritised, not excluded. A payment a minute still tries it, and it recovers when that is fast again |

`GET /v1/admin/connections/{id}/health` shows the state per method. Operators can force a state
with `POST /v1/admin/connections/{id}/health/override`
`{"method":"upi","state":"forced_open|forced_closed|auto"}` (audited).

## Success-rate routing

`best_success_rate` uses `succeeded / (succeeded + failed excluding customer abandonment)` over the
last 24 h with a 6 h half-life, per segment (connection, method, flow, currency, network, issuer
country, amount band), falling back to a parent segment when a segment has fewer than 100 attempts.
Success-rate routing is not enabled for a segment until it has at least 1,000 attempts in the
window, and lift claims must come from an A/B holdout.
