# `rate_limited`

| Property | Value |
|---|---|
| HTTP status | `429` |
| `error.type` | `rate_limit_error` |
| Retryable | yes |
| Source | Spec 04 §4.12 |

Too many requests for this tenant and environment, or a per-object limit (for example `POST /v1/payments/{id}/sync`: 1 per payment per 10 s). `Retry-After` says when to retry.

## Example response

```http
HTTP/1.1 429 Too Many Requests
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "rate_limit_error",
    "code": "rate_limited",
    "message": "too many requests; retry after 1 second",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.example/errors#rate_limited"
  }
}
```

## Common causes

- More than the configured rate (default 100 req/s sustained, burst 200 for writes; 200 req/s for reads, per tenant per environment).
- Tight polling loops on `GET /v1/payments/{id}` instead of using webhooks.
- Calling `sync` twice within 10 s for the same payment (TST-PAY-023).

## How to fix

- Honour `Retry-After` and the `RateLimit-Limit`, `RateLimit-Remaining`, `RateLimit-Reset` headers; retry with the same `Idempotency-Key`.
- Use webhooks (or `GET /v1/events`) instead of polling.
- Self-hosted operators can raise limits in configuration.

## Related codes

[`idempotency_request_in_progress`](idempotency_request_in_progress.md), [`provider_rate_limited`](provider_rate_limited.md), [`service_unavailable`](service_unavailable.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
