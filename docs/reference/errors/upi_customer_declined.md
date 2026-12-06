# `upi_customer_declined`

`upi_customer_declined` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `customer_abandoned` |
| Typical provider cause | Customer rejected in app |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "upi_customer_declined",
  "failure_message": "Payment was declined in your UPI app.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The customer declined in the UPI app or entered a wrong PIN too many times.
- Sandbox: amount ending `01` on UPI, or VPA `fail@sandbox`.

## How to fix

- Let the customer try again or choose another method; this is a customer decision, not a provider problem.

Default customer message: "Payment was declined in your UPI app."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`upi_timeout_customer`](upi_timeout_customer.md)

See also: [all error codes](README.md).
