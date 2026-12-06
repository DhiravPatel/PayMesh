# `upi_vpa_invalid`

`upi_vpa_invalid` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `declined` |
| Typical provider cause | Invalid/non-existent VPA |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "upi_vpa_invalid",
  "failure_message": "Check your UPI ID.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The UPI ID does not exist or is malformed (collect flow).
- Sandbox: VPA `invalid@sandbox`.

## How to fix

- Ask the customer to check their UPI ID, or offer the intent/QR flow (no VPA needed).

Default customer message: "Check your UPI ID."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`upi_customer_declined`](upi_customer_declined.md)

See also: [all error codes](README.md).
