# `card_declined`

`card_declined` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `declined` |
| Typical provider cause | Issuer decline, generic |
| Failover-eligible (06 §6.9.3) | No (default) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "card_declined",
  "failure_message": "Your card was declined. Please try another card or payment method.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The issuing bank declined without a more specific reason.
- Sandbox: amount ending `01` on a card payment.

## How to fix

- Ask the customer to use another card or method. Do not retry the same card automatically.
- Failing over to another provider does not help: the issuer makes the decision.

Default customer message: "Your card was declined. Please try another card or payment method."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`do_not_honor`](do_not_honor.md), [`insufficient_funds`](insufficient_funds.md), [`risk_rejected_by_provider`](risk_rejected_by_provider.md)

See also: [all error codes](README.md).
