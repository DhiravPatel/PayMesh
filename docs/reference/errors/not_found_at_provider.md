# `not_found_at_provider`

`not_found_at_provider` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `provider_error` |
| Typical provider cause | Lost request confirmed never processed |
| Failover-eligible (06 §6.9.3) | Yes |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "not_found_at_provider",
  "failure_message": "Payment could not be processed. Please try again.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- After a lost response, status inquiry returned not-found after the adapter's visibility window on two consecutive checks at least 30 s apart (A7).

## How to fix

- Usually transparent: PayMesh fails over to the next candidate.

Default customer message: "Payment could not be processed. Please try again."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`provider_unavailable`](provider_unavailable.md), [`processing_error`](processing_error.md)

See also: [all error codes](README.md).
