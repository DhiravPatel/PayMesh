# `payment_method_not_enabled`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The payment method (or flow) is not enabled on any connection of this tenant and environment.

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
    "code": "payment_method_not_enabled",
    "message": "payment method netbanking is not enabled on any connection",
    "param": "payment_method.type",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/payment_method_not_enabled"
  }
}
```

## Common causes

- Method not listed in `enabled_methods` of any connection.
- UPI `collect` flow requested but not enabled by the tenant or not declared by the connection (off by default; NPCI restrictions).
- Method enabled only in the other environment (test vs live).

## How to fix

- Enable the method on a connection: `PATCH /v1/admin/connections/{id}` with `enabled_methods`.
- Use `GET /v1/payment_methods?currency=&amount=` to show only methods that can be routed.

## Related codes

[`routing_no_eligible_provider`](routing_no_eligible_provider.md), [`capability_not_supported`](capability_not_supported.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
