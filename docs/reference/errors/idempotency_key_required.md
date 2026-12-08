# `idempotency_key_required`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

A mutating `POST` was sent without the `Idempotency-Key` header (REQ-IDM-001).

## Example response

```http
HTTP/1.1 400 Bad Request
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "idempotency_key_required",
    "message": "Idempotency-Key header is required for this request",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/idempotency_key_required"
  }
}
```

## Common causes

- Direct HTTP integration that forgot the header (TST-PAY-010). It is required on every POST that creates or mutates: payments, confirm, capture, cancel, refunds, mandates, connections, routing activations, checkout `pay`, and the other admin actions.
- A proxy or API gateway strips unknown request headers.

## How to fix

- Generate a UUID v4 per logical operation and send it as `Idempotency-Key` (max 255 characters). Reuse the same key when retrying the same operation.
- The server SDKs generate one automatically when you do not pass one.
- Allow the header through any proxy in front of PayMesh.

## Related codes

[`idempotency_key_reused`](idempotency_key_reused.md), [`idempotency_request_in_progress`](idempotency_request_in_progress.md), [`invalid_request`](invalid_request.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
