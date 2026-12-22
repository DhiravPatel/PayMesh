# `connection_not_verified`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | [Connection check](../../guides/connection-check.md#before-going-live) |

Customers would be able to pay through a live connection that has not passed its connection check:
a real payment, its webhook, a status lookup and a refund. `details.open_checks` lists the steps that
have not passed; it is empty when a new connection is created.

## Example response

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "connection_not_verified",
    "message": "customers cannot pay through a live connection before its connection check has passed (still open: webhook, refund): make a test payment and refund it, then enable the connection, or send skip_check with skip_check_reason",
    "details": { "open_checks": ["webhook", "refund"] },
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/connection_not_verified"
  }
}
```

## Common causes

- `POST /v1/admin/connections` in live without `status: "disabled_for_new_payments"`.
- `POST /v1/admin/connections/{id}/enable` on a live connection whose check is still open, for example
  because the provider's webhook never arrived or the test payment was not refunded.

## How to fix

1. Create the live connection with `"status": "disabled_for_new_payments"`.
2. Make a test payment through it (`POST /v1/admin/connections/{id}/test_payment`), refund it, and wait
   until `GET /v1/admin/connections/{id}/verification` answers `"verified": true`.
3. Enable it.

If you know that it works, for example because it took payments in your old system, send
`"skip_check": true` with a `skip_check_reason` of 10 to 500 characters. A dashboard user confirms
their password first. The reason and the open checks are kept in the audit log.

## Related codes

[`connection_disabled`](connection_disabled.md), [`credentials_invalid`](credentials_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
