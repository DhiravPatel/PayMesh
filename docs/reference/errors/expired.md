# `expired`

`expired` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `expired` |
| Typical provider cause | Payment expired |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "expired",
  "failure_message": "This payment has expired.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- No completion before `expires_at` and the provider confirmed non-payment, or the expiry grace passed without status inquiry support (`expired_without_confirmation: true`).

## How to fix

- Create a new payment if the customer still wants to pay. Handle late success: an expired payment can still become `succeeded` with `late_success: true` (P24).

Default customer message: "This payment has expired."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`upi_timeout_customer`](upi_timeout_customer.md)

See also: [all error codes](README.md).
