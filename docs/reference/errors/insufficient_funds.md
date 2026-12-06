# `insufficient_funds`

`insufficient_funds` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `declined` |
| Typical provider cause | Issuer/bank |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "insufficient_funds",
  "failure_message": "Insufficient balance.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- Not enough balance or credit.
- Sandbox: amount ending `02`.

## How to fix

- Ask the customer to use another method. Another provider cannot fix the customer's balance (06 §6.9.5).

Default customer message: "Insufficient balance."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`wallet_insufficient_balance`](wallet_insufficient_balance.md), [`card_declined`](card_declined.md)

See also: [all error codes](README.md).
