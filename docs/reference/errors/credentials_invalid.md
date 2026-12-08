# `credentials_invalid`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The provider rejected the credentials during `ValidateCredentials` (on connection create, `validate` or `rotate_credentials`).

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
    "code": "credentials_invalid",
    "message": "the provider rejected these credentials",
    "param": "credentials",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/credentials_invalid"
  }
}
```

## Common causes

- Wrong key/secret, or test credentials on a live connection (or the reverse).
- Credentials revoked or rotated at the provider.
- Provider account not activated for API access.

## How to fix

- Copy fresh credentials from the provider dashboard for the right environment and retry `POST /v1/admin/connections/{id}/validate` or `rotate_credentials`.
- A `connection.credentials_invalid` event is emitted when live calls start failing authentication.

## Related codes

[`provider_configuration_error`](provider_configuration_error.md), [`connection_disabled`](connection_disabled.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
