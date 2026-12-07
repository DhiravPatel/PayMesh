# Runbook: webhook backlog

Outbound merchant webhooks are delayed: the outbox is not drained or deliveries are failing.

## Detection

- Alert `PayMeshOutboxLagHigh` (`paymesh_outbox_lag_seconds > 60` for 5 min; delivery SLO is
  99.5% within 60 s to healthy endpoints).
- Alert `PayMeshWebhookDLQNotEmpty` (`paymesh_webhook_dlq_size > 0`).
- Alert `PayMeshJobsBacklog` (`paymesh_jobs_pending`, the due jobs of a kind, growing).
- `paymesh_webhook_deliveries_total{outcome="failed"}` rising; dashboard Webhooks page; endpoint
  auto-disabled after 3 days without success.

## Severity

- SEV-3 when one merchant endpoint is failing (per-endpoint concurrency isolates it).
- SEV-2 when the global outbox lag grows (workers stalled or under-provisioned).

## Immediate containment

1. Distinguish global from per-endpoint: global `paymesh_outbox_lag_seconds` high means workers
   are not keeping up; per-endpoint failures show in
   `GET /v1/admin/webhook_endpoints/{id}/deliveries` with `last_status_code` / `last_error`.
2. Global: check worker replicas are running (`PAYMESH_MODE=worker` or `all`), scale workers
   (Helm: raise the worker replica count or HPA maximum; single-node installs: run an extra
   `paymesh serve worker` process), check `paymesh_db_pool_in_use` for pool exhaustion and
   `PAYMESH_WORKER_CONCURRENCY`.
3. Slow merchant endpoint: it consumes at most 10 in-flight deliveries (SaaS default) and cannot
   stall others. If it is down for a long time, pause it to stop retries:
   `POST /v1/admin/webhook_endpoints/{id}/pause`.

## Data to preserve

- Delivery records for affected endpoints (status code, first 1 KiB of response, errors).
- Outbox lag and job backlog graphs.

## Communication

- Affected merchants: delivery delay, events are not lost (at-least-once), they can recover with
  `GET /v1/events?created[gte]=...`.

## Recovery

1. Drain: lag should fall once workers catch up; deliveries keep the same event IDs.
2. Resume paused endpoints: `POST /v1/admin/webhook_endpoints/{id}/resume`.
3. Redeliver DLQ items after the merchant fixes the endpoint:
   `POST /v1/admin/events/{id}/redeliver` with `{"endpoint_id":"whe_..."}` (audited, same event ID;
   merchants dedupe on it).
4. Verify `paymesh_webhook_dlq_size` returns to 0.

## Reconciliation

- Ask the merchant to compare their processed event IDs against `GET /v1/events` for the window;
  redeliver any missing ones.

## Post-incident review

- Was the lag global or per-endpoint? Worker sizing, DB pool sizing, HPA on `paymesh_jobs_pending`.
- Alert timing vs the 60 s delivery SLO.
