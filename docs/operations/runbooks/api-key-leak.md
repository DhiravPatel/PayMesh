# Runbook: PayMesh API key leak

A PayMesh secret (`sk_live_...`) or restricted (`rk_live_...`) key is exposed (public repo, logs,
ticket, client-side code).

## Detection

- Secret scanning alert (GitHub secret scanning for the `sk_live_` prefix, gitleaks in CI).
- Unexpected API activity in `GET /v1/admin/request_logs` or the audit log (unknown IPs, unusual
  refunds).
- Merchant report.

## Severity

- SEV-1 for live secret keys with `refunds:write` or admin scopes. A live secret key can also
  invite users and change roles and tenant settings, so treat it as an account takeover until the
  recovery review below is done.
- SEV-2 for test keys or narrowly scoped restricted keys. Test-mode keys cannot create, change or
  remove users or change tenant settings (both apply to live too), and only owners and admins can
  create secret keys, so a test key cannot be turned into live access.

## Immediate containment

1. Roll the key with **zero overlap**: `POST /v1/admin/api_keys/{id}/roll` with an expiry of the
   old key of 0 (REQ-AUTH-003 allows 0 to 7 days). Or delete it: `DELETE /v1/admin/api_keys/{id}`.
   Live key creation requires recent re-authentication. Either stops the [batches](../../guides/bulk-operations.md)
   the key created. A roll with an overlap would hand them to the new key: if you rolled with one,
   delete the old key now, which also ends the handover.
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
2. Review users and keys the leaked key created. In the audit log, filter on the key as actor
   (`GET /v1/admin/audit_events?actor=<key id>`) for `user.invited`, `user.role_changed`,
   `user.refund_limit_changed`, `user.removed`, `tenant.updated`, `api_key.created` and `api_key.updated`
   (a key's refund limit or IP allowlist lifted). In the key
   list (`GET /v1/admin/api_keys?environment=live` and `test`), look for keys whose `created_by`
   is the leaked key's id.
   - Remove every user it invited (`DELETE /v1/admin/users/{id}`, with the id from the
     `user.invited` event): this cancels a pending invitation, or removes the member if it was
     accepted. Undo role and refund-limit changes (`PATCH /v1/admin/users/{id}`).
   - Revoke every key it created (`DELETE /v1/admin/api_keys/{id}`), and roll keys it may have
     seen. Put back limits it lifted on other keys (`PATCH /v1/admin/api_keys/{id}`, with the
     `from` values of the `api_key.updated` events).
   - Revert tenant settings it changed (`tenant.updated` details list the fields).
   - Test-mode keys cannot make these user or tenant changes, so for a leaked test key only the
     keys it created need this review.
3. Reverse damage: cancel pending refunds where possible (`POST /v1/refunds/{id}/cancel`), remove
   attacker-added webhook endpoints (`DELETE /v1/admin/webhook_endpoints/{id}`), rotate webhook
   secrets if endpoints were viewed.
4. Remove the key from the leak location (and from git history).

## Reconciliation

- Reconcile refunds over the window against provider records
  (`POST /v1/admin/reconciliation/runs`).

## Post-incident review

- How the key leaked, detection delay, whether least-privilege keys would have limited impact.
