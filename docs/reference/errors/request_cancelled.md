# `request_cancelled`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | yes |
| Source | Implementation (`internal/apierr` catalogue) |

The client closed the connection before PayMesh answered. The client never receives this error; it appears in request logs (`GET /v1/admin/request_logs`) and server logs. If the request was a `POST` with an `Idempotency-Key`, its outcome is decided by the idempotency record: retry with the same key to get it.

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
    "code": "request_cancelled",
    "message": "the client closed the request",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.dev/reference/errors/request_cancelled"
  }
}
```

## Common causes

- A client timeout shorter than the request (for example a synchronous payment create that waits for the provider).
- A reverse proxy that closes upstream connections early.

## How to fix

- Use a client timeout of at least 60 s for payment creation and retry with the same `Idempotency-Key`.

## Related codes

[`idempotency_request_in_progress`](idempotency_request_in_progress.md), [`internal_error`](internal_error.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
