# Runbook: PayMesh API key leak

A PayMesh secret (`sk_live_...`) or restricted (`rk_live_...`) key is exposed (public repo, logs,
ticket, client-side code).

## Detection

- Secret scanning alert (GitHub secret scanning for the `sk_live_` prefix, gitleaks in CI).
- Unexpected API activity in `GET /v1/admin/request_logs` or the audit log (unknown IPs, unusual
  refunds).
- Merchant report.

## Severity

- SEV-1 for live secret keys with `refunds:write` or admin scopes.
- SEV-2 for test keys or narrowly scoped restricted keys.

## Immediate containment

1. Roll the key with **zero overlap**: `POST /v1/admin/api_keys/{id}/roll` with an expiry of the
   old key of 0 (REQ-AUTH-003 allows 0 to 7 days). Or delete it: `DELETE /v1/admin/api_keys/{id}`.
   Live key creation requires recent re-authentication.
2. Deploy the new key to the merchant backend.
3. If the key had broad scopes, review and restrict replacement keys (restricted keys, IP
   allowlist).

## Data to preserve

- API request log for the key (7-day retention by default: export it now via
  `POST /v1/admin/exports` or `GET /v1/admin/request_logs`).
- Audit events for actions taken with the key.
- The leak location (commit, URL, paste) and timestamps.

## Communication

- Merchant: key rolled, actions taken with it during exposure.
- If refunds or data reads by an attacker are found: affected customers and legal.

## Recovery

1. Audit the key's API log for the exposure window: refunds created, customer reads (especially
   `expand[]=customer_pii`), connection or webhook endpoint changes.
2. Reverse damage: cancel pending refunds where possible (`POST /v1/refunds/{id}/cancel`), remove
   attacker-added webhook endpoints (`DELETE /v1/admin/webhook_endpoints/{id}`), rotate webhook
   secrets if endpoints were viewed.
3. Remove the key from the leak location (and from git history).

## Reconciliation

- Reconcile refunds over the window against provider records
  (`POST /v1/admin/reconciliation/runs`).

## Post-incident review

- How the key leaked, detection delay, whether least-privilege keys would have limited impact.
