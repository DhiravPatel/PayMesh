# `permission_denied`

| Property | Value |
|---|---|
| HTTP status | `403` |
| `error.type` | `permission_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The credential is valid but lacks the scope (API key) or role (dashboard user) for this action.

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
    "code": "permission_denied",
    "message": "this key does not have the refunds:write scope",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/permission_denied"
  }
}
```

## Common causes

- Restricted key without the required scope (for example `refunds:write`, `connections:write`, `routing:write`).
- Dashboard role lacks the permission in the RBAC matrix (09 §9.4), for example `developer` managing live connections or `support` refunding above its limit.
- `PayMesh-Tenant` names a tenant that is not a child of the key's tenant, or the key lacks `platform:act_as` (TST-TEN-009).

## How to fix

- Create a key with the needed scopes, or ask an owner/admin to change your role.
- Use the least-privileged key that has the scope; do not switch to a full secret key just to silence the error.

## Related codes

[`authentication_failed`](authentication_failed.md), [`reauthentication_required`](reauthentication_required.md), [`csrf_token_invalid`](csrf_token_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
