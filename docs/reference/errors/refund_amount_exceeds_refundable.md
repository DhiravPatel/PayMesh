# `refund_amount_exceeds_refundable`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The requested refund amount is larger than `amount_captured - amount_refunded - amount_refund_pending` (REQ-RFD-002).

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
    "code": "refund_amount_exceeds_refundable",
    "message": "refund amount 300000 exceeds refundable amount 250000",
    "param": "amount",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/refund_amount_exceeds_refundable"
  }
}
```

## Common causes

- Another refund is still `pending`, `processing` or `unknown` and holds a reservation.
- Partial capture: less was captured than authorized.
- Concurrent refund requests (the check is serialised with a row lock, TST-RCN-006).

## How to fix

- Retrieve the payment and refund at most the remaining amount; omit `amount` to refund the full remainder.
- Wait for unknown refunds to resolve (`POST /v1/refunds/{id}/sync`).

## Related codes

[`payment_not_refundable`](payment_not_refundable.md), [`capability_not_supported`](capability_not_supported.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
