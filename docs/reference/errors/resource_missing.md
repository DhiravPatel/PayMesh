# `resource_missing`

| Property | Value |
|---|---|
| HTTP status | `404` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The object does not exist, or it belongs to another tenant or environment. PayMesh does not distinguish these cases to avoid leaking existence (REQ-AUTH-002).

## Example response

```http
HTTP/1.1 404 Not Found
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "resource_missing",
    "message": "no such payment: pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
    "param": "id",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/resource_missing"
  }
}
```

## Common causes

- Typo or truncated ID.
- Test key used on a live object or the reverse (TST-TEN-004).
- Object of another tenant (TST-TEN-001/002), or dashboard context points at a different `PayMesh-Tenant`/`PayMesh-Environment`.
- Events older than the retention window (30 days by default).

## How to fix

- Check the ID prefix (`pay_`, `rfd_`, `cus_` ...), the key's environment and the dashboard tenant selector.

## Related codes

[`authentication_failed`](authentication_failed.md), [`permission_denied`](permission_denied.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
