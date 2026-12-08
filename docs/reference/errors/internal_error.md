# `internal_error`

| Property | Value |
|---|---|
| HTTP status | `500` |
| `error.type` | `api_error` |
| Retryable | yes |
| Source | Spec 04 §4.12 |

An unexpected error inside PayMesh.

## Example response

```http
HTTP/1.1 500 Internal Server Error
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "api_error",
    "code": "internal_error",
    "message": "an internal error occurred",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.dev/reference/errors/internal_error"
  }
}
```

## Common causes

- A bug or an unexpected infrastructure failure. The `request_id` identifies the log lines.

## How to fix

- Retry with the **same** `Idempotency-Key`: if no side effect happened the key was released; if a side effect may have happened, the replay returns the current object (possibly `processing` with `outcome_uncertain: true`).
- Report persistent errors with the `request_id`.

## Related codes

[`service_unavailable`](service_unavailable.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
