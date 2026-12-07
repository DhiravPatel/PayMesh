# Metrics reference

PayMesh exposes Prometheus metrics at `GET /metrics` on `PAYMESH_HTTP_ADDR` (spec 15 §15.1.2).
Both `api` and `worker` processes expose the endpoint; scrape every replica. Set
`PAYMESH_METRICS_TOKEN` and have Prometheus send `Authorization: Bearer <token>`; without the
token PayMesh answers `401` ([configuration](configuration.md)). Do not expose `/metrics`
publicly either way: the reverse proxy configurations in `deploy/` block it from the internet.

## Label cardinality rules

- No unbounded labels: never payment IDs, order IDs, attempt IDs, customer data, emails, VPAs or
  amounts.
- Connection IDs appear only hashed (`connection_id_hash`) and only on breaker metrics.
- `route` is the router pattern (`/v1/payments/{id}`), never the raw path.
- Tenant labels are used only in self-hosted single-tenant mode, or for SaaS internal aggregation
  with cardinality limits.
- `provider` is the adapter code (`razorpay`, `cashfree`, `sandbox`, ...); `method` is the method
  type (`upi`, `card`, `netbanking`, `wallet`, `emi`, `bnpl`, `bank_transfer`, ...).

## HTTP

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_http_requests_total` | counter | `route`, `method`, `status_class` | Requests served, by route pattern, HTTP method and status class (`2xx`, `4xx`, `5xx`). |
| `paymesh_http_request_duration_seconds` | histogram | `route` | End-to-end server latency, including provider time on synchronous routes. |
| `paymesh_rate_limit_fallback_total` | counter | `reason` | Only with `PAYMESH_RATE_LIMIT_STORE=postgres`: rate-limit decisions (API and sign-in) taken by the process's own in-memory buckets because the shared PostgreSQL store could not decide. `reason` is `timeout` (no answer within 50 ms), `error` (the statement failed: database unreachable, table missing) or `backoff` (skipped without a database call during the 1 s after a failure). While it grows, limits are per process again. Not in 15 §15.1.2. |

```promql
# API availability (non-5xx share), 5 m
1 - sum(rate(paymesh_http_requests_total{status_class="5xx"}[5m]))
  / sum(rate(paymesh_http_requests_total[5m]))

# p95 latency of create payment
histogram_quantile(0.95, sum by (le) (rate(paymesh_http_request_duration_seconds_bucket{route="/v1/payments",method="POST"}[5m])))

# Rate-limit decisions not taken by the shared store (postgres mode), per replica, as an
# approximate share of requests (the denominator also counts routes without limits)
sum by (instance) (rate(paymesh_rate_limit_fallback_total[5m]))
  / sum by (instance) (rate(paymesh_http_requests_total[5m]))
```

Note: `paymesh_http_request_duration_seconds` has only the `route` label, so the second query
selects all methods on `/v1/payments`; filter by route only, or rely on the create-specific
histogram if the implementation adds one.

## Payments and attempts

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_payments_created_total` | counter | `method`, `environment` | Payments created. |
| `paymesh_payment_terminal_total` | counter | `method`, `status` | Payments reaching a terminal status (`succeeded`, `failed`, `cancelled`, `expired`). Late successes count again under `succeeded`. |
| `paymesh_attempts_total` | counter | `provider`, `method`, `outcome` | Attempts ended, by outcome (`succeeded`, `failed`, `cancelled`, `expired`, `unknown`). |
| `paymesh_attempts_unknown` | gauge | `provider` | Attempts currently in `unknown` (outcome not yet determined). |
| `paymesh_unknown_resolution_seconds` | histogram | `provider`, `source` | Time from `unknown` to resolution; `source` is `status_inquiry`, `webhook`, `reconciliation` or `manual`. |
| `paymesh_failovers_total` | counter | `from_provider`, `to_provider`, `reason` | New attempts created on another connection after a definitive, eligible failure. |
| `paymesh_failover_blocked_total` | counter | `provider`, `reason` | Failover considered and refused (for example `attempt_unknown`, `not_eligible_code`, `reached_customer`, `max_attempts`, `time_remaining`). |
| `paymesh_refunds_total` | counter | `provider`, `outcome` | Refunds ended, by outcome. |

```promql
# Payment success rate per method, 1 h
sum by (method) (rate(paymesh_payment_terminal_total{status="succeeded"}[1h]))
  / sum by (method) (rate(paymesh_payment_terminal_total[1h]))

# Provider attempt success rate
sum by (provider) (rate(paymesh_attempts_total{outcome="succeeded"}[15m]))
  / sum by (provider) (rate(paymesh_attempts_total[15m]))

# Unknown outcomes right now
sum by (provider) (paymesh_attempts_unknown)

# Share of unknowns resolved within 15 minutes (SLO, 15 2)
sum(rate(paymesh_unknown_resolution_seconds_bucket{le="900"}[1d]))
  / sum(rate(paymesh_unknown_resolution_seconds_count[1d]))

# Failover share
sum(rate(paymesh_failovers_total[15m])) / sum(rate(paymesh_payments_created_total[15m]))
```

