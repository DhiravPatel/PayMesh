# `wallet_insufficient_balance`

`wallet_insufficient_balance` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `declined` |
| Typical provider cause | Wallet balance too low |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "wallet_insufficient_balance",
  "failure_message": "Insufficient wallet balance.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The wallet balance does not cover the amount.

## How to fix

- Ask the customer to top up or use another method.

Default customer message: "Insufficient wallet balance."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`insufficient_funds`](insufficient_funds.md)

See also: [all error codes](README.md).
