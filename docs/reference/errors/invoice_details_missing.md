# `invoice_details_missing`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | [Invoices](../../guides/invoices.md#drafts) |

An Indian invoice cannot be issued yet. `details.draft_reason` says why, and `param` names the field to send:

| Reason | What is missing |
|---|---|
| `buyer_state_unknown` | The customer's state: send `buyer.address.state` or `place_of_supply` |
| `buyer_details_required` | From INR 50,000, a buyer without a GSTIN needs `buyer.name` and `buyer.address` |
| `buyer_tax_id_invalid` | `buyer.tax_id` is not a valid GSTIN |

## Example response

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "invoice_details_missing",
    "message": "the customer's state is not known: send buyer.address.state or place_of_supply",
    "param": "buyer.address.state",
    "details": { "draft_reason": "buyer_state_unknown" },
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/invoice_details_missing"
  }
}
```

## How to fix

Send what is missing again with `POST /v1/payments/{id}/invoice`, or let the customer add it on the
invoice page (`url` of the draft).

See also: [error format](README.md#error-format), [all error codes](README.md).
