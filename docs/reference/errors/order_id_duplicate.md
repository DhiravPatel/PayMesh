# `order_id_duplicate`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

`order_id` has already been used for another payment in this tenant and environment, and order-ID uniqueness is on (tenant setting `order_id_unique`, default on).

## Example response

```http
HTTP/1.1 409 Conflict
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "order_id_duplicate",
    "message": "a payment with order_id \"order_12345\" already exists",
    "param": "order_id",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/order_id_duplicate"
  }
}
```

## Common causes

- Two payments created for the same order with **different** `Idempotency-Key` values (TST-PAY-009). A retry with the same key would have been replayed instead.
- The merchant reuses order numbers across retries of checkout ("try again" creates a new payment).

## How to fix

- Retry network failures with the **same** `Idempotency-Key` (the SDKs do this automatically) so you receive the original payment.
- Look up the existing payment with `GET /v1/payments?order_id=...` and continue with it, or use a distinct `order_id` per payment attempt in your system.
- If your business model needs several payments per order, turn off `order_id_unique` in tenant settings.

## Related codes

[`idempotency_key_reused`](idempotency_key_reused.md), [`idempotency_request_in_progress`](idempotency_request_in_progress.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
