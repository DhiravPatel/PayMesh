# Runbook: clock skew

A PayMesh host's clock drifts. Signature schemes with timestamps (PayMesh outbound webhooks,
Stripe/Cashfree inbound webhooks, Enterprise request signing) reject requests outside a tolerance
(typically 300 s), and expiry/backoff schedules become wrong.

## Detection

- `paymesh doctor` reports clock skew.
- Alert `PayMeshInboundWebhookInvalidSignatures` for timestamped schemes from several providers at
  once.
- Merchants report PayMesh webhook verification failures (timestamp outside tolerance).

## Severity

SEV-2 (webhooks rejected, payments resolve late through status inquiry); SEV-3 if minor.

## Immediate containment

1. Fix time sync: enable/repair NTP (chrony/systemd-timesyncd) on the host or node; in Kubernetes
   cordon the affected node.
2. Status inquiries continue to resolve payments even while webhooks are rejected.

## Data to preserve

- Measured offset and duration, `paymesh doctor` output, list of rejected inbound webhooks
  (minimal records) and failed outbound deliveries.

## Communication

- Merchants whose webhook verification failed: deliveries are retried automatically; redeliveries
  carry the same event ID.

## Recovery

1. Inbound: providers retry webhooks on non-2xx responses for their own retry window; re-verified
   webhooks are processed normally. For webhooks outside the provider's retry window, run
   `POST /v1/payments/{id}/sync` for affected payments or reconciliation.
2. Outbound: failed deliveries retry on schedule; redeliver DLQ items with
   `POST /v1/admin/events/{id}/redeliver`.
3. Verify the audit chain timestamps are monotonic: `paymesh audit verify`.

## Reconciliation

- Run reconciliation for the skew window to catch outcomes only providers know about.

## Post-incident review

- Monitoring of NTP on all nodes; whether `paymesh doctor` runs periodically.
