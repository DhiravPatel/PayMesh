# `risk_blocked`

| Property | Value |
|---|---|
| HTTP status | `402` |
| `error.type` | `payment_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

A tenant risk rule blocked the payment before routing. The rule ID is in `error.details` when the tenant allows exposing it.

## Example response

```http
HTTP/1.1 402 Payment Required
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "payment_error",
    "code": "risk_blocked",
    "message": "payment blocked by a risk rule",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/risk_blocked",
    "details": {
      "rule_id": "upi-cap"
    }
  }
}
```

## Common causes

- Amount, velocity or blocklist rule with `action: block` matched (06 §6.10).
- Note: by default a blocked payment is returned as a `201` payment with `status: failed` and `failure_code: risk_blocked` (TST-PAY-025); the `402` error form is used only when the tenant setting `decline_as_error` is on.

## How to fix

- Review the rule in the dashboard (Risk) or `GET /v1/admin/risk_rules`; test changes with `POST /v1/admin/risk/simulate`.
- Do not retry the same payment unchanged; it will be blocked again.

## Related codes

[`risk_rejected_by_provider`](risk_rejected_by_provider.md), [`card_declined`](card_declined.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
