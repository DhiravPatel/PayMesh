# `connection_disabled`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The provider connection is `disabled` (or `disabled_for_new_payments` and the request would start a new payment on it).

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
    "code": "connection_disabled",
    "message": "connection conn_01JD9... is disabled",
    "param": "routing.connection_id",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/connection_disabled"
  }
}
```

## Common causes

- `routing.connection_id` forces a disabled connection.
- Admin action on a connection that is disabled (for example validate).

## How to fix

- Enable it (`POST /v1/admin/connections/{id}/enable`) or route to another connection. Refunds and status inquiries still work on `disabled_for_new_payments` connections (08 §8.1.4).

## Related codes

[`routing_no_eligible_provider`](routing_no_eligible_provider.md), [`credentials_invalid`](credentials_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
