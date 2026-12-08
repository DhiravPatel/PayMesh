# `mfa_enrollment_required`

| Property | Value |
|---|---|
| HTTP status | `403` |
| `error.type` | `permission_error` |
| Retryable | no |
| Source | Implementation notes §10.15 |

The tenant requires two-step verification for the member's role and the dashboard session has not verified a second factor. API keys are not affected.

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
    "code": "mfa_enrollment_required",
    "message": "this account requires two-step verification: set it up, or confirm it, before you continue",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/mfa_enrollment_required"
  }
}
```

## Common causes

- An owner turned on `require_mfa` in the tenant settings.

## How to fix

- Without a second factor, set up an authenticator app or a security key. With one, call `POST /v1/auth/reauth` with the password and the factor. The dashboard shows this step by itself.

## Related codes

[`mfa_required`](mfa_required.md), [`reauthentication_required`](reauthentication_required.md), [`password_change_required`](password_change_required.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
