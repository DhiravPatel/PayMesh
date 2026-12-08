# `mandate_amount_exceeds_limit`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The execution amount is above the mandate's `max_amount` (or differs from a `fixed` amount) or above the connection's configured authentication-free limit.

## Example response

```http
HTTP/1.1 422 Unprocessable Content
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "mandate_amount_exceeds_limit",
    "message": "amount exceeds the mandate's maximum of 500000",
    "param": "amount",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/mandate_amount_exceeds_limit"
  }
}
```

## Common causes

- Execution larger than `max_amount`.
- Execution above the regulatory authentication-free limit configured on the connection (RBI e-mandate rules; configured, never hard-coded).

## How to fix

- Execute at or below the limit, or collect the amount as a regular customer-present payment.

## Related codes

[`mandate_not_active`](mandate_not_active.md), [`amount_invalid`](amount_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
