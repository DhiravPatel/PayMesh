# Runbook: database failover

The PostgreSQL primary fails or is switched over (Patroni, managed service failover, manual
promotion). PostgreSQL is the only component required for correctness.

## Detection

- `/health/ready` returns 503 (DB unreachable); `/health/live` stays 200 (TST-OPS-002).
- Alerts `PayMeshInstanceDown`, `PayMeshHigh5xxRate` (`service_unavailable`),
  `PayMeshDBPoolSaturated`, `PayMeshBacklogMetricsFailing` (the backlog gauges cannot be read; look for
  locks and slow statements in `pg_stat_activity` when the database is otherwise up).
- Database HA tooling alerts.

## Severity

SEV-1 while writes are unavailable; SEV-2 during recovery verification.

## Immediate containment

1. Let automatic failover complete (Patroni/managed). Do not run two primaries.
2. Kubernetes removes not-ready pods from Services automatically; load balancers should use
   `/health/ready`.
3. Do not restart workers in a loop; they reconnect. Jobs are claimed with `SKIP LOCKED` and
   leases expire after 60 s, so work resumes on reconnect.
4. If failover is to an asynchronous standby, note the possible data-loss window (RPO <= 5 min
   self-hosted target; ~0 with synchronous standby).

## Data to preserve

- Database logs and HA tool logs (timeline of promotion).
- WAL position of old primary at failure (to quantify lost transactions).
- PayMesh logs with `request_id`s that got 5xx during the window.

## Communication

- Merchants: API errors during the window were `503 service_unavailable` / `500 internal_error`;
  retry with the same `Idempotency-Key` is safe.

## Recovery

1. Confirm `/health/ready` is 200 on all replicas and `paymesh migrate status` shows the expected
   version on the new primary.
2. Resolve in-flight unknowns: provider calls in flight during the failover leave attempts
   `request_sent`/`unknown`; the operations recovery job (every 30 s) marks them unknown and
   schedules status inquiries. Check `GET /v1/payments?outcome_uncertain=true` and run
   `POST /v1/payments/{id}/sync` for important ones (TST-OPS-005).
3. If transactions were lost (async standby), provider webhooks and status inquiries will
   re-surface the outcomes; payments that PayMesh no longer knows appear in reconciliation as
   `missing_in_paymesh`.
4. Verify invariants: `paymesh verify invariants`; verify the audit chain: `paymesh audit verify`.

## Reconciliation

- Run reconciliation for all active connections for the day (`POST /v1/admin/reconciliation/runs`);
  investigate `missing_in_paymesh` and `status_mismatch` items.

## Post-incident review

- Failover duration vs RTO 30 min; data loss vs RPO; did idempotency replays behave; did any
  provider call get resent (must not, unless strong idempotency).
