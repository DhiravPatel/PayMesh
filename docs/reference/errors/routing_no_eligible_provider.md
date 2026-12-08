# `routing_no_eligible_provider`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

After the hard eligibility filter, risk and health filters, no connection can take this payment. `error.details.exclusions` lists each connection and its exclusion reason (06 §6.4).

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
    "code": "routing_no_eligible_provider",
    "message": "no eligible provider connection for this payment",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/routing_no_eligible_provider",
    "details": {
      "exclusions": [
        {
          "connection_id": "conn_01JD9RZP",
          "reason": "method_not_supported"
        },
        {
          "connection_id": "conn_01JD9CFX",
          "reason": "breaker_open"
        }
      ]
    }
  }
}
```

## Common causes

- No connection supports the method/flow, currency or amount (TST-PAY-015): reasons `method_not_supported`, `currency_not_supported`, `amount_out_of_range`.
- Live mode and the capability maturity is below `test_account_verified` without `allow_experimental` (`capability_unverified`).
- A non-portable saved card whose connection is unavailable (`token_not_portable`, TST-FOV-011) or a mandate execution whose connection is down (`mandate_bound`).
- All candidate connections disabled, over their caps (`cap_reached`), in a maintenance window, or excluded by `routing.exclude`.

## How to fix

- Read `error.details.exclusions` and fix the configuration it points to (enable the method or currency, raise limits, add a connection).
- Simulate with `POST /v1/admin/routing/simulate` before activating a policy.
- For saved cards on an unavailable provider, ask the customer for another method.

## Related codes

[`payment_method_not_enabled`](payment_method_not_enabled.md), [`capability_not_supported`](capability_not_supported.md), [`connection_disabled`](connection_disabled.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
