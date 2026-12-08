# `idempotency_key_reused`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The `Idempotency-Key` was already used with a different request (different canonical hash of
method, path, query string and body). When the request has a query string, the hash also records
whether the caller may read personal data (`customers:read_pii`), so a caller without that
permission cannot replay a response that shows it.

## Example response

```http
HTTP/1.1 422 Unprocessable Content
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "idempotency_key_reused",
    "message": "Idempotency-Key was already used with a different request body",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/idempotency_key_reused"
  }
}
```

## Common causes

- A retry changed the body (for example a different amount, TST-IDM-002) while reusing the key.
- A retry changed the query string (for example added or removed `expand[]=customer_pii`), or
  was sent with a query string by a key or user whose personal-data permission differs from the
  original caller's.
- A key generator that is not unique per operation (for example using `order_id` as the key for both the payment and its refund on the same path, or a constant key).
- Key scope is (tenant, environment, key): different API keys of the same tenant share the scope.

## How to fix

- Use a new key for a new operation; reuse a key only for an exact retry of the same request.
- Reordering JSON keys is fine (canonicalised, TST-IDM-009); changing values is not.
- Keys are retained 30 days by default (`PAYMESH_IDEMPOTENCY_RETENTION`).

## Related codes

[`idempotency_key_required`](idempotency_key_required.md), [`idempotency_request_in_progress`](idempotency_request_in_progress.md), [`order_id_duplicate`](order_id_duplicate.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
