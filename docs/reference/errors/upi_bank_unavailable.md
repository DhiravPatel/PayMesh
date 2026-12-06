# `upi_bank_unavailable`

`upi_bank_unavailable` is a **payment failure code**: it appears in `failure_code` of a failed payment or attempt. It is not an HTTP error; a create request that ends in this failure still returns `201` with `status: failed` (unless the tenant setting `decline_as_error` is on, in which case it is returned as `402 payment_error`).

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `provider_error` |
| Typical provider cause | Remitter/beneficiary bank down |
| Failover-eligible (06 §6.9.3) | Yes, only if the attempt definitively failed (and, for customer-facing flows, only inside an open checkout session with `after_customer_action: true`) |
| Source | Spec 04 §4.12 payment failure codes |

## Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "upi_bank_unavailable",
  "failure_message": "Your bank is not responding. Try again or use another method.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

## Common causes

- The payer's or beneficiary bank is not responding.
- Sandbox: amount ending `20`.

## How to fix

- In a PayMesh checkout session PayMesh may fail over and show a new intent (TST-FOV-007). Server-to-server payments fail with this code (TST-FOV-006); re-initiate with the customer or offer another method.

Default customer message: "Your bank is not responding. Try again or use another method."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`netbanking_bank_unavailable`](netbanking_bank_unavailable.md), [`provider_unavailable`](provider_unavailable.md)

See also: [all error codes](README.md).
