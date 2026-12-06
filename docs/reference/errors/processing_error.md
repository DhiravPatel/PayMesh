# `processing_error`

`processing_error` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `provider_error` |
| Typical provider cause | Generic provider failure with definitive status |
| Failover-eligible (06 §6.9.3) | Configurable |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "processing_error",
  "failure_message": "Payment could not be processed. Please try again.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The provider reported a definitive failure without a more specific reason.

## How to fix

- If your policy lists it in `failover.on_codes`, PayMesh fails over; otherwise offer the customer another method.

Default customer message: "Payment could not be processed. Please try again."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`unknown`](unknown.md), [`provider_unavailable`](provider_unavailable.md)

See also: [all error codes](README.md).
