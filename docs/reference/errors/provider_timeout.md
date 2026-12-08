# `provider_timeout`

| Property | Value |
|---|---|
| HTTP status | `504` |
| `error.type` | `provider_error` |
| Retryable | yes |
| Source | Spec 04 §4.12 |

A synchronous admin call to the provider (for example credential validation) timed out. Payments never return this; they surface timeouts as payment states (`processing` with `outcome_uncertain: true`).

## Example response

```http
HTTP/1.1 504 Gateway Timeout
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "provider_error",
    "code": "provider_timeout",
    "message": "the provider did not respond in time",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.dev/reference/errors/provider_timeout"
  }
}
```

## Common causes

- Provider latency or outage; network egress problems from the PayMesh host.

## How to fix

- Retry later with the same `Idempotency-Key`.
- Check egress with `POST /v1/admin/connections/{id}/validate` (`paymesh connection validate
  <conn_...>`) and the provider status page. `paymesh doctor` does not test provider
  connectivity.

## Related codes

[`provider_unavailable`](provider_unavailable.md), [`service_unavailable`](service_unavailable.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
