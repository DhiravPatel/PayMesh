# `idempotency_request_in_progress`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | yes |
| Source | Spec 04 §4.12 |

Another request with the same `Idempotency-Key` is still being processed. The response carries `Retry-After: 1`.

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
    "code": "idempotency_request_in_progress",
    "message": "a request with this Idempotency-Key is still in progress",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.dev/reference/errors/idempotency_request_in_progress"
  }
}
```

## Common causes

- Concurrent duplicates (double-click, parallel retries, TST-IDM-003).
- A client timeout shorter than the PayMesh request (create waits for the provider up to the adapter deadline) followed by an immediate retry.

## How to fix

- Wait `Retry-After` seconds and retry with the **same** key; you will receive the stored result with `PayMesh-Idempotent-Replayed: true`.
- Use a client timeout of at least 30 s for creates (SDK default).

## Related codes

[`idempotency_key_reused`](idempotency_key_reused.md), [`rate_limited`](rate_limited.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
