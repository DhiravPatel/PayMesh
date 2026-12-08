# `checkout_session_closed`

| Property | Value |
|---|---|
| HTTP status | `409` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Implementation (`internal/apierr` catalogue) |

The checkout session is no longer open: it completed, expired or was expired with `POST /v1/checkout/sessions/{id}/expire`. Returned by the browser endpoints `POST /v1/checkout/sessions/{id}/pay` and `.../otp`.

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
    "code": "checkout_session_closed",
    "message": "this checkout session has expired",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/checkout_session_closed"
  }
}
```

## Common causes

- The customer kept the payment page open past `expires_at`.
- The session already completed (for example a late success of an earlier attempt).

## How to fix

- Create a new checkout session and send the customer to its `checkout_url`.

## Related codes

[`state_transition_invalid`](state_transition_invalid.md), [`expired`](expired.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
