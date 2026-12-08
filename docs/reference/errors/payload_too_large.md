# `payload_too_large`

| Property | Value |
|---|---|
| HTTP status | `413` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Implementation notes §3 |

The request body exceeds the limit: 256 KiB for the API, 1 MiB for inbound provider webhooks (`/hooks/...`).

## Example response

```http
HTTP/1.1 413 Content Too Large
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "payload_too_large",
    "message": "request body exceeds 262144 bytes",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/payload_too_large"
  }
}
```

## Common causes

- Very large `metadata` (limit 8 KiB / 50 keys anyway) or embedded files.
- Provider webhook larger than 1 MiB (TST-WHK-010).
- A reverse proxy limit lower than PayMesh's (`client_max_body_size` in nginx) returns its own 413 page.

## How to fix

- Upload files with `POST /v1/admin/files` (multipart) and reference the returned `file_id`.
- Keep metadata small; store large data in your own system and reference it.

## Related codes

[`invalid_request`](invalid_request.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
