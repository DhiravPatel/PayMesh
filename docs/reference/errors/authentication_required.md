# `authentication_required`

`authentication_required` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `authentication_failed` |
| Typical provider cause | Soft decline requiring 3DS |
| Failover-eligible (06 §6.9.3) | Retry on the same provider with 3DS (not a failover) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "authentication_required",
  "failure_message": "Additional authentication is required. Please complete the verification with your bank.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The issuer requires 3-D Secure / AFA for this transaction.
- Sandbox: amount ending `17`.

## How to fix

- On a card payment PayMesh re-attempts once on the same connection with 3-D Secure requested (attempt with `three_ds_requested: true`, `reattempt_reason: authentication_required`; not a failover). The payment returns to `requires_customer_action`; the customer completes `next_action.redirect` (or `sdk_handoff`). You normally see this code only on the first attempt.
- It is the payment's final code when no re-attempt was possible: the connection's adapter cannot request 3DS (no `three_ds` capability, for example the India adapters, whose hosted pages run 3DS/AFA themselves), the payment is off-session (saved card or mandate execution), less than 60 s remained before expiry, a cancel was in progress, or the 3DS re-attempt was itself soft-declined. Start a new customer-present payment (hosted card or checkout) in that case. See [cards and 3-D Secure](../../guides/cards-3ds.md#the-3ds-re-attempt-after-authentication_required).

Default customer message: "Additional authentication is required. Please complete the verification with your bank."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`authentication_failed`](authentication_failed.md)

See also: [all error codes](README.md).
