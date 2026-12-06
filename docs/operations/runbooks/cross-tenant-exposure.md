# Runbook: cross-tenant exposure

Data of one tenant was (or may have been) visible to, or modifiable by, another tenant; or test
keys reached live data.

## Detection

- Failing isolation tests (TST-TEN-001..009) in CI or production canaries.
- External report (merchant, researcher via SECURITY.md).
- Anomalies: export containing other tenants' rows, webhook delivered to the wrong tenant,
  inbound webhook accepted for another tenant's connection.

## Severity

**SEV-1 always.**

## Immediate containment

1. Disable the affected feature or endpoint (feature flag, routing at the proxy, or roll back to
   the previous release).
2. If an export or webhook leaked data, revoke download links (`/v1/admin/exports/{id}/download`)
   and pause affected webhook endpoints (`POST /v1/admin/webhook_endpoints/{id}/pause`).
3. Confirm RLS is enabled as defence in depth (TST-TEN-008).

## Data to preserve

- Request logs (`GET /v1/admin/request_logs`, 7-day retention — export immediately), access logs,
  audit events, exports produced, webhook delivery records, and the exact build/commit deployed.

## Communication

- Notify affected tenants per law and contract (DPDP Act / GDPR breach notification timelines,
  data processing agreements). Involve counsel. See docs/legal/regulatory-boundary.md.
- Security advisory via GitHub advisories if self-hosted releases are affected.

## Recovery

1. Fix with a regression test proving isolation; release and roll out.
2. Rotate any secrets exposed (webhook secrets, API keys) for affected tenants.
3. Verify the audit chain: `paymesh audit verify`.

## Reconciliation

- Determine exactly which records were exposed (object IDs, tenants, time window) from logs; no
  payment state changes are made by this runbook unless the exposure modified data, in which case
  use status sync and reconciliation to restore correct state.

## Post-incident review

- Which defence failed (credential-derived tenant, query predicate, RLS, tests), and why the test
  hook rejecting tenant-less queries (TST-TEN-003) did not catch it.
