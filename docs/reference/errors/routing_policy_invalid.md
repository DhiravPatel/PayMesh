# `routing_policy_invalid`

| Property | Value |
|---|---|
| HTTP status | `422` |
| `error.type` | `invalid_request_error` |
| Retryable | no |
| Source | Implementation (`internal/apierr` catalogue) |

A routing policy document failed validation when it was activated (`POST /v1/admin/routing_policies/{id}/activate`) or passed inline to a simulation (`POST /v1/admin/routing/simulate` with `document`). `error.param` is the path of the first problem; `error.details.issues` lists all of them as `{path, code, message}`. The previously active version stays active.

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
    "code": "routing_policy_invalid",
    "message": "connection \"conn_01JD9...\" does not exist in this tenant and environment",
    "param": "rules[0].strategy",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/routing_policy_invalid",
    "details": { "issues": [ { "path": "rules[0].strategy", "code": "unknown_connection", "message": "..." } ] }
  }
}
```

## Common causes

- A connection of another environment or tenant, or one that does not exist.
- A strategy without connections, or weights that do not sum to more than 0.
- No `fallback` while some enabled (method, currency) combination has no rule.

## How to fix

- Run `POST /v1/admin/routing_policies/{id}/validate` (`paymesh routing validate rtp_...`) and fix every issue it returns, then activate again. See [routing rules](../../guides/routing-rules.md).

## Related codes

[`routing_no_eligible_provider`](routing_no_eligible_provider.md), [`invalid_request`](invalid_request.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
