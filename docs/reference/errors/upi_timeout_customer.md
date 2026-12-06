# `upi_timeout_customer`

`upi_timeout_customer` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `customer_abandoned` |
| Typical provider cause | Customer did not approve in time |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "upi_timeout_customer",
  "failure_message": "Payment request expired. Please try again.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The UPI request expired before the customer approved it.

## How to fix

- Offer a new payment. Be aware UPI payments can still succeed late; handle `payment.succeeded` with `late_success: true`.

Default customer message: "Payment request expired. Please try again."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`upi_customer_declined`](upi_customer_declined.md), [`expired`](expired.md)

See also: [all error codes](README.md).
