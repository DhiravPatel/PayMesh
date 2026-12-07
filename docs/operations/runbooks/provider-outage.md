# Runbook: provider outage

A payment provider (or one method at a provider, for example UPI at Cashfree) is failing or slow.

## Detection

- Alert `PayMeshBreakerOpen` (`paymesh_breaker_state == 2` for a `connection_id_hash`/`method`).
  The hash of a connection: `printf %s conn_... | sha256sum | cut -c1-12`. A breaker that an operator
  forced open alerts too.
- Alerts `PayMeshFailoverBlockedSpike` (its `reason` says why payments fail without failover), `PayMeshCreateLatencyHigh`; dashboard success-rate drop
  (method SR below 7-day same-hour baseline by > 10 points for 15 min with n >= 200, 14 §14.3.3).
- `paymesh_provider_errors_total{provider, class}` rising (`timeout`, `connect`,
  `provider_unavailable`, `rate_limited`); `paymesh_provider_request_duration_seconds` p99 up.
- Event `connection.health_changed` to merchant endpoints; dashboard Home shows breakers open.
- Provider status page.

## Severity

- SEV-2 when failover to a healthy connection is working.
- SEV-1 when no alternate connection exists for a major method, or when unknown outcomes grow
  without resolving.

## Immediate containment

1. Confirm automatic routing around the provider is happening:
   `GET /v1/admin/connections/{id}/health` shows `open` for the affected methods;
   `paymesh_failovers_total{from_provider="<p>"}` is increasing.
2. Confirm failover happens **only on eligible failures**: check a sample of failed-over payments
   with `GET /v1/payments/{id}/timeline`. Attempt 1 must be `failed` with `reached_provider: no`
   or a definitive eligible code (`provider_unavailable`, `provider_rate_limited`,
   `not_found_at_provider`, ...). Payments whose attempt is `unknown` must **not** have a second
   attempt.
3. If the breaker flaps (half-open probes keep failing and hurting conversion), force it open:
   `POST /v1/admin/connections/{id}/health/override` with
   `{"method":"upi","state":"forced_open"}`. This is audited. Do not force `forced_closed` on a
   provider that is still failing.
4. If no alternate exists for a method, consider hiding the method in checkout via routing policy
   rather than letting customers start payments that will fail.
5. Do **not** shorten adapter deadlines: it converts slow successes into unknown outcomes.

## Data to preserve

- Breaker state history and health snapshots (`GET /v1/admin/connections/{id}/health`).
- Sample timelines of affected payments, routing decision IDs.
- Provider error class counts and latency histograms for the window (Prometheus snapshot or
  Grafana export).
- Provider incident reference/ticket number.

## Communication

- Internal: incident channel with affected provider, methods, start time, failover share.
- Merchant (SaaS) or business owners (self-hosted): status update if conversion is affected; note
  that payments in `processing` with `outcome_uncertain: true` will resolve and that they must
  rely on webhooks, not browser returns.
- Provider: open a ticket with request IDs/timestamps (no customer PII).

## Recovery

1. When the provider recovers, remove any manual override:
   `POST /v1/admin/connections/{id}/health/override` with `{"method":"upi","state":"auto"}`.
   The breaker half-opens and closes after 5 consecutive successes.
2. Resolve unknown attempts created during the outage: list payments with
   `GET /v1/payments?outcome_uncertain=true&provider=<p>` and run `POST /v1/payments/{id}/sync`
   (or `paymesh payments sync <id>`) — rate limited to 1 per payment per 10 s. The worker's
   status-inquiry schedule (06 §6.9.4) also continues automatically.
3. Watch `paymesh_attempts_unknown{provider}` return to baseline.

## Reconciliation

- Run reconciliation for the affected connection and day:
  `POST /v1/admin/reconciliation/runs` with
  `{"connection_id":"conn_...","source":"provider_api","period_start":"...","period_end":"..."}`.
- Review `status_mismatch` (late successes, auto-resolved) and `missing_in_paymesh` items; check for
  `duplicate` items (see [suspected-double-charge](suspected-double-charge.md)).
- Confirm merchants received `payment.succeeded` with `late_success: true` for payments that failed
  and later succeeded.

## Post-incident review

- Timeline: provider start/end, breaker open/close times, failover share, blocked failovers by
  reason, unknowns created and resolution times.
- Was any failover done on a non-eligible failure? (Expected: none; any instance is SEV-1 follow-up.)
- Breaker thresholds and half-open behaviour adequate? Alert latency?
- Update the provider's capability/maturity notes if the outage revealed undocumented behaviour.
