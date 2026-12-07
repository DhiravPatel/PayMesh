# Incident runbooks

One runbook per incident class in spec 15 §15.9, plus suspicious activity. Every runbook has the same sections: Detection,
Severity, Immediate containment, Data to preserve, Communication, Recovery, Reconciliation,
Post-incident review.

| Incident | Runbook | Typical first signal |
|---|---|---|
| Provider outage | [provider-outage.md](provider-outage.md) | `PayMeshBreakerOpen`, success-rate drop |
| Suspected double charge | [suspected-double-charge.md](suspected-double-charge.md) | `payment.duplicate_detected`, recon `duplicate`, customer complaint |
| Spike in unknown outcomes | [unknown-outcomes-spike.md](unknown-outcomes-spike.md) | `PayMeshUnknownOutcomesHigh` |
| Webhook backlog | [webhook-backlog.md](webhook-backlog.md) | `PayMeshOutboxLagHigh`, `PayMeshWebhookDLQNotEmpty` |
| Provider credential compromise | [provider-credential-compromise.md](provider-credential-compromise.md) | Merchant report, provider alert |
| PayMesh API key leak | [api-key-leak.md](api-key-leak.md) | Secret scanning alert |
| Database failover | [database-failover.md](database-failover.md) | `/health/ready` 503, `PayMeshInstanceDown` |
| Bad migration | [bad-migration.md](bad-migration.md) | Errors right after a deploy |
| Malicious or compromised adapter | [malicious-adapter-plugin.md](malicious-adapter-plugin.md) | Egress violations, observations that disagree with status inquiries |
| Cross-tenant exposure | [cross-tenant-exposure.md](cross-tenant-exposure.md) | Test failure, external report |
| Suspicious activity | [suspicious-activity.md](suspicious-activity.md) | `PayMeshRefundBurst`, `PayMeshAuthFailuresHigh`, `access.denied` audit events |
| Clock skew | [clock-skew.md](clock-skew.md) | `paymesh doctor`, signature failures |

## Severity scale

| Severity | Definition | Examples |
|---|---|---|
| SEV-1 | Money or data integrity at risk, or cross-tenant exposure, or full outage | PayMesh-caused double charge, cross-tenant read, all payments failing |
| SEV-2 | Major degradation with a working fallback | One provider down with failover working, webhook delivery delayed > 1 h |
| SEV-3 | Partial degradation, no customer money at risk | Elevated unknowns resolving normally, single merchant endpoint failing |
| SEV-4 | Cosmetic or internal | Unmapped provider codes, dashboard glitch |

## Rules that apply to every incident

1. **Correctness before conversion.** Never take an action that could create a second provider
   payment for a payment whose outcome is unknown. In particular never force a failover while an
   attempt is `unknown`, and never shorten adapter deadlines mid-incident.
2. **Never edit payment rows by hand.** State changes go through the state machine: status inquiry
   (`POST /v1/payments/{id}/sync`), webhooks, reconciliation (`POST /v1/admin/reconciliation/runs`)
   or manual resolution of reconciliation items (`POST /v1/admin/reconciliation/items/{id}/resolve`),
   which is audited.
3. **Preserve before fixing.** Take a database snapshot or `paymesh backup create` before any
   destructive recovery step.
4. **Every manual action is audited.** Verify the audit chain after the incident with
   `paymesh audit verify` or `POST /v1/admin/audit/verify`.

## Useful tools

| Need | Tool |
|---|---|
| Overall health | `paymesh doctor`, `GET /health/details` (admin), Grafana "PayMesh" dashboard |
| One payment's story | `GET /v1/payments/{id}/timeline`, `GET /v1/payments/{id}?expand[]=attempts` |
| Why a route was chosen | `GET /v1/admin/routing/decisions?payment_id=...`, `POST /v1/admin/routing/decisions/{id}/replay` |
| Connection health | `GET /v1/admin/connections/{id}/health`, `POST /v1/admin/connections/{id}/health/override` |
| Force a status inquiry | `POST /v1/payments/{id}/sync`, `paymesh payments sync <id>`, `POST /v1/refunds/{id}/sync` |
| Recover missed events | `GET /v1/events`, `POST /v1/admin/events/{id}/redeliver` |
| Invariants | `paymesh verify invariants [-check-timeout 30m]` (each check read-only; 0 = no limit) |
| Audit | `GET /v1/admin/audit_events`, `paymesh audit verify` |
| Backups | `paymesh backup create/verify/restore` |
| Migrations | `paymesh migrate status` |
