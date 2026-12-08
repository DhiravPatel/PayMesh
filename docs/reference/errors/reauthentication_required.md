# `reauthentication_required`

| Property | Value |
|---|---|
| HTTP status | `403` |
| `error.type` | `permission_error` |
| Retryable | no |
| Source | Implementation notes §3 |

A sensitive dashboard action requires a (re)authentication within the last 10 minutes (09 §9.4).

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
    "code": "reauthentication_required",
    "message": "re-authentication required for this action",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/reauthentication_required"
  }
}
```

## Common causes

- Credential rotation, live routing activation, refunds above threshold, live API key creation or role change with an older session (TST-SEC-007).

## How to fix

- Call `POST /v1/auth/reauth` with the password (and a second factor when the account has one) and retry the original request. The dashboard does this automatically.

## Related codes

[`permission_denied`](permission_denied.md), [`mfa_required`](mfa_required.md), [`csrf_token_invalid`](csrf_token_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
