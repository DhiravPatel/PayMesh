# Service level objectives

Objectives from spec 15 §15.2. They are commitments for PayMesh Cloud and recommendations for
self-hosted operators. SLIs below use the Prometheus metrics in
[metrics reference](../reference/metrics.md) (15 §15.1.2).

## Objectives

| SLO | Objective | SLI (measurement) |
|---|---|---|
| API availability | 99.95% monthly | Non-5xx / all requests, excluding 429 and client errors |
| Create payment PayMesh-added latency | p95 < 50 ms, p99 < 150 ms | Total time minus provider call time |
| Inbound webhook acknowledgement | p99 < 2 s | `/hooks/*` request duration |
| Event delivery | 99.5% within 60 s to healthy endpoints | Outbox created to first successful delivery attempt |
| Unknown resolution | 99% resolved within 15 min where the provider supports status inquiry | `paymesh_unknown_resolution_seconds` |
| Data durability | RPO <= 5 min (Cloud: ~0 for committed transactions), RTO <= 30 min | Backup and restore drills ([backup-restore](backup-restore.md)) |

99.95% monthly availability allows about 21.6 minutes of 5xx-equivalent unavailability per
30-day month.

## SLI queries

```promql
# API availability (ratio of good requests). 4xx (including 429) count as good.
sum(rate(paymesh_http_requests_total{status_class!="5xx"}[30d]))
/ sum(rate(paymesh_http_requests_total[30d]))

# Inbound webhook ack latency p99
histogram_quantile(0.99, sum by (le) (rate(paymesh_http_request_duration_seconds_bucket{route="/hooks/{provider_code}/{connection_id}"}[1h])))

# Unknown resolution within 15 min (900 s bucket must exist in the histogram)
sum(increase(paymesh_unknown_resolution_seconds_bucket{le="900"}[30d]))
/ sum(increase(paymesh_unknown_resolution_seconds_count[30d]))

# Event delivery proxy: outbox lag must stay under 60 s
max_over_time(paymesh_outbox_lag_seconds[5m]) < 60
```

Notes on measurement:

- **PayMesh-added latency** cannot be computed exactly from two histograms. Measure it from traces:
  duration of the `http.server` span for `POST /v1/payments` minus the sum of
  `adapter.<provider>.*` child spans. The metric approximation (server p95 minus provider p95) is
  only a dashboard indicator.
- **Event delivery** within 60 s is measured per event (outbox `created_at` to first successful
  delivery). `paymesh_outbox_lag_seconds` is a leading indicator; the exact SLI is computed from
  delivery records, excluding endpoints that were unhealthy (failing for reasons on the merchant
  side).
- **Unknown resolution** excludes providers without status inquiry by reference
  (`StatusCaps.ByProviderReference = false`), whose unknowns resolve only by webhook or
  reconciliation.

## Error budget policy

- When **50% of the monthly error budget** of a cell is consumed, feature deployments to that cell
  pause; only reliability fixes ship until the burn rate is back under 1.
- When 100% is consumed, a post-incident review is mandatory and the next release must contain the
  corrective actions.
- In SaaS, rollouts go cell by cell with automatic halt on SLO burn (REQ-SAAS-002).

## Burn-rate alerts (multi-window)

For the 99.95% availability objective (error budget 0.05%):

| Severity | Long window | Short window | Burn rate | Budget consumed if sustained |
|---|---|---|---|---|
| Page | 1 h | 5 m | 14.4 | 2% in 1 h |
| Page | 6 h | 30 m | 6 | 5% in 6 h |
| Ticket | 3 d | 6 h | 1 | 10% in 3 d |

```yaml
groups:
  - name: paymesh-slo
    rules:
      - record: paymesh:http_error_ratio:rate5m
        expr: sum(rate(paymesh_http_requests_total{status_class="5xx"}[5m])) / sum(rate(paymesh_http_requests_total[5m]))
      - record: paymesh:http_error_ratio:rate1h
        expr: sum(rate(paymesh_http_requests_total{status_class="5xx"}[1h])) / sum(rate(paymesh_http_requests_total[1h]))
      - record: paymesh:http_error_ratio:rate30m
        expr: sum(rate(paymesh_http_requests_total{status_class="5xx"}[30m])) / sum(rate(paymesh_http_requests_total[30m]))
      - record: paymesh:http_error_ratio:rate6h
        expr: sum(rate(paymesh_http_requests_total{status_class="5xx"}[6h])) / sum(rate(paymesh_http_requests_total[6h]))
      - alert: PayMeshAvailabilityBudgetBurnFast
        expr: paymesh:http_error_ratio:rate1h > (14.4 * 0.0005) and paymesh:http_error_ratio:rate5m > (14.4 * 0.0005)
        labels: { severity: page }
        annotations:
          summary: "PayMesh API is burning its availability error budget fast"
          runbook: docs/operations/runbooks/README.md
      - alert: PayMeshAvailabilityBudgetBurnSlow
        expr: paymesh:http_error_ratio:rate6h > (6 * 0.0005) and paymesh:http_error_ratio:rate30m > (6 * 0.0005)
        labels: { severity: page }
        annotations:
          summary: "PayMesh API availability error budget burn"
```

Equivalent burn-rate alerts apply to the unknown-resolution SLO (1% budget) and the event-delivery
SLO (0.5% budget); for those, alert on the leading indicators `PayMeshUnknownOutcomesHigh` and
`PayMeshOutboxLagHigh` (see [metrics reference](../reference/metrics.md#alerts)).

## Related success metrics (01 §1.11)

Not SLOs but tracked alongside them: double charges caused by PayMesh failover = 0 (SEV-1 class);
unknown outcomes unresolved after 24 h < 0.01% of attempts; time to first sandbox payment
< 10 min.
