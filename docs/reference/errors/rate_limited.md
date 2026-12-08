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
    "doc_url": "https://docs.paymesh.dev/reference/errors/rate_limited"
  }
}
```

## Common causes

- More than the configured rate per tenant and environment: by default 100 req/s sustained with a burst of 200 for writes, and 200 req/s with a burst of 400 for reads.
- Tight polling loops on `GET /v1/payments/{id}` instead of using webhooks.
- Calling `sync` twice within 10 s for the same payment (TST-PAY-023).
- On the public pages, which carry no API key: opening more than 20 checkout sessions from one payment link at once from one address (then 10 a minute), more than 30 at once on one link from all addresses (then 1 a second), reloading the provider return page of one attempt more than 5 times in a burst, or more than 1,000 webhook deliveries in a burst to one connection (then 100 a second). These limits apply per client address. Behind a reverse proxy, set `PAYMESH_TRUSTED_PROXIES` so PayMesh sees each customer's address rather than the proxy's.

## How to fix

- Honour `Retry-After` and the `RateLimit-Limit`, `RateLimit-Remaining`, `RateLimit-Reset` headers; retry with the same `Idempotency-Key`.
- Use webhooks (or `GET /v1/events`) instead of polling.
- Self-hosted operators can raise the limits with `PAYMESH_RATE_LIMIT_WRITE_RPS`, `PAYMESH_RATE_LIMIT_WRITE_BURST`, `PAYMESH_RATE_LIMIT_READ_RPS` and `PAYMESH_RATE_LIMIT_READ_BURST` (see [configuration](../configuration.md#rate-limits)). With several API replicas, set `PAYMESH_RATE_LIMIT_STORE=postgres` so the limits apply to the whole installation rather than to each process.

## Related codes

[`idempotency_request_in_progress`](idempotency_request_in_progress.md), [`provider_rate_limited`](provider_rate_limited.md), [`service_unavailable`](service_unavailable.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
