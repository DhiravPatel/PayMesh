# `amount_limit_exceeded`

`amount_limit_exceeded` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `declined` |
| Typical provider cause | Provider or method limit |
| Failover-eligible (06 §6.9.3) | Yes (another provider may allow) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "amount_limit_exceeded",
  "failure_message": "This amount is above the limit for this payment method.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The amount is above the provider's or method's per-transaction limit for this account.

## How to fix

- Configure accurate `limits` on connections so routing excludes them up front (`amount_out_of_range`).

Default customer message: "This amount is above the limit for this payment method."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`upi_daily_limit_exceeded`](upi_daily_limit_exceeded.md), [`amount_invalid`](amount_invalid.md)

See also: [all error codes](README.md).
