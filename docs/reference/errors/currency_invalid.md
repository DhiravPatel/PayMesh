# `currency_invalid`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

`currency` is not an ISO 4217 alpha-3 code in upper case, or the currency is not enabled for the tenant.

## Example response

```http
HTTP/1.1 400 Bad Request
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "currency_invalid",
    "message": "currency must be an upper-case ISO 4217 code enabled for this tenant",
    "param": "currency",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/currency_invalid"
  }
}
```

## Common causes

- Lower-case code such as `inr` (TST-PAY-005).
- Unknown code or a symbol (`Rs`, `$`).
- The currency is valid but no connection of the tenant in this environment is configured for it, or the tenant has not enabled it.
- Refund currency differs from the payment currency (REQ-RFD-004).

## How to fix

- Send the upper-case ISO 4217 code (`INR`, `USD`).
- Enable the currency on a provider connection (`PATCH /v1/admin/connections/{id}` with `currencies`) and in tenant settings.

## Related codes

[`amount_invalid`](amount_invalid.md), [`currency_amount_precision`](currency_amount_precision.md), [`routing_no_eligible_provider`](routing_no_eligible_provider.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
