# `unknown_field`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The request contains a field the endpoint does not accept. PayMesh rejects unknown request fields to catch typos (04 §4.1).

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
    "code": "unknown_field",
    "message": "unknown field \"amout\"",
    "param": "amout",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/unknown_field"
  }
}
```

## Common causes

- Typo in a field name (`amout` instead of `amount`, TST-PAY-008).
- A field from another endpoint, another API version, or another provider's API (for example `receipt` from Razorpay or `payment_method_types` from Stripe).
- A field that exists only in responses (for example `status`, `id`, `livemode`) sent back in a create or update request.
- Sending a field introduced in a newer `PayMesh-Version` than the one the request is pinned to.

## How to fix

- Remove or rename the field named in `error.param`.
- Check the request schema for the endpoint in the API reference (`api/openapi.yaml`); every request body there has `additionalProperties: false`.
- If you need a newer field, send the matching `PayMesh-Version` header or upgrade the tenant's pinned version.

## Related codes

[`invalid_request`](invalid_request.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
