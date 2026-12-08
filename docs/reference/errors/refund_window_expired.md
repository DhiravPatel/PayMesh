# `refund_window_expired`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The provider's refund window for this payment has passed (value from adapter configuration, for example 180 days; unverified per provider).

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
    "code": "refund_window_expired",
    "message": "the provider refund window for this payment has expired",
    "param": "payment_id",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/refund_window_expired"
  }
}
```

## Common causes

- The payment is older than the connection's refund window.

## How to fix

- Refund the customer outside the platform (bank transfer or payout through your own channels) and record it in your books.
- Check the provider contract; if the window in the adapter configuration is wrong, report it.

## Related codes

[`payment_not_refundable`](payment_not_refundable.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
