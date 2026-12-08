# `authentication_failed`

`authentication_failed` is used in two places: as an **API error code** (HTTP error) and as a **payment failure code** (value of `failure_code` on a failed payment or attempt).

## As an API error

| Property | Value |
|---|---|
| HTTP status | `401` |
| `error.type` | `authentication_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The credential is missing, malformed, unknown, expired or revoked; or dashboard login failed.

### Example response

```http
HTTP/1.1 401 Unauthorized
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "authentication_error",
    "code": "authentication_failed",
    "message": "invalid API key",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/authentication_failed"
  }
}
```

### Common causes

- Missing `Authorization: Bearer ...` header, or the key was copied with whitespace.
- The key was rolled and the old key's expiry passed, or it was deleted (`DELETE /v1/admin/api_keys/{id}`).
- A publishable key (`pk_...`) used on a server endpoint, or a restricted key outside its IP allowlist.
- Dashboard: wrong email/password on `POST /v1/auth/login`, or an expired session cookie (`paymesh_session`; over HTTPS it is named `__Host-paymesh_session`). A session ends after `PAYMESH_SESSION_IDLE_TIMEOUT` without use or `PAYMESH_SESSION_MAX_AGE` after sign-in, and when its tenant is suspended.
- The server's `PAYMESH_SECRET_PEPPER` was changed without keeping the old one as `PAYMESH_SECRET_PEPPER_PREVIOUS`, or the old one was removed before this key or password was used again ([rotating the secret pepper](../../operations/pepper-rotation.md)).

### How to fix

- Send `Authorization: Bearer sk_test_...` (or `rk_...`) for server calls.
- Create or roll a key in the dashboard (Developers > API keys) or with `POST /v1/admin/api_keys`.
- Check the key's environment: test keys only see test data; using a test key on a live object returns `resource_missing`, not this error.

## As a payment failure code

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `authentication_failed` |
| Typical provider cause | 3DS failed/abandoned |
| Failover-eligible (06 §6.9.3) | No |
| Source | Spec 04 §4.12 payment failure codes |

### Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "authentication_failed",
  "failure_message": "Authentication with your bank failed. Please try again.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

### Common causes

- The customer failed or abandoned 3-D Secure / AFA.

### How to fix

- Let the customer retry; do not fail over.

Default customer message: "Authentication with your bank failed. Please try again."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`permission_denied`](permission_denied.md), [`mfa_required`](mfa_required.md), [`resource_missing`](resource_missing.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
