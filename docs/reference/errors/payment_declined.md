# `payment_declined`

| Property | Value |
|---|---|
| HTTP status | `402` |
| `error.type` | `payment_error` |
| Retryable | no |
| Source | Implementation of the tenant setting `decline_as_error` (04 §4.3.1) |

Returned instead of `201` by `POST /v1/payments` with `confirm: true` when the payment failed and the tenant setting `decline_as_error` is on. The payment exists: `error.details` has its `payment_id` and `failure_code`. A payment blocked by PayMesh's own risk rules returns [`risk_blocked`](risk_blocked.md) instead. With `decline_as_error` off (the default), the same payment is returned with `201` and `status: failed`.

## Example response

```http
HTTP/1.1 402 Payment Required
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "payment_error",
    "code": "payment_declined",
    "message": "Your card was declined.",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/payment_declined",
    "details": { "payment_id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4", "failure_code": "card_declined" }
  }
}
```

## Common causes

- The provider declined the payment (see the `failure_code` in `error.details` and the [failure codes](README.md#payment-failure-codes)).

## How to fix

- Show the customer a retry or another payment method. Read the payment with `GET /v1/payments/{id}` for the full failure details.

## Related codes

[`risk_blocked`](risk_blocked.md), [`card_declined`](card_declined.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
