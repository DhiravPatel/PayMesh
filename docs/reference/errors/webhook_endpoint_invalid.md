# `webhook_endpoint_invalid`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The webhook endpoint URL was rejected: not HTTPS (in live), resolves to a private/loopback/link-local/CGNAT/metadata address, or a test delivery failed.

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
    "code": "webhook_endpoint_invalid",
    "message": "webhook URL must be https and resolve to a public address",
    "param": "url",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/webhook_endpoint_invalid"
  }
}
```

## Common causes

- `http://` URL in live mode.
- Host resolves to `10.0.0.0/8`, `127.0.0.1`, `169.254.169.254`, `::1`, `::ffff:127.0.0.1` and similar (SSRF protection, REQ-WHO-003, TST-WHK-006).
- Endpoint unreachable during `POST /v1/admin/webhook_endpoints/{id}/test`.

## How to fix

- Use a public HTTPS URL. For local development use `paymesh listen --forward-to http://localhost:3000/webhooks` instead of a private URL.
- Self-hosted operators can allow private ranges with `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true`.

## Related codes

[`invalid_request`](invalid_request.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
