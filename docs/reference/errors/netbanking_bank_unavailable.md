# `netbanking_bank_unavailable`

`netbanking_bank_unavailable` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `provider_error` |
| Typical provider cause | Bank down |
| Failover-eligible (06 §6.9.3) | Yes (definitive failure) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "netbanking_bank_unavailable",
  "failure_message": "Your bank is temporarily unavailable. Please try another bank or method.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The selected bank's net banking is unavailable at the provider.

## How to fix

- PayMesh fails over when policy allows; otherwise offer another bank or method. `GET /v1/payment_methods?type=netbanking` shows per-bank availability.

Default customer message: "Your bank is temporarily unavailable. Please try another bank or method."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`upi_bank_unavailable`](upi_bank_unavailable.md), [`provider_unavailable`](provider_unavailable.md)

See also: [all error codes](README.md).
