# `amount_invalid`

| Property | Value |
|---|---|
| HTTP status | `400` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

`amount` is not a positive integer in minor units within the allowed range.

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
    "code": "amount_invalid",
    "message": "amount must be a positive integer in minor units",
    "param": "amount",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/amount_invalid"
  }
}
```

## Common causes

- `amount` is 0 or negative (TST-PAY-002).
- `amount` has a fractional part such as `1.5` or `2500.00`; amounts are integers in minor units (`250000` INR = Rs 2,500.00) (TST-PAY-003).
- `amount` exceeds 10^15 minor units (REQ-MNY-003, TST-PAY-004).
- `amount` is sent as a string.
- `amount` is outside a tenant-configured limit.

## How to fix

- Convert the major-unit price to minor units with integer arithmetic (multiply by 10^exponent for the currency: INR/USD 2, JPY 0, KWD/BHD 3). Never use floating point for money.
- Send the value as a JSON integer.

## Related codes

[`currency_invalid`](currency_invalid.md), [`currency_amount_precision`](currency_amount_precision.md), [`refund_amount_exceeds_refundable`](refund_amount_exceeds_refundable.md), [`amount_limit_exceeded`](amount_limit_exceeded.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
