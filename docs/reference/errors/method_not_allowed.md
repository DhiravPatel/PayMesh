# `method_not_allowed`

| Property | Value |
|---|---|
| HTTP status | `405` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Implementation (`internal/apierr` catalogue) |

The URL exists but does not accept this HTTP method. The response carries an `Allow` header with the methods it accepts.

## Example response

```http
HTTP/1.1 405 Method Not Allowed
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "method_not_allowed",
    "message": "DELETE is not allowed on /v1/payments/pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/method_not_allowed"
  }
}
```

## Common causes

- Using `PUT` or `PATCH` where the endpoint expects `POST` (for example `POST /v1/payments/{id}/capture`).
- Deleting an object that cannot be deleted (payments and refunds are never deleted).

## How to fix

- Use a method listed in the `Allow` header and in the API reference (`api/openapi.yaml`).

## Related codes

[`resource_missing`](resource_missing.md), [`invalid_request`](invalid_request.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
