# `invoicing_not_set_up`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | [Invoices](../../guides/invoices.md) |

An invoice was asked for, but the account has no `invoicing` setting.

## Example response

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "invoicing_not_set_up",
    "message": "set up invoicing in the account settings first (invoicing)",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/invoicing_not_set_up"
  }
}
```

## How to fix

Set up invoices under **Settings → Invoices**, or set `invoicing` with `PATCH /v1/admin/tenant`.

See also: [error format](README.md#error-format), [all error codes](README.md).
