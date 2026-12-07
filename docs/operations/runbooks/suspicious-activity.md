# Runbook: suspicious activity

Someone may be guessing credentials, probing permissions, replaying webhooks or draining money
through refunds. PayMesh detects and reports these; it does not block refunds.

## Detection

| Signal | What it usually means |
|---|---|
| `PayMeshRefundBurst`, audit event `security.refund_burst`, e-mail to the owners | A stolen key or account is refunding, or an unannounced bulk refund |
| `PayMeshAPIKeyFromBlockedAddress` | A leaked key, or servers with a new address |
| `PayMeshAuthFailuresHigh`, `PayMeshAccountLockouts`, `PayMeshSignInRateLimited` | Password or key guessing |
| `PayMeshAuthCodeReuse`, audit reason `totp_reused`, e-mail to the user | A phished code, or the same code typed twice |
| `PayMeshAccessDeniedSpike`, audit event `access.denied` | Someone exploring what a key or account can reach, or an integration without a scope |
| `PayMeshInboundWebhookReplays` | A provider resending, or captured webhooks being replayed |
| `PayMeshMethodNotAllowedSpike` | A vulnerability scanner |

`access.denied` details hold the route, the error code, a `count` and, when the request was refused
before it reached the route, a `reason`: `tenant_header`, `publishable_key` or `ip_not_allowed`. The
first refusal of an actor on a route is written at once. Repeats are added up and written after 1
minute, then 2, 4 and so on up to 1 hour. Each API process writes at most 10 events a minute per
actor and 60 in total; the `access denied` log lines have every refusal.

### Refund bursts

Every 5 minutes the worker looks at the refunds each tenant created in the last hour, separately for
test and live. The usual busy hour is the third-highest of the tenant's daily peak hours in the 28
days before, so a weekly refund run is normal. It is a burst when either

- there are at least 20 refunds and more than 3 times the usual busy hour, or
- in one currency there are at least 3 refunds, worth more than 3 times the usual busy hour and at
  least 20 average refunds (only with 10 or more earlier refunds in that currency).

Automatic refunds of duplicate captures and refunds reported by the provider do not count. A burst is
reported at most once an hour; test bursts are not e-mailed. A monthly refund run is reported each
month.

## Severity

- SEV-1: live refunds nobody can explain, or a live key or owner account in someone else's hands.
- SEV-2: sustained guessing, or lockouts of several accounts.
- SEV-4: scanners, single refusals, an expected bulk refund.

## Immediate containment

1. Find the actor: `GET /v1/admin/audit_events?action=security.refund_burst` (`top_actor`) or
   `?action=access.denied`, then `?actor=<id>` for everything else it did.
2. An API key: follow [api-key-leak](api-key-leak.md). A user: an owner removes them
   (`DELETE /v1/admin/users/{id}`), or they reset their password, which ends every session.
3. Refunds: cancel the pending ones (`POST /v1/refunds/{id}/cancel`) and ask the provider to stop the
   rest. Set `daily_refund_limit` on keys and `refund_limit` on support users.
4. Guessing: block the source addresses at the reverse proxy (audit event and access log `ip`). Check
   `PAYMESH_TRUSTED_PROXIES` first if every address is the same.
5. Webhook replays need no action in PayMesh. If forged webhooks verify, follow
   [provider-credential-compromise](provider-credential-compromise.md).

## Data to preserve

- Audit events and request logs of the actor (request logs are kept 7 days), and the server logs.
- The refunds of the burst window (`window_start` and `window_end` in the audit event).

## Communication

- The tenant's owners: what was seen, which key or user, what was stopped.
- Customers only if their refunds have to be corrected, or their data was read.

## Recovery

1. Issue new keys with the smallest scopes, an IP allowlist and a daily refund limit.
2. Require two-step verification for the team (tenant setting `require_mfa`).
3. Confirm with the tenant which refunds were wanted.

## Reconciliation

- Reconcile the refunds of the window with the provider (`POST /v1/admin/reconciliation/runs`).

## Post-incident review

- How the credential was lost, and how long until the first alert.
- Whether a threshold was too high or too noisy for this traffic.
