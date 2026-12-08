# `unsupported_media_type`

| Property | Value |
|---|---|
| HTTP status | `415` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Implementation (`internal/apierr` catalogue) |

The request body has a content type the endpoint does not accept. Every `/v1` endpoint takes JSON: a non-empty body sent with any other `Content-Type` (`text/plain`, a form, XML, `application/octet-stream`) is refused before it is read as JSON. This keeps card-number detection and the decoder looking at the same document, and keeps cross-site HTML forms away from the sign-in endpoints. The one exception is `POST /v1/admin/files`, which accepts only `multipart/form-data` with the fields `file` and `purpose`.

## Example response

```http
HTTP/1.1 415 Unsupported Media Type
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "unsupported_media_type",
    "message": "file uploads must be sent as multipart/form-data with fields file and purpose",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/unsupported_media_type"
  }
}
```

## Common causes

- `curl -d '{...}'` without `-H 'Content-Type: application/json'`: curl then labels the body as a form.
- A hand-written HTTP client that sends JSON as `text/plain`.
- Sending a file upload as JSON or as a raw body.
- A `multipart/form-data` content type without a `boundary` parameter (usually a hand-written header).

## How to fix

- Send `Content-Type: application/json` (a `charset` parameter is fine) with JSON bodies. The official SDKs do.
- Let your HTTP client build the multipart body and its `Content-Type` header; do not set the header yourself.

## Related codes

[`invalid_request`](invalid_request.md), [`payload_too_large`](payload_too_large.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
