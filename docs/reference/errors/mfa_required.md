# `mfa_required`

| Property | Value |
|---|---|
| HTTP status | `401` |
| `error.type` | `authentication_error` |
| Retryable | no |
| Source | Implementation notes §3 |

The user has TOTP enabled and `totp_code` was missing on `POST /v1/auth/login` (or `/v1/auth/reauth`).

## Example response

```http
HTTP/1.1 401 Unauthorized
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "authentication_error",
    "code": "mfa_required",
    "message": "a TOTP code is required",
    "param": "totp_code",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.example/errors#mfa_required"
  }
}
```

## Common causes

- Login without `totp_code` for an MFA-enabled user.

## How to fix

- Resend the request with `totp_code` from the authenticator app.

## Related codes

[`authentication_failed`](authentication_failed.md), [`reauthentication_required`](reauthentication_required.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
