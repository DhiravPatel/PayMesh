# `invalid_request`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The request body is malformed JSON or violates the endpoint schema. `param` names the offending field.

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
    "code": "invalid_request",
    "message": "metadata.note looks like a card number; card data must never be sent to PayMesh",
    "param": "metadata.note",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/invalid_request"
  }
}
```

## Common causes

- Body is not valid JSON, or `Content-Type` is not `application/json`.
- A field has the wrong type (for example a string where an object is expected) or violates a length/format limit (for example `order_id` longer than 64 characters, `description` longer than 255, `metadata` with more than 50 keys or a value longer than 500 characters).
- A field contains a Luhn-valid 13 to 19 digit string. Community Edition rejects anything that looks like a card number (PAN) in any field, including `metadata` (REQ-PCI-001). The value is never logged.
- `Idempotency-Key` longer than 255 characters (TST-IDM-010).
- `return_url` is not an `https` URL on a flow that can redirect.

## How to fix

- Read `error.param` and `error.message`; correct that field and resend with a **new** `Idempotency-Key` (the request body changed).
- Validate requests against `api/openapi.yaml` in your own tests; the server SDKs do this for typed fields.
- Never put card numbers, CVV or other card data in PayMesh requests. Use provider-hosted fields or redirects (checkout.js does this for you).

## Related codes

[`unknown_field`](unknown_field.md), [`amount_invalid`](amount_invalid.md), [`currency_invalid`](currency_invalid.md), [`payload_too_large`](payload_too_large.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
