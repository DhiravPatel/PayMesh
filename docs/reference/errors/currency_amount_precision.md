# `currency_amount_precision`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

Reserved: no endpoint returns this code in the current version. It is kept for an amount that cannot be represented in the currency exponent the routed provider accepts; today such a provider refuses the attempt and the payment fails with a `failure_code`.

## Example response

```http
HTTP/1.1 400 Bad Request
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "currency_amount_precision",
    "message": "amount 1234 KWD cannot be represented at the provider's precision",
    "param": "amount",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/currency_amount_precision"
  }
}
```

## Common causes

- A provider accepts fewer decimal places than the ISO 4217 exponent of the currency (for example a provider that rounds 3-decimal currencies to 2 decimals), and the amount would need rounding.

## How to fix

- Use an amount that is exactly representable at the provider's precision (for example a multiple of 10 minor units for a 3-decimal currency on a 2-decimal provider), or route the currency to a connection that supports its full exponent.

## Related codes

[`amount_invalid`](amount_invalid.md), [`currency_invalid`](currency_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
