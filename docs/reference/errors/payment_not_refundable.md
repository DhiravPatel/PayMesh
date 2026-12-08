# `payment_not_refundable`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The payment cannot be refunded in its current state.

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
    "code": "payment_not_refundable",
    "message": "payment pay_01JD... is not refundable: status failed",
    "param": "payment_id",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/payment_not_refundable"
  }
}
```

## Common causes

- Payment is `failed`, `cancelled`, `expired` or not yet `succeeded` (REQ-RFD-005).
- Payment is disputed and the provider forbids refunds on disputed payments; `error.details.reason` is `disputed` (REQ-RFD-008).
- Payment is already fully refunded (`refund_status: full`).

## How to fix

- Refund only `succeeded` payments. For authorized-but-uncaptured payments use `POST /v1/payments/{id}/cancel` (void).
- For disputed payments, respond to the dispute instead (`POST /v1/disputes/{id}/evidence` or `/accept`).

## Related codes

[`refund_amount_exceeds_refundable`](refund_amount_exceeds_refundable.md), [`refund_window_expired`](refund_window_expired.md), [`state_transition_invalid`](state_transition_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
