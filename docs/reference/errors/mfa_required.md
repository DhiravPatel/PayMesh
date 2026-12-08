# `mfa_required`

| Property | Value |
|---|---|
| HTTP status | `401` |
| `error.type` | `authentication_error` |
| Retryable | no |
| Source | Implementation notes §3 |

The account has a second factor and none was sent on `POST /v1/auth/login`, `/v1/auth/reauth`,
`/v1/auth/invitations/accept` or `/v1/auth/password/reset`. `details.mfa_methods` lists the factors the account
has; `details.webauthn` holds the security-key challenge, valid once within five minutes.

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
    "message": "two-step verification is required for this account",
    "param": "totp_code",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "details": { "mfa_methods": ["totp", "recovery_code"] },
    "doc_url": "https://docs.paymesh.dev/reference/errors/mfa_required"
  }
}
```

## Common causes

- Sign-in with only the password for an account with two-step verification.

## How to fix

- Resend the request with exactly one of `totp_code`, `recovery_code` or `webauthn`.

## Related codes

[`authentication_failed`](authentication_failed.md), [`reauthentication_required`](reauthentication_required.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
