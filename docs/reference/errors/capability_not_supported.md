# `capability_not_supported`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The routed (or required) connection's adapter does not declare the capability the request needs.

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
    "code": "capability_not_supported",
    "message": "capture_method manual is not supported for upi",
    "param": "capture_method",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/capability_not_supported"
  }
}
```

## Common causes

- `capture_method: manual` on UPI (TST-PAY-016) or on a connection without `ManualCapture`.
- Partial refund or a second partial refund on a provider without `Partial`/`Multiple` refund capability (REQ-RFD-003).
- Partial capture without `capture.partial`; `speed: instant` without `refund.instant`.
- Mandate operations on a connection without mandate support.

## How to fix

- Check `GET /v1/admin/connections/{id}/capabilities` and adjust the request (full refund, automatic capture), or route to a connection that has the capability.

## Related codes

[`routing_no_eligible_provider`](routing_no_eligible_provider.md), [`payment_method_not_enabled`](payment_method_not_enabled.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
