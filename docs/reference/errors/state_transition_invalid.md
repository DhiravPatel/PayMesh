# `state_transition_invalid`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The action is not allowed from the object's current state (payment state machine 03 §3.6, 25 allowed transitions).

## Example response

```http
HTTP/1.1 409 Conflict
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "state_transition_invalid",
    "message": "cannot capture a payment in status requires_customer_action",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/state_transition_invalid"
  }
}
```

## Common causes

- Capture on a payment that is not `authorized`.
- Cancel on a `succeeded` payment (TST-PAY-022); use a refund instead.
- Confirm on a payment that already has an attempt that reached the provider.
- Review decision on a payment that is not `requires_review`.
- Mandate pause/resume/revoke from a state that does not allow it.
- A transfer of a payment captured moments ago, at a provider that takes transfers only a while after the capture
  (Cashfree). This answer carries `Retry-After`; nothing was stored and the `Idempotency-Key` is not kept for it, so
  send the same request again then.

## How to fix

- Retrieve the object, check `status`, and choose the right action (refund instead of cancel after success; wait for `authorized` before capture).
- Drive your logic from webhooks so you act on current state.

## Related codes

[`payment_not_refundable`](payment_not_refundable.md), [`mandate_not_active`](mandate_not_active.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