## Providers and adapters

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_provider_request_duration_seconds` | histogram | `provider`, `operation` | Duration of outbound provider calls (`create_payment`, `get_payment`, `create_refund`, `get_refund`, `capture`, `void`, `validate_credentials`, ...). |
| `paymesh_provider_errors_total` | counter | `provider`, `operation`, `class` | Adapter transport/protocol errors by class (`timeout`, `connect`, `rate_limited`, `provider_unavailable`, `authentication`, `bad_request`, `not_found`, `protocol`, `unsupported`, `canceled`). |
| `paymesh_breaker_state` | gauge | `connection_id_hash`, `method` | Circuit breaker state per (connection, method): `0` closed, `1` half-open, `2` open. |
| `paymesh_adapter_unmapped_code_total` | counter | `provider` | Provider error codes not in the adapter mapping table (mapped to `unknown`, REQ-ERR-002). |

```promql
# Provider p99 latency per operation
histogram_quantile(0.99, sum by (le, provider, operation) (rate(paymesh_provider_request_duration_seconds_bucket[5m])))

# Open breakers
count by (method) (paymesh_breaker_state == 2)

# PayMesh-added latency on create (approximation): server p95 minus provider p95
histogram_quantile(0.95, sum by (le) (rate(paymesh_http_request_duration_seconds_bucket{route="/v1/payments"}[5m])))
- histogram_quantile(0.95, sum by (le) (rate(paymesh_provider_request_duration_seconds_bucket{operation="create_payment"}[5m])))
```

The subtraction of two quantiles is only an approximation. The SLO on PayMesh-added latency
(15 §15.2) should be measured from traces (`http.server` span minus `adapter.<provider>.*` spans)
until a dedicated histogram exists.

## Webhooks, outbox and jobs

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_outbox_lag_seconds` | gauge | — | Age of the oldest undispatched outbox row. |
| `paymesh_webhook_deliveries_total` | counter | `outcome` | Outbound merchant webhook delivery attempts (`succeeded`, `failed`, `dead`). |
| `paymesh_webhook_dlq_size` | gauge | — | Deliveries in the dead-letter queue (`status: dead`). |
| `paymesh_inbound_webhooks_total` | counter | `provider`, `outcome` | Inbound provider webhooks: `ok`, `duplicate`, `invalid_signature`, `ignored`. |
| `paymesh_jobs_pending` | gauge | `kind` | Durable jobs waiting to run, by kind (status inquiry, delivery, reconciliation, ...). Used by the Helm worker HPA as the queue-depth metric. |
| `paymesh_jobs_tenant_mismatch_total` | counter | `kind` | Jobs refused because a payload id (connection, attempt, refund, operation, ...) belongs to another tenant or environment than the job (12 TST-TEN-005). The job is dead-lettered and an error is logged with `alert=true`. Not in 15 §15.1.2; added as a cross-tenant tripwire. |

```promql
# Webhook delivery failure ratio
sum(rate(paymesh_webhook_deliveries_total{outcome!="succeeded"}[15m]))
  / sum(rate(paymesh_webhook_deliveries_total[15m]))

# Invalid inbound signatures per provider
sum by (provider) (rate(paymesh_inbound_webhooks_total{outcome="invalid_signature"}[5m]))

# Duplicate inbound webhooks (webhook storm)
sum by (provider) (rate(paymesh_inbound_webhooks_total{outcome="duplicate"}[5m]))
```

## Database and reconciliation

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_db_pool_in_use` | gauge | — | Connections in use in the process's pool (compare with `PAYMESH_DATABASE_MAX_CONNS`). |
| `paymesh_reconciliation_items_total` | counter | `outcome` | Reconciliation items by outcome (`matched`, `missing_in_paymesh`, `missing_at_provider`, `status_mismatch`, `amount_mismatch`, `currency_mismatch`, `duplicate`, `refund_mismatch`, `fee_mismatch`, `unsettled_overdue`, `settlement_mismatch`, `bank_missing`). |

```promql
# Pool saturation per instance
max by (instance) (paymesh_db_pool_in_use) / 20

