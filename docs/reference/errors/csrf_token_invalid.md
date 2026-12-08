# `csrf_token_invalid`

| Property | Value |
|---|---|
| HTTP status | `403` |
| `error.type` | `permission_error` |
| Retryable | no |
| Source | Implementation notes §3 |

A non-GET dashboard request (cookie session) had a missing or wrong `X-CSRF-Token` header (TST-SEC-006).

## Example response

```http
HTTP/1.1 403 Forbidden
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "permission_error",
    "code": "csrf_token_invalid",
    "message": "missing or invalid CSRF token",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/csrf_token_invalid"
  }
}
```

## Common causes

- Custom tooling that uses the session cookie but does not send `X-CSRF-Token`. The cookie is `paymesh_session` over plain HTTP and `__Host-paymesh_session` over HTTPS (`PAYMESH_SESSION_SECURE_COOKIE`); tooling that copies the cookie must use the name the server set.
- Stale token after logout/login in another tab.

## How to fix

- Send the `csrf_token` returned by `POST /v1/auth/login` or `GET /v1/auth/session` in `X-CSRF-Token` on every non-GET request.
- For automation, use an API key instead of a dashboard session.

## Related codes

[`permission_denied`](permission_denied.md), [`reauthentication_required`](reauthentication_required.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
