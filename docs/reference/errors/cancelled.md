# `cancelled`

| Property | Value |
|---|---|
| Kind | Payment failure code (`payment.failure_code`, `attempts[].failure_code`), not an HTTP error |
| Category | `customer_abandoned` |
| Failover-eligible | No |
| Source | Implementation (`adapters/sdk` failure codes) |

The payment or the attempt was cancelled before it completed, by the customer at the provider,
or as reported in the provider's reconciliation data. A mandate whose setup payment ended
without a more specific code also fails with `cancelled`.

## Example

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "cancelled",
  "failure_message": "The payment was cancelled."
}
```

## Common causes

- The customer cancelled on the provider's page (for example PayU `userCancelled` or `bounced`).
- Reconciliation found the attempt reported as cancelled by the provider.

## How to fix

- Nothing to fix on your side. Offer the customer a new payment.

## Related codes

[`upi_customer_declined`](upi_customer_declined.md), [`upi_timeout_customer`](upi_timeout_customer.md), [`expired`](expired.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