# Discrepancies (non-matched) in the last day
sum by (outcome) (increase(paymesh_reconciliation_items_total{outcome!="matched"}[1d]))
```

## Alerts

The alert rules shipped in `deploy/compose/observability/prometheus/alerts.yml` and in the Helm
chart's optional `PrometheusRule` use these names. Thresholds are starting points; tune them to
your traffic. Each alert links to a runbook in `docs/operations/runbooks/`.

| Alert | Intent of the expression | Runbook |
|---|---|---|
| `PayMeshInstanceDown` | `up{job="paymesh"} == 0` for 2 m (scrape failing; often readiness/DB) | [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshHigh5xxRate` | 5xx share of `paymesh_http_requests_total` > 1% for 10 m | [bad-migration](../operations/runbooks/bad-migration.md), [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshBreakerOpen` | any `paymesh_breaker_state == 2` for 1 m | [provider-outage](../operations/runbooks/provider-outage.md) |
| `PayMeshUnknownOutcomesHigh` | `sum(paymesh_attempts_unknown)` above threshold, or unknowns > 0.5% of attempts in 15 m (14 §14.3.3) | [unknown-outcomes-spike](../operations/runbooks/unknown-outcomes-spike.md) |
| `PayMeshFailoverBlockedSpike` | `rate(paymesh_failover_blocked_total[15m])` well above baseline | [provider-outage](../operations/runbooks/provider-outage.md) |
| `PayMeshOutboxLagHigh` | `paymesh_outbox_lag_seconds > 60` for 5 m (event delivery SLO is 60 s) | [webhook-backlog](../operations/runbooks/webhook-backlog.md) |
| `PayMeshWebhookDLQNotEmpty` | `paymesh_webhook_dlq_size > 0` | [webhook-backlog](../operations/runbooks/webhook-backlog.md) |
| `PayMeshInboundWebhookInvalidSignatures` | `rate(paymesh_inbound_webhooks_total{outcome="invalid_signature"}[5m]) > 0` sustained | [provider-credential-compromise](../operations/runbooks/provider-credential-compromise.md), [clock-skew](../operations/runbooks/clock-skew.md) |
| `PayMeshAdapterUnmappedCodes` | `increase(paymesh_adapter_unmapped_code_total[1h]) > 0` | adapter maintainers (no incident runbook) |
| `PayMeshJobTenantMismatch` | `increase(paymesh_jobs_tenant_mismatch_total[15m]) > 0` (critical) | [cross-tenant-exposure](../operations/runbooks/cross-tenant-exposure.md) |
| `PayMeshJobsBacklog` | `sum(paymesh_jobs_pending)` growing for 15 m | [webhook-backlog](../operations/runbooks/webhook-backlog.md) |
| `PayMeshDBPoolSaturated` | `paymesh_db_pool_in_use` >= 90% of pool for 10 m | [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshCreateLatencyHigh` | p95 of `paymesh_http_request_duration_seconds{route="/v1/payments"}` above target for 15 m | [provider-outage](../operations/runbooks/provider-outage.md) |
| `PayMeshReconciliationDiscrepancies` | `increase(paymesh_reconciliation_items_total{outcome=~"duplicate\|missing_at_provider\|amount_mismatch"}[1d]) > 0` | [suspected-double-charge](../operations/runbooks/suspected-double-charge.md) |

## Known naming discrepancy

Spec 07 §7.1.2 says an invalid inbound signature increments
`paymesh_inbound_webhook_invalid_signature_total{provider}`, while the metric table in 15 §15.1.2
models the same thing as `paymesh_inbound_webhooks_total{provider, outcome="invalid_signature"}`.
This reference, the dashboards and the alert rules use the 15.1.2 form. If the implementation also
exports the 07 name, treat it as an alias; queries should use
`paymesh_inbound_webhooks_total{outcome="invalid_signature"}`.

## Other signals

- Health endpoints (15 §15.1.4): `/health/live` (process up, no auth), `/health/ready` (DB
  reachable, migrations at expected version, master key loaded; no details), `/health/details`
  (admin only: component status, job backlogs, breaker summary).
- Traces (15 §15.1.3), exported over OTLP/HTTP JSON to `PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT`
  (`/v1/traces`; sampling ratio `PAYMESH_OTEL_TRACES_SAMPLER_ARG`, see the configuration
  reference). `http.server` (attributes `http.route` pattern, `http.request.method`,
  `http.response.status_code`, `paymesh.request_id`, tenant and environment; `/health/*` and
  `/metrics` are not traced) has the child `payments.create` (or `payments.confirm`), whose
  children are `risk.assess` (outcome, rules evaluated), `routing.evaluate` (decision id,
  candidates, selected connection) and `adapter.<provider>.create_payment` (provider, connection,
  attempt, `paymesh.reach`, `paymesh.error_class`), which in turn has an `http.client` span per
  provider request (method, host and status only). Other provider calls produce
  `adapter.<provider>.<operation>` spans (`get_payment`, `capture`, `void`, `cancel_pending`,
  `create_refund`, `get_refund`, `execute_mandate`). Webhook deliveries produce
  `webhooks.deliver` spans (endpoint id, event id, HTTP status) whose parent is the trace context
  stored on the outbox event, so they join the request that caused the event; each job execution
  produces a `job.<kind>` span. Logs of traced requests carry `trace_id`. Spans dropped because
  the export queue was full, or lost in failed exports, are logged (at most once a minute) and
  summarised at shutdown.
- Logs (15 §15.1.1): JSON with `ts`, `level`, `msg`, `request_id`, `trace_id`, `tenant_id`,
  `environment`, `component`; payment-path logs add `payment_id`, `attempt_id`, `connection_id`,
  `provider`, `operation`, `duration_ms`, `error_class`.
