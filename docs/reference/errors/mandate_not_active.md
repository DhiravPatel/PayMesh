# `mandate_not_active`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Spec 04 §4.12 |

The mandate is not `active`, so it cannot be executed. Pausing, resuming or revoking a mandate from the wrong state answers `state_transition_invalid` instead.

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
    "code": "mandate_not_active",
    "message": "mandate mdt_01JD... is paused; only active mandates can be debited",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/mandate_not_active"
  }
}
```

## Common causes

- The debit is before the mandate's `start_at` or after its `end_at`.
- A revocation is waiting for the provider (`revoke_requested_at`).
- Another debit of the mandate in the same frequency period has not failed (`details.reason`
  `frequency_exceeded`, with `payment_id` and the period). A mandate allows one debit a period: a day, a
  Monday-to-Sunday week, a calendar month, quarter, half-year or year, in India time for INR mandates and UTC
  otherwise. `as_presented` mandates have no period; failed, cancelled and expired debits do not count.
- Mandate is `created`, `requires_customer_action`, `pending_confirmation` (eNACH confirmation can take days), `paused`, `revoked`, `expired` or `failed`.

## How to fix

- Check `GET /v1/mandates/{id}`; resume a paused mandate (`POST /v1/mandates/{id}/resume`) or ask the customer to set up a new mandate.
- Listen for `mandate.active` before scheduling executions.

## Related codes

[`mandate_amount_exceeds_limit`](mandate_amount_exceeds_limit.md), [`state_transition_invalid`](state_transition_invalid.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
