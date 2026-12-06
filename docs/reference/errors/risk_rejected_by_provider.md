# `risk_rejected_by_provider`

`risk_rejected_by_provider` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `risk_rejected` |
| Typical provider cause | Provider risk engine |
| Failover-eligible (06 §6.9.3) | No (default; configurable) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "risk_rejected_by_provider",
  "failure_message": "This payment could not be completed. Please try another method.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The provider's fraud/risk system rejected the payment.
- Sandbox: amount ending `21`.

## How to fix

- Do not try to route around a provider risk decision by default. Review with the provider if legitimate customers are affected.

Default customer message: "This payment could not be completed. Please try another method."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`risk_blocked`](risk_blocked.md), [`card_declined`](card_declined.md)

See also: [all error codes](README.md).
