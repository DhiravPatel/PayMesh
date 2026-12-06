# Runbook: provider credential compromise

A provider API key/secret or provider webhook secret stored in PayMesh may be known to an attacker.

## Detection

- Merchant report or provider security alert.
- Unexpected activity in the provider dashboard (refunds, payouts, API calls not from PayMesh).
- Alert `PayMeshInboundWebhookInvalidSignatures` (someone forging provider webhooks), or forged
  webhooks that verify (webhook secret leaked).
- Event `connection.credentials_invalid` after an attacker rotated keys.

## Severity

SEV-1 until the scope is known (provider credentials can move money at the provider, for example
refunds).

## Immediate containment

1. Stop new payments on the connection: `POST /v1/admin/connections/{id}/disable`. Refunds and
   status inquiries continue to work for existing payments on `disabled_for_new_payments`
   connections; if the provider account itself is compromised, disable fully.
2. Rotate credentials **at the provider** (new key/secret, new webhook secret); revoke the old ones
   there.
3. Rotate in PayMesh: `POST /v1/admin/connections/{id}/rotate_credentials` with the new
   credentials and `overlap_hours: 0` if the old webhook secret is compromised (no overlap for a
   leaked secret). Requires recent re-authentication.
4. Validate: `POST /v1/admin/connections/{id}/validate`, then
   `POST /v1/admin/connections/{id}/enable`.

## Data to preserve

- Audit events: `GET /v1/admin/audit_events?action=&actor=&from=&to=` filtered to the connection (who
  rotated or changed it), then `POST /v1/admin/audit/verify` to confirm the chain is
  intact.
- Provider-side API logs for the exposure window.
- Inbound webhook records with `invalid_signature` (minimal records, no payload).
- Infrastructure access logs (database, backups, master key file access).

## Communication

- Merchant and provider security teams; legal if customer data or funds are affected (breach
  notification duties under DPDP/GDPR, see docs/legal/regulatory-boundary.md).

## Recovery

1. Determine the leak path: PayMesh stores credentials only encrypted (envelope encryption, KEK
   outside the DB); there is no API to read them back. A leak through PayMesh therefore implies
   master key **and** database exposure, or a leak outside PayMesh (merchant laptop, provider
   dashboard, CI).
2. If the master key may be exposed: change the KEK (configure the new master key, then
   `paymesh keys rewrap --old-master-key-file <previous key>`), rotate DEKs
   (`paymesh keys rotate-dek --all`) and lookup keys (`paymesh keys reindex-lookups --all --rotate`),
   then rotate every connection's credentials.
3. Re-enable the connection only after validation and review of misuse.

## Reconciliation

- Run reconciliation for the connection over the exposure window
  (`POST /v1/admin/reconciliation/runs`) and look for `missing_in_paymesh` items: transactions or
  refunds created at the provider outside PayMesh.

## Post-incident review

- Leak path, time to rotate, whether overlap windows were set correctly, and whether alerts fired.
