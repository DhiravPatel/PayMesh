# `provider_rate_limited`

`provider_rate_limited` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `provider_error` |
| Typical provider cause | Provider 429 |
| Failover-eligible (06 §6.9.3) | Yes (no processing happened) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "provider_rate_limited",
  "failure_message": "Payment service is busy. Please try again.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The provider throttled PayMesh's requests for this connection.
- Sandbox: amount ending `09` (`Retry-After: 2`).

## How to fix

- Usually transparent: PayMesh fails over. If frequent, review the adapter `rate_limits` and ask the provider for a higher limit.

Default customer message: "Payment service is busy. Please try again."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`provider_unavailable`](provider_unavailable.md), [`rate_limited`](rate_limited.md)

See also: [all error codes](README.md).
