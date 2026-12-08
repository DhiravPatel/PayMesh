# `service_unavailable`

| Property | Value |
|---|---|
| HTTP status | `503` |
| `error.type` | `api_error` |
| Retryable | yes |
| Source | Spec 04 §4.12 |

PayMesh is in maintenance, overloaded, or not ready (for example database unreachable).

## Example response

```http
HTTP/1.1 503 Service Unavailable
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "api_error",
    "code": "service_unavailable",
    "message": "service temporarily unavailable",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.dev/reference/errors/service_unavailable"
  }
}
```

## Common causes

- Database failover or outage (`/health/ready` returns 503).
- Rolling upgrade or overload protection.

## How to fix

- Retry with backoff and the same `Idempotency-Key`; honour `Retry-After` when present.
- Operators: see the database-failover runbook.

## Related codes

[`internal_error`](internal_error.md), [`rate_limited`](rate_limited.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
