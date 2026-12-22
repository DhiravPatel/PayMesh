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
- `method` on HTTP metrics is a standard HTTP method or `other`.

## Counters and gauges of several replicas

Counters count in the process where something happened, once, after the database transaction
committed: sum them over instances. Series start at 0 again when a process restarts.

`paymesh_attempts_unknown`, `paymesh_outbox_lag_seconds`, `paymesh_webhook_dlq_size` and
`paymesh_jobs_pending` describe the shared database. Every process (`api`, `worker` and `all`) samples
them every 15 seconds, so they are also there while no worker runs. All replicas report the same
thing: use `max by (<label>)`, never a sum over instances. When a sample fails (a statement may take 2
seconds), that process stops exporting the gauge until the next good sample and counts it in
`paymesh_metric_sample_errors_total`. The counting gauges stop at 100,000 rows.

`paymesh_breaker_state` is each replica's own view; replicas share open breakers every 10 seconds.

## HTTP

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_http_requests_total` | counter | `route`, `method`, `status_class` | Requests served, by route pattern, HTTP method and status class (`2xx`, `4xx`, `5xx`). |
| `paymesh_http_request_duration_seconds` | histogram | `route` | End-to-end server latency, including provider time on synchronous routes. |
| `paymesh_request_logs_dropped_total` | counter | — | Rows of the dashboard's request log dropped because the write queue was full. Not in 15 §15.1.2. |
| `paymesh_rate_limit_fallback_total` | counter | `reason` | Only with `PAYMESH_RATE_LIMIT_STORE=postgres`: rate-limit decisions (API and sign-in) taken by the process's own in-memory buckets because the shared PostgreSQL store could not decide. `reason` is `timeout` (no answer within 50 ms), `error` (the statement failed: database unreachable, table missing) or `backoff` (skipped without a database call during the 1 s after a failure). While it grows, limits are per process again. Not in 15 §15.1.2. |

```promql
# API availability (non-5xx share), 5 m
1 - sum(rate(paymesh_http_requests_total{status_class="5xx"}[5m]))
  / sum(rate(paymesh_http_requests_total[5m]))

# p95 latency of /v1/payments (create and list: the histogram has no method label)
histogram_quantile(0.95, sum by (le) (rate(paymesh_http_request_duration_seconds_bucket{route="/v1/payments"}[5m])))

# Rate-limit decisions not taken by the shared store (postgres mode), per replica, as an
# approximate share of requests (the denominator also counts routes without limits)
sum by (instance) (rate(paymesh_rate_limit_fallback_total[5m]))
  / sum by (instance) (rate(paymesh_http_requests_total[5m]))
