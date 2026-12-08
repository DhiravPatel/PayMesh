# `provider_unavailable`

`provider_unavailable` is used in two places: as an **API error code** (HTTP error) and as a **payment failure code** (value of `failure_code` on a failed payment or attempt).

## As an API error

| Property | Value |
|---|---|
| HTTP status | `503` |
| `error.type` | `provider_error` |
| Retryable | yes |
| Source | Spec 04 §4.12 |

As an HTTP error: a synchronous admin call (for example credential validation) could not reach the provider. Payments never return this as an HTTP error; they surface it as an attempt/payment `failure_code`.

### Example response

```http
HTTP/1.1 503 Service Unavailable
Content-Type: application/json
PayMesh-Request-Id: req_01JDA7F3K9M2Q4R6T8V0W1X3Y5
```

```json
{
  "error": {
    "type": "provider_error",
    "code": "provider_unavailable",
    "message": "the provider is unavailable",
    "request_id": "req_01JDA7F3K9M2Q4R6T8V0W1X3Y5",
    "retryable": true,
    "doc_url": "https://docs.paymesh.dev/reference/errors/provider_unavailable"
  }
}
```

### Common causes

- Provider outage or maintenance during `validate`/`rotate_credentials`.
- Egress blocked by a firewall or NetworkPolicy.

### How to fix

- Retry later. To check egress, call `POST /v1/admin/connections/{id}/validate`
  (`paymesh connection validate <conn_...>`); `paymesh doctor` does not test provider
  connectivity.

## As a payment failure code

| Property | Value |
|---|---|
| Where it appears | `payment.failure_code`, `attempts[].failure_code` (not an HTTP error) |
| Failure category | `provider_error` |
| Typical provider cause | Provider 5xx/connection refused before processing |
| Failover-eligible (06 §6.9.3) | Yes (if `reached_provider = no` or the provider confirms no processing) |
| Source | Spec 04 §4.12 payment failure codes |

### Example payment

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "status": "failed",
  "failure_code": "provider_unavailable",
  "failure_message": "Payment service unavailable. Try again.",
  "outcome_uncertain": false,
  "late_success": false,
  "livemode": false
}
```

### Common causes

- Connection refused, DNS or TLS failure before the request was written (`reached_provider: no`).
- Provider 5xx documented as not processed.
- Sandbox: amount ending `05` (connect error) or `08` (503 definitive).

### How to fix

- Usually transparent: PayMesh fails over (TST-FOV-001/004). If the breaker opens, see the provider-outage runbook.

Default customer message: "Payment service unavailable. Try again."

Failover eligibility is the default. The routing policy's `failover.on_codes` list decides; declines, customer abandonment, authentication failures and provider risk rejections are never failed over unless explicitly listed (06 §6.9.3 step 4). A payment is never failed over while any attempt is `unknown`.

## Related codes

[`provider_timeout`](provider_timeout.md), [`service_unavailable`](service_unavailable.md), [`upi_bank_unavailable`](upi_bank_unavailable.md), [`not_found_at_provider`](not_found_at_provider.md)

See also: [error format](README.md#error-format), [all error codes](README.md).
