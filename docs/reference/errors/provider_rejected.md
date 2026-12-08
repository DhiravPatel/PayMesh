# `provider_rejected`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `provider_error` |
| Retryable | no |
| Source | Implementation |

The provider answered a synchronous request and definitively refused it. Today only
`POST /v1/mandates/{id}/revoke` returns it: the provider would not revoke the mandate, which stays
as it was. Payments never return this code; they surface provider refusals as payment states and
`failure_code` values.

## Example response

```http
HTTP/1.1 422 Unprocessable Entity
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "provider_error",
    "code": "provider_rejected",
    "message": "the provider rejected the revocation",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/provider_rejected"
  }
}
```

## Common causes

- The mandate is already revoked, cancelled or expired at the provider.
- The provider does not allow revoking the mandate in its current state (for example while a
  debit is in progress).

## How to fix

- Fetch the mandate (`GET /v1/mandates/{id}`) and check its state at the provider dashboard.
- Do not retry the same request unchanged: the provider gave a definitive answer.

## Related codes

[`capability_not_supported`](capability_not_supported.md), [`mandate_not_active`](mandate_not_active.md), [`provider_unavailable`](provider_unavailable.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