```

## Payments and attempts

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_payments_created_total` | counter | `method`, `environment` | Payments created. `method` is `none` while the customer has not chosen one. |
| `paymesh_payment_terminal_total` | counter | `method`, `status` | Payments reaching a terminal status (`succeeded`, `failed`, `cancelled`, `expired`). Late successes count again under `succeeded`. |
| `paymesh_attempts_total` | counter | `provider`, `method`, `outcome` | Attempts by outcome (`succeeded`, `failed`, `cancelled`, `expired`, `unknown`). An attempt that was `unknown` counts again with its real outcome: leave `unknown` out of success rates. |
| `paymesh_attempts_unknown` | gauge | `provider` | Attempts currently in `unknown` that PayMesh is still resolving. Those left to manual review after 7 days of inquiries are not included. |
| `paymesh_unknown_resolution_seconds` | histogram | `provider`, `source` | Time from `unknown` to resolution; `source` is `status_inquiry`, `webhook`, `reconciliation`, `manual` or `sync_response` (the provider's answer arrived after all). |
| `paymesh_failovers_total` | counter | `from_provider`, `to_provider`, `reason` | New attempts created on another connection after a definitive, eligible failure, or next to an unknown one (`reason="parallel_on_unknown"`, only when the routing policy allows it). |
| `paymesh_failover_blocked_total` | counter | `provider`, `reason` | Failover considered and refused: `attempt_unknown`, `not_eligible_code`, `reached_customer`, `max_attempts`, `time_remaining`, `no_alternate` (no other eligible connection), `failover_disabled` (routing policy or a forced connection) or `customer_failure` (declined, abandoned or expired: normal, another provider would not help). |
| `paymesh_refunds_total` | counter | `provider`, `outcome` | Refunds ended, by outcome (`succeeded`, `failed`, `cancelled`). A refund the provider reverses later counts again as `failed`. |
| `paymesh_refunds_created_total` | counter | `environment`, `origin` | Refunds recorded. `origin` is `merchant` (API or dashboard), `duplicate_auto` (PayMesh refunding a duplicate capture) or `provider_auto` (the provider reported a refund PayMesh did not request). Not in 15 §15.1.2. |

```promql
# Payment success rate per method, 1 h
sum by (method) (rate(paymesh_payment_terminal_total{status="succeeded"}[1h]))
  / sum by (method) (rate(paymesh_payment_terminal_total[1h]))

# Provider attempt success rate
sum by (provider) (rate(paymesh_attempts_total{outcome="succeeded"}[15m]))
  / sum by (provider) (rate(paymesh_attempts_total{outcome!="unknown"}[15m]))

# Unknown outcomes right now
max by (provider) (paymesh_attempts_unknown)

# Share of unknowns resolved within 15 minutes (SLO, 15 2)
sum(rate(paymesh_unknown_resolution_seconds_bucket{le="900"}[1d]))
  / sum(rate(paymesh_unknown_resolution_seconds_count[1d]))

# Failover share
sum(rate(paymesh_failovers_total[15m])) / sum(rate(paymesh_payments_created_total[15m]))
```

## Providers and adapters

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_provider_request_duration_seconds` | histogram | `provider`, `operation` | Duration of outbound provider calls (`create_payment`, `get_payment`, `create_refund`, `get_refund`, `capture`, `void`, `cancel_pending`, `create_mandate`, `execute_mandate`, `get_mandate`, `revoke_mandate`, `get_dispute`, `list_disputes`, `submit_evidence`, `accept_dispute`, `list_transactions`, `list_settlements`, `validate_credentials`). |
| `paymesh_provider_errors_total` | counter | `provider`, `operation`, `class` | Failed provider calls by class; a decline is an answer, not an error (`timeout`, `connect`, `rate_limited`, `provider_unavailable`, `authentication`, `bad_request`, `not_found`, `protocol`, `unsupported`, `canceled`). |
| `paymesh_breaker_state` | gauge | `connection_id_hash`, `method` | Circuit breaker state per (connection, method): `0` closed, `1` half-open, `2` open (also when an operator forced it). `connection_id_hash` is the first 12 hex digits of the id's SHA-256: `printf %s conn_... \| sha256sum \| cut -c1-12`. |
| `paymesh_adapter_unmapped_code_total` | counter | `provider` | Failed attempts and refunds whose provider code is not in the adapter mapping table (mapped to `unknown`, REQ-ERR-002). |
| `paymesh_plugin_up` | gauge | `plugin` | `1` while an out-of-process adapter [plugin](../guides/plugins.md) answers, `0` while it is down or restarting (its connections then fail at once and routing moves payments elsewhere). Per process: every replica runs its own plugins. |
| `paymesh_plugin_restarts_total` | counter | `plugin` | Times a plugin was brought back after its process ended or it stopped answering health checks. |
| `paymesh_plugin_egress_denied_total` | counter | `plugin` | Connections a launched plugin tried to open through the egress proxy to a host outside its manifest, or without TLS. Any increase deserves a look: the plugin is misconfigured or misbehaving. |

```promql
# Provider p99 latency per operation
histogram_quantile(0.99, sum by (le, provider, operation) (rate(paymesh_provider_request_duration_seconds_bucket[5m])))

# A plugin down on some replica
min by (plugin) (paymesh_plugin_up) == 0

# Open breakers
count by (method) (max by (connection_id_hash, method) (paymesh_breaker_state) == 2)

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
| `paymesh_webhook_deliveries_total` | counter | `outcome` | Outbound merchant webhook delivery attempts: `succeeded`, `failed`, or `dead` when the delivery is in the dead-letter queue after it. |
| `paymesh_webhook_dlq_size` | gauge | — | Deliveries in the dead-letter queue (`status: dead`). |
| `paymesh_inbound_webhooks_total` | counter | `provider`, `outcome` | Inbound provider webhooks for known connections. Accepted: `ok`. Acknowledged but not processed: `duplicate`, `stale` (signed time older than the dedupe records). Refused: `invalid_signature`, `replay_window` (signed timestamp outside the provider's tolerance), `secret_not_configured`. |
| `paymesh_jobs_pending` | gauge | `kind` | Due jobs waiting for a worker, by kind (status inquiry, delivery, reconciliation, ...); running jobs and jobs scheduled for later do not count. Workers report 0 for every idle kind. The queue depth of the Helm worker HPA is `sum(max by (kind) (paymesh_jobs_pending))`. |
| `paymesh_jobs_tenant_mismatch_total` | counter | `kind` | Jobs refused because a payload id (connection, attempt, refund, operation, ...) belongs to another tenant or environment than the job (12 TST-TEN-005). The job is dead-lettered and an error is logged with `alert=true`. Not in 15 §15.1.2; added as a cross-tenant tripwire. |
| `paymesh_metric_sample_errors_total` | counter | `metric` | Samples of the database gauges that failed or timed out, by gauge. Not in 15 §15.1.2. |
| `paymesh_heartbeat_pings_total` | counter | `result` | Pings to the [outside monitor](../guides/alerts.md#outside-monitoring) (`PAYMESH_HEARTBEAT_URL`): `ok`, `failing` (sent to the fail URL), `skipped` (a check failed and there is no fail URL) or `error` (the monitor did not accept it). Counted by the worker that ran the ping. Not in 15 §15.1.2. |
| `paymesh_heartbeat_last_ok_timestamp_seconds` | gauge | — | Unix time of the last accepted `ok` ping by this process. Not in 15 §15.1.2. |

```promql
# Webhook delivery failure ratio
sum(rate(paymesh_webhook_deliveries_total{outcome!="succeeded"}[15m]))
  / sum(rate(paymesh_webhook_deliveries_total[15m]))

# Refused inbound webhooks per provider
sum by (provider) (rate(paymesh_inbound_webhooks_total{outcome=~"invalid_signature|replay_window|secret_not_configured"}[5m]))

# Duplicate inbound webhooks (webhook storm)
sum by (provider) (rate(paymesh_inbound_webhooks_total{outcome="duplicate"}[5m]))
```

## Database and reconciliation

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_db_pool_in_use` | gauge | — | Connections in use in the process's pool (compare with `paymesh_db_pool_max`). |
| `paymesh_db_pool_max` | gauge | — | Size of the pool (`PAYMESH_DATABASE_MAX_CONNS`). Not in 15 §15.1.2. |
| `paymesh_db_pool_wait_seconds_total` | counter | — | Time spent waiting for a connection, added up over all callers. A rate near or above 1 means the pool is too small. Not in 15 §15.1.2. |
| `go_goroutines` | gauge | — | Goroutines in the process. Not in 15 §15.1.2. |
| `go_memstats_heap_alloc_bytes` | gauge | — | Bytes of heap objects. Not in 15 §15.1.2. |
| `go_memstats_sys_bytes` | gauge | — | Memory obtained from the system. Not in 15 §15.1.2. |
| `go_gc_cycles_total` | counter | — | Completed garbage collections. Not in 15 §15.1.2. |
| `process_start_time_seconds` | gauge | — | When the process started (Unix time). Not in 15 §15.1.2. |
| `process_cpu_seconds_total` | counter | — | CPU time used. Not on Windows. Not in 15 §15.1.2. |
| `paymesh_reconciliation_items_total` | counter | `outcome` | Items of completed reconciliation runs by outcome. A discrepancy that stays open counts again in each run that finds it (`matched`, `missing_in_paymesh`, `missing_at_provider`, `status_mismatch`, `amount_mismatch`, `currency_mismatch`, `duplicate`, `refund_mismatch`, `fee_mismatch`, `unsettled_overdue`, `settlement_mismatch`, `bank_missing`). |

```promql
# Pool saturation per instance
max by (instance) (paymesh_db_pool_in_use / paymesh_db_pool_max)

# Discrepancies (non-matched) in the last day
sum by (outcome) (increase(paymesh_reconciliation_items_total{outcome!="matched"}[1d]))
```

## Security

Signs of abuse (ASVS V7.2, V8.1.4, V11.1.7, V11.1.8, V14.5.1). No label carries an id or a value
the caller chooses; the audit log says who. Not in 15 §15.1.2.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `paymesh_auth_failures_total` | counter | `kind`, `reason` | Failed authentications. `login`, `reauth`, `password_change`, `mfa_enable` and `password_reset`: `bad_credentials`, `locked`, `mfa_failed`, `totp_reused` (an authenticator app code used again), `tenant_inactive`; `password_reset` also `invalid_token`. `invitation`: `invalid_token`, `bad_credentials`, `locked`, `mfa_failed`, `totp_reused`. `api_key`: `invalid_key`, `expired_key` (or revoked), `ip_not_allowed`. `client_secret` (checkout API and hosted pages, also a wrong page token): `invalid_secret`. |
| `paymesh_account_lockouts_total` | counter | `kind` | Lockouts started, by the flow of the last failure. |
| `paymesh_access_denied_total` | counter | `code` | 403 responses by error code. `permission_denied` from an authenticated caller is also logged (`access denied`) and audited (`access.denied`); codes such as `reauthentication_required` are normal use. |
| `paymesh_rate_limited_requests_total` | counter | `class` | Requests refused by a rate limit: `read`, `write` (tenant API limits), `checkout` (per checkout session), `public` (hosted pages and provider webhooks), `login` (sign-in, re-authentication, password reset). |
| `paymesh_http_method_not_allowed_total` | counter | `method` | 405 responses. |
| `paymesh_alert_messages_total` | counter | `type`, `outcome` | [Alert](../guides/alerts.md) messages to `slack`, `teams` and `webhook` channels: `sent`, `retry` (failed, tried again) or `failed` (given up) (worker). |
| `paymesh_refund_bursts_total` | counter | `environment` | Tenants whose refunds of the last hour were far above their own normal, at most once an hour each (worker). [How it is decided](../operations/runbooks/suspicious-activity.md#refund-bursts). |

## Alerts

The alert rules shipped in `deploy/compose/observability/prometheus/alerts.yml` and in the Helm
chart's optional `PrometheusRule` use these names. Thresholds are starting points; tune them to
your traffic. Each alert links to a runbook in `docs/operations/runbooks/`.

| Alert | Intent of the expression | Runbook |
|---|---|---|
| `PayMeshInstanceDown` | `up{job="paymesh"} == 0` for 2 m (scrape failing; often readiness/DB) | [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshHigh5xxRate` | 5xx share of `paymesh_http_requests_total` > 1% for 10 m | [bad-migration](../operations/runbooks/bad-migration.md), [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshBreakerOpen` | a breaker open (`paymesh_breaker_state == 2`, gaps up to 1 m) for 2 m | [provider-outage](../operations/runbooks/provider-outage.md) |
| `PayMeshUnknownOutcomesHigh` | more than 10 `paymesh_attempts_unknown` at one provider for 15 m | [unknown-outcomes-spike](../operations/runbooks/unknown-outcomes-spike.md) |
| `PayMeshFailoverBlockedSpike` | `rate(paymesh_failover_blocked_total[15m])` above 0.1/s for one provider and reason, without `customer_failure` | [provider-outage](../operations/runbooks/provider-outage.md) |
| `PayMeshOutboxLagHigh` | `paymesh_outbox_lag_seconds > 60` for 5 m (event delivery SLO is 60 s) | [webhook-backlog](../operations/runbooks/webhook-backlog.md) |
| `PayMeshWebhookDLQNotEmpty` | `paymesh_webhook_dlq_size > 0` | [webhook-backlog](../operations/runbooks/webhook-backlog.md) |
| `PayMeshInboundWebhookInvalidSignatures` | refused inbound webhooks (`invalid_signature`, `replay_window`, `secret_not_configured`) above 0.05/s for 10 m | [provider-credential-compromise](../operations/runbooks/provider-credential-compromise.md), [clock-skew](../operations/runbooks/clock-skew.md) |
| `PayMeshAdapterUnmappedCodes` | `increase(paymesh_adapter_unmapped_code_total[1h]) > 0` | adapter maintainers (no incident runbook) |
| `PayMeshJobTenantMismatch` | `increase(paymesh_jobs_tenant_mismatch_total[15m]) > 0` (critical) | [cross-tenant-exposure](../operations/runbooks/cross-tenant-exposure.md) |
| `PayMeshJobsBacklog` | more than 1,000 due jobs of one kind and growing, or more than 10,000, for 15 m | [webhook-backlog](../operations/runbooks/webhook-backlog.md) |
| `PayMeshBacklogMetricsFailing` | more than 10 failed samples of one database gauge in 15 m | [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshDBPoolSaturated` | `paymesh_db_pool_in_use` >= 90% of pool for 10 m | [database-failover](../operations/runbooks/database-failover.md) |
| `PayMeshCreateLatencyHigh` | p95 of `paymesh_http_request_duration_seconds{route="/v1/payments"}` above target for 15 m | [provider-outage](../operations/runbooks/provider-outage.md) |
| `PayMeshReconciliationDiscrepancies` | `increase(paymesh_reconciliation_items_total{outcome=~"duplicate\|missing_at_provider\|amount_mismatch"}[1d]) > 0` | [suspected-double-charge](../operations/runbooks/suspected-double-charge.md) |
| `PayMeshRefundBurst` | `increase(paymesh_refund_bursts_total{environment="live"}[15m]) > 0` (critical) | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshAuthFailuresHigh` | more than 50 failures of one `kind` in 10 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshAccountLockouts` | more than 3 lockouts in 30 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshAuthCodeReuse` | more than 3 reused authenticator codes in 30 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshAPIKeyFromBlockedAddress` | any `reason="ip_not_allowed"` in 15 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshAccessDeniedSpike` | more than 100 `permission_denied` in 10 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshSignInRateLimited` | more than 50 requests over the sign-in limits in 10 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshMethodNotAllowedSpike` | more than 100 405 responses in 10 m (info) | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |
| `PayMeshInboundWebhookReplays` | repeated webhooks above 0.5/s and above the accepted ones for 15 m | [suspicious-activity](../operations/runbooks/suspicious-activity.md) |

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
  `create_refund`, `get_refund`, `create_mandate`, `execute_mandate`, `get_mandate`,
  `revoke_mandate`). Webhook deliveries produce
  `webhooks.deliver` spans (endpoint id, event id, HTTP status) whose parent is the trace context
  stored on the outbox event, so they join the request that caused the event; each job execution
  produces a `job.<kind>` span. Logs of traced requests carry `trace_id`. Spans dropped because
  the export queue was full, or lost in failed exports, are logged (at most once a minute) and
  summarised at shutdown.
- Logs (15 §15.1.1): JSON with `ts`, `level`, `msg`, `request_id`, `trace_id`, `tenant_id`,
  `environment`, `component`; payment-path logs add `payment_id`, `attempt_id`, `connection_id`,
  `provider`, `operation`, `duration_ms`, `error_class`.
