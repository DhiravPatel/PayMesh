# Runbook: suspected double charge

A customer may have been charged twice for one payment (two provider payments captured for one
PayMesh payment), or for two PayMesh payments of the same order.

## Detection

- Event `payment.duplicate_detected` (two attempts of one payment succeeded, or the customer paid
  one provider order twice, REQ-SM-003).
- Reconciliation item outcome `duplicate` (two provider transactions for one attempt) — alert
  `PayMeshReconciliationDiscrepancies`.
- Customer complaint or support ticket with two bank debits (UTR/RRN/ARN).
- Sandbox reproduction: magic amount ending `22`.

## Severity

- **SEV-1 if PayMesh caused it** (for example a failover while an attempt was unknown, a resend of
  a non-idempotent create, or recovery resending an operation).
- SEV-2 if provider-side (provider duplicated a capture) or merchant-side (two PayMesh payments
  for one order created with different idempotency keys).

## Immediate containment

1. Identify the payment(s): search by order ID, provider ID, UTR/RRN in the dashboard explorer, or
   `GET /v1/payments?order_id=...`.
2. Get `GET /v1/payments/{id}/timeline` and `GET /v1/payments/{id}?expand[]=attempts`: which
   attempts succeeded, on which connections, and the failover reasons.
3. If parallel-on-unknown is enabled for the tenant (`policy.failover.allow_parallel_on_unknown`),
   **freeze it**: edit the routing policy draft to set it to `false` and activate
   (`PUT /v1/admin/routing_policies/{id}` then `POST /v1/admin/routing_policies/{id}/activate`).
4. If the pattern suggests a PayMesh bug (second attempt created while the first was `unknown`),
   switch affected routing to `fixed` / `priority` without failover for the tenant until fixed.

## Data to preserve

- Timelines, attempts (with `reached_provider`, `failover_reason`), routing decisions
  (`GET /v1/admin/routing/decisions?payment_id=...`) and their replay output
  (`POST /v1/admin/routing/decisions/{id}/replay`).
- Operation journal rows for the attempts (database: `operations` for the payment's attempts).
- Inbound webhooks for both attempts (encrypted payloads are retained 30 days by default; extend
  retention for this incident before they expire).
- Provider transaction records and reconciliation items.
- Audit events around the payment.

## Communication

- Customer: acknowledge, give refund reference and expected timeline (refund speed depends on the
  provider).
- Merchant (SaaS): incident notice with affected payment IDs; root cause when known.
- If PayMesh-caused: SEV-1 incident report to all affected tenants.

## Recovery

1. Refund the duplicate attempt's funds. If `auto_refund_duplicates` is on, a refund already exists
   for the duplicate; check `GET /v1/refunds?payment_id=...`. Otherwise create one:
   `POST /v1/refunds` with
   `{"payment_id":"pay_...","provider_payment_id":"<the duplicate>","reason":"duplicate"}` and an
   `Idempotency-Key`. Without `provider_payment_id` you refund the payment itself. If the answer is
   `capability_not_supported`, refund the duplicate in the provider's dashboard. See
   [Duplicate charges](../../guides/refunds.md#duplicate-charges).
2. For two PayMesh payments of the same order: refund the later payment in full.
3. Follow the refund until `refund.succeeded`; capture the ARN/UTR for the customer.

## Reconciliation

- Run reconciliation for both connections for the day:
  `POST /v1/admin/reconciliation/runs`.
- Resolve `duplicate` items with `POST /v1/admin/reconciliation/items/{id}/resolve`
  (`{"resolution":"accept_provider","note":"duplicate refunded via rfd_..."}`).
- `paymesh verify invariants` must be clean (INV-02, INV-03).

## Post-incident review

- Root cause: provider vs PayMesh vs merchant integration.
- If PayMesh: which rule of 06 §6.9.3 was violated, missing Appendix A row or property test
  (TST-FOV-014), fix and regression test before re-enabling failover.
- Track as a zero-target metric ("double charges caused by PayMesh failover = 0", 01 §1.11).
