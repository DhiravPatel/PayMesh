# Error codes

Every PayMesh error has a stable `code`, and every code has a page here. API responses link to it in `error.doc_url` (`https://docs.paymesh.dev/reference/errors/<code>`).

## Error format

All HTTP errors use one envelope (spec 04 §4.2):

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "amount_invalid",
    "message": "amount must be a positive integer in minor units",
    "param": "amount",
    "request_id": "req_01JD...",
    "retryable": false,
    "doc_url": "https://docs.paymesh.dev/reference/errors/amount_invalid",
    "provider": null
  }
}
```

- `type`: `invalid_request_error` (400/404/405/409/413/415/422), `authentication_error` (401), `permission_error` (403), `rate_limit_error` (429), `payment_error` (402), `provider_error` (422/503/504), `api_error` (500/503).
- `param`: the offending request field, when there is one.
- `request_id`: same value as the `PayMesh-Request-Id` response header; quote it in support requests.
- `retryable`: whether repeating the request with the **same** `Idempotency-Key` can succeed.
- `details`: structured extra data for some codes (for example `exclusions` for `routing_no_eligible_provider`).
- `provider`: present only when the error originated at a provider and is safe to show: `{code, connection_id, provider_code, raw_code}`; `raw_code` only when the tenant setting `expose_provider_codes` is on (default on in test, off in live).

Declines are **not** API errors. A payment that the provider declines is created (`201`) with `status: failed` and a `failure_code` from the second table below. Merchants must handle both.

## API error codes

Codes marked "(impl. notes)" come from the implementation notes and "(impl.)" from the
implementation itself; the others are defined in spec 04 §4.12.

| Code | HTTP | Type | Retryable | Meaning |
|---|---|---|---|---|
| [`invalid_request`](invalid_request.md) | 400 | `invalid_request_error` | no | The request body is malformed JSON or violates the endpoint schema |
| [`unknown_field`](unknown_field.md) | 400 | `invalid_request_error` | no | The request contains a field the endpoint does not accept |
| [`amount_invalid`](amount_invalid.md) | 400 | `invalid_request_error` | no | `amount` is not a positive integer in minor units within the allowed range |
| [`currency_invalid`](currency_invalid.md) | 400 | `invalid_request_error` | no | `currency` is not an ISO 4217 alpha-3 code in upper case, or the currency is not enabled for the tenant |
| [`currency_amount_precision`](currency_amount_precision.md) | 400 | `invalid_request_error` | no | Reserved, never returned by this version: the amount cannot be represented in the currency exponent the routed provider accepts |
| [`order_id_duplicate`](order_id_duplicate.md) | 409 | `invalid_request_error` | no | `order_id` has already been used for another payment in this tenant and environment, and order-ID uniqueness is on (tenant setting `order_id_unique`, default on) |
| [`idempotency_key_required`](idempotency_key_required.md) | 400 | `invalid_request_error` | no | A mutating `POST` was sent without the `Idempotency-Key` header (REQ-IDM-001) |
| [`idempotency_key_reused`](idempotency_key_reused.md) | 422 | `invalid_request_error` | no | The `Idempotency-Key` was already used with a different request (different canonical hash of method, path and body) |
| [`idempotency_request_in_progress`](idempotency_request_in_progress.md) | 409 | `invalid_request_error` | yes | Another request with the same `Idempotency-Key` is still being processed |
| [`authentication_failed`](authentication_failed.md) | 401 | `authentication_error` | no | The credential is missing, malformed, unknown, expired or revoked; or dashboard login failed |
| [`permission_denied`](permission_denied.md) | 403 | `permission_error` | no | The credential is valid but lacks the scope (API key) or role (dashboard user) for this action |
| [`resource_missing`](resource_missing.md) | 404 | `invalid_request_error` | no | The object does not exist, or it belongs to another tenant or environment |
| [`rate_limited`](rate_limited.md) | 429 | `rate_limit_error` | yes | Too many requests for this tenant and environment, or a per-object limit (for example `POST /v1/payments/{id}/sync`: 1 per payment per 10 s) |
| [`state_transition_invalid`](state_transition_invalid.md) | 409 | `invalid_request_error` | no | The action is not allowed from the object's current state (payment state machine 03 §3.6, 25 allowed transitions) |
| [`payment_not_refundable`](payment_not_refundable.md) | 409 | `invalid_request_error` | no | The payment cannot be refunded in its current state |
| [`refund_amount_exceeds_refundable`](refund_amount_exceeds_refundable.md) | 422 | `invalid_request_error` | no | The requested refund amount is larger than `amount_captured - amount_refunded - amount_refund_pending` (REQ-RFD-002) |
| [`refund_window_expired`](refund_window_expired.md) | 422 | `invalid_request_error` | no | The provider's refund window for this payment has passed (value from adapter configuration, for example 180 days; unverified per provider) |
| [`capability_not_supported`](capability_not_supported.md) | 422 | `invalid_request_error` | no | The routed (or required) connection's adapter does not declare the capability the request needs |
| [`payment_method_not_enabled`](payment_method_not_enabled.md) | 422 | `invalid_request_error` | no | The payment method (or flow) is not enabled on any connection of this tenant and environment |
| [`routing_no_eligible_provider`](routing_no_eligible_provider.md) | 422 | `invalid_request_error` | no | After the hard eligibility filter, risk and health filters, no connection can take this payment |
| [`risk_blocked`](risk_blocked.md) | 402 | `payment_error` | no | A tenant risk rule blocked the payment before routing |
| [`mandate_not_active`](mandate_not_active.md) | 409 | `invalid_request_error` | no | The mandate is not `active`, so it cannot be executed. Pausing, resuming or revoking from the wrong state answers `state_transition_invalid` |
| [`mandate_amount_exceeds_limit`](mandate_amount_exceeds_limit.md) | 422 | `invalid_request_error` | no | The execution amount is above the mandate's `max_amount` (or differs from a `fixed` amount) or above the connection's configured authentication-free limit |
| [`connection_disabled`](connection_disabled.md) | 409 | `invalid_request_error` | no | The provider connection is `disabled` (or `disabled_for_new_payments` and the request would start a new payment on it) |
| [`connection_not_verified`](connection_not_verified.md) (impl.) | 409 | `invalid_request_error` | no | Customers would pay through a live connection that has not passed its connection check; `details.open_checks` says what is missing |
| [`credentials_invalid`](credentials_invalid.md) | 422 | `invalid_request_error` | no | The provider rejected the credentials during `ValidateCredentials` (on connection create, `validate` or `rotate_credentials`) |
| [`webhook_endpoint_invalid`](webhook_endpoint_invalid.md) | 422 | `invalid_request_error` | no | The webhook endpoint URL was rejected: not HTTPS (in live), resolves to a private/loopback/link-local/CGNAT/metadata address, or a test delivery failed |
| [`provider_timeout`](provider_timeout.md) | 504 | `provider_error` | yes | A synchronous admin call to the provider (for example credential validation) timed out |
| [`internal_error`](internal_error.md) | 500 | `api_error` | yes | An unexpected error inside PayMesh |
| [`service_unavailable`](service_unavailable.md) | 503 | `api_error` | yes | PayMesh is in maintenance, overloaded, or not ready (for example database unreachable) |
| [`reauthentication_required`](reauthentication_required.md) (impl. notes) | 403 | `permission_error` | no | A sensitive dashboard action requires a (re)authentication within the last 10 minutes (09 §9.4) |
| [`mfa_required`](mfa_required.md) (impl. notes) | 401 | `authentication_error` | no | The account has a second factor and none was sent (sign-in, re-authentication, invitation acceptance, password reset) |
| [`password_change_required`](password_change_required.md) (impl. notes) | 403 | `permission_error` | no | The dashboard session belongs to an account whose password was generated by `paymesh init`; it can only change the password |
| [`mfa_enrollment_required`](mfa_enrollment_required.md) (impl. notes) | 403 | `permission_error` | no | The tenant requires two-step verification for the member's role and the dashboard session has not verified a second factor |
| [`csrf_token_invalid`](csrf_token_invalid.md) (impl. notes) | 403 | `permission_error` | no | A non-GET dashboard request (cookie session) had a missing or wrong `X-CSRF-Token` header (TST-SEC-006) |
| [`payload_too_large`](payload_too_large.md) (impl. notes) | 413 | `invalid_request_error` | no | The request body exceeds the limit: 256 KiB for the API, 1 MiB for inbound provider webhooks (`/hooks/...`) |
| [`provider_unavailable`](provider_unavailable.md) | 503 | `provider_error` | yes | As an HTTP error: a synchronous admin call (for example credential validation) could not reach the provider |
| [`payment_declined`](payment_declined.md) (impl.) | 402 | `payment_error` | no | Only with the tenant setting `decline_as_error` on: a `confirm: true` create whose payment failed; `details` has `payment_id` and `failure_code` |
| [`routing_policy_invalid`](routing_policy_invalid.md) (impl.) | 422 | `invalid_request_error` | no | A routing policy failed validation on activation or inline simulation; `details.issues` lists every problem |
| [`provider_rejected`](provider_rejected.md) (impl.) | 422 | `provider_error` | no | The provider definitively refused a synchronous request; today only a mandate revocation |
| [`checkout_session_closed`](checkout_session_closed.md) (impl.) | 409 | `invalid_request_error` | no | The checkout session completed or expired; the browser can no longer pay with it |
| [`invoicing_not_set_up`](invoicing_not_set_up.md) (impl.) | 409 | `invalid_request_error` | no | Invoices are not set up for the account |
| [`invoice_details_missing`](invoice_details_missing.md) (impl.) | 422 | `invalid_request_error` | no | An Indian invoice still needs the customer's state, name or a valid GSTIN |
| [`method_not_allowed`](method_not_allowed.md) (impl.) | 405 | `invalid_request_error` | no | The URL exists but not with this HTTP method (see the `Allow` header) |
| [`unsupported_media_type`](unsupported_media_type.md) (impl.) | 415 | `invalid_request_error` | no | The body's content type is not accepted (file uploads need `multipart/form-data`) |
| [`request_cancelled`](request_cancelled.md) (impl.) | 400 | `invalid_request_error` | yes | The client closed the connection first; seen only in request and server logs |

## Payment failure codes

Values of `payment.failure_code` / `attempts[].failure_code`. Failover eligibility is the default; the routing policy's `failover.on_codes` decides (06 §6.9.3).

| Code | Category | Typical cause | Failover-eligible |
|---|---|---|---|
| [`card_declined`](card_declined.md) | `declined` | Issuer decline, generic | No (default) |
| [`insufficient_funds`](insufficient_funds.md) | `declined` | Issuer/bank | No |
| [`do_not_honor`](do_not_honor.md) | `declined` | Issuer | No |
| [`expired_card`](expired_card.md) | `declined` | Card expiry date passed | No |
| [`incorrect_cvc`](incorrect_cvc.md) | `declined` | Wrong security code | No |
| [`authentication_failed`](authentication_failed.md) | `authentication_failed` | 3DS failed/abandoned | No |
| [`authentication_required`](authentication_required.md) | `authentication_failed` | Soft decline requiring 3DS | Retry on the same provider with 3DS (not a failover) |
| [`upi_vpa_invalid`](upi_vpa_invalid.md) | `declined` | Invalid/non-existent VPA | No |
| [`upi_customer_declined`](upi_customer_declined.md) | `customer_abandoned` | Customer rejected in app | No |
| [`upi_timeout_customer`](upi_timeout_customer.md) | `customer_abandoned` | Customer did not approve in time | No |
| [`upi_bank_unavailable`](upi_bank_unavailable.md) | `provider_error` | Remitter/beneficiary bank down | Yes, only if the attempt definitively failed (and, for customer-facing flows, only inside an open checkout session with `after_customer_action: true`) |
| [`upi_daily_limit_exceeded`](upi_daily_limit_exceeded.md) | `declined` | Payer's limit | No |
| [`netbanking_bank_unavailable`](netbanking_bank_unavailable.md) | `provider_error` | Bank down | Yes (definitive failure) |
| [`wallet_insufficient_balance`](wallet_insufficient_balance.md) | `declined` | Wallet balance too low | No |
| [`provider_unavailable`](provider_unavailable.md) | `provider_error` | Provider 5xx/connection refused before processing | Yes (if `reached_provider = no` or the provider confirms no processing) |
| [`provider_rate_limited`](provider_rate_limited.md) | `provider_error` | Provider 429 | Yes (no processing happened) |
| [`provider_configuration_error`](provider_configuration_error.md) | `configuration_error` | Bad credentials, method not activated | Yes, and alert the merchant |
| [`risk_rejected_by_provider`](risk_rejected_by_provider.md) | `risk_rejected` | Provider risk engine | No (default; configurable) |
| [`amount_limit_exceeded`](amount_limit_exceeded.md) | `declined` | Provider or method limit | Yes (another provider may allow) |
| [`expired`](expired.md) | `expired` | Payment expired | No |
| [`not_found_at_provider`](not_found_at_provider.md) | `provider_error` | Lost request confirmed never processed | Yes |
| [`processing_error`](processing_error.md) | `provider_error` | Generic provider failure with definitive status | Configurable |
| [`unknown`](unknown.md) | `provider_error` | Unmapped provider code (always logged for mapping) | No |
| [`cancelled`](cancelled.md) | `customer_abandoned` | Cancelled by the customer at the provider, or reported cancelled by reconciliation | No |

`risk_blocked` (PayMesh's own risk engine) also appears as a `failure_code` on a `201` failed payment when `decline_as_error` is off (TST-PAY-025); it is listed with the API errors above because 04 §4.12 defines it there.

## Handling errors in code

1. Branch on `error.code`, never on `message` (messages can change).
2. Retry only when `retryable` is true, with the same `Idempotency-Key`, honouring `Retry-After`. The server SDKs do this for connection errors, `409 idempotency_request_in_progress`, `429` and `5xx` (max 2 retries).
3. Treat unknown codes as non-retryable `invalid_request_error` / `api_error` by type; new codes may be added within an API version.
4. Log `request_id`.
