# Adyen adapter (`adyen`)

Maturity: **experimental**. Nothing in this adapter has been exercised against an Adyen test
account; all fixtures are synthetic, written from the public Checkout v71 reference. Every
method capability is declared `Verified: experimental` (REQ-ADP-001/003).

## Provider research record (spec 11.1)

**[Verified 2026-12]** = checked against the listed official page on 2026-12-04;
**[Unverified]** = must be confirmed with a test account before promoting maturity.

| Item | Record |
|---|---|
| Official docs URL(s) and review date | Checkout API v71: https://docs.adyen.com/api-explorer/Checkout/71/overview ; idempotency: https://docs.adyen.com/development-resources/api-idempotency ; HMAC: https://docs.adyen.com/development-resources/webhooks/secure-webhooks/verify-hmac-signatures ; live endpoints: https://docs.adyen.com/development-resources/live-endpoints ; currencies: https://docs.adyen.com/development-resources/currency-codes ; result codes: https://docs.adyen.com/online-payments/build-your-integration/payment-result-codes (all reviewed 2026-12-04) |
| API version(s) pinned | Checkout `v71` (path segment). |
| Authentication scheme | `X-API-Key` header (web service user API key); `merchantAccount` in every body from setting `merchant_account` **[Unverified this revision]**. |
| Test environment and how to get access | Test Customer Area account from Adyen **[Unverified]**. Test endpoint `https://checkout-test.adyen.com/v71/…`; live `https://{live_url_prefix}-checkout-live.adyenpayments.com/checkout/v71/…` **[Verified 2026-12]**. The prefix setting is validated (`[A-Za-z0-9-]`) so it cannot inject another host; egress allowlist `*.adyenpayments.com`. |
| Merchant eligibility | Enterprise onboarding with Adyen **[Unverified]**. |
| Methods and flows | card `sdk` (`/sessions` → `sdk_handoff` {`session_id`, `session_data`, `client_key`, `environment`}), card `hosted` (`/sessions` `mode=hosted` → redirect to `url`); wallets `apple_pay`/`google_pay` via `/sessions` (`allowedPaymentMethods` applepay/googlepay); APMs `ideal`, `eps`, `alipay` via `/payments` → `redirect` action (GET or POST with form fields; other action types → `sdk_handoff` with the action object), `bancontact` (bcmc), `sepa_debit`, `blik` via `/sessions` **[Unverified per method/country/currency]**. `/sessions` accepts additionalData, metadata, mode, allowedPaymentMethods, countryCode, returnUrl **[Verified 2026-12]**. |
| Browser SDK | checkout.js loads Adyen Web Drop-in 5.68.0 (`adyen.js`, `adyen.css`) from `checkoutshopper-<environment>.adyen.com` with Subresource Integrity (`ADYEN_SDK` in web/checkout/src/provider-sdk.ts): the files of all six environments are identical and match the hashes Adyen publishes for that version **[Verified 2026-12-07]**. It loads no other version, so the adapter sends neither `sdk_version` nor `sdk_min_version`. |
| Create-payment model | Session (Drop-in/hosted) or `/payments` (+ `/payments/details` after redirect). `/payments/details` is **not called**: the adapter contract has no "submit return details" operation; outcomes arrive by webhook. |
| Merchant reference | `reference` = ProviderReference (≤ 80 chars **[Unverified]**); `metadata.paymesh_ref` also set. Modifications send `reference` = payment reference (capture/cancel) or refund reference (refund). |
| Idempotency | `idempotency-key` header on every POST (`IdempotencyKeyFor(OperationID, 64)`), ≤ 64 chars, valid 7–14 days, scoped to the company account, not checked across regional endpoints; in-flight/processed duplicate → HTTP 409 or 422 with `errorCode` 704; `transient-error: true` → may retry with the same key, absent/false → do not **[Verified 2026-12]**. Declared `strong`, KeyValidity 7 days. Behaviour for same key + different body is not documented **[Unverified]**; bodies are deterministic. |
| Status inquiry | None in Checkout API → `ByProviderReference: false`, `ByProviderID: false`; `GetPayment`/`GetRefund` return `ErrUnsupported` (ReachNo). Unknown outcomes resolve through idempotent replay and webhooks **[Unverified that no lookup exists]**. |
| Status vocabulary | resultCode: Authorised → succeeded (automatic capture) / authorized (manual); Refused, Error → failed; Pending, Received, AuthenticationFinished, AuthenticationNotRequired → processing; RedirectShopper, IdentifyShopper, ChallengeShopper, PresentToShopper → requires_action; Cancelled → cancelled; PartiallyAuthorised → authorized (never requested). List **[Verified 2026-12]**, mapping is PayMesh's. Modifications: `received` → processing. |
| Error codes | `refusalReasonCode` (numeric) then `refusalReason` text → `refusalReasonCodes`/`refusalReasons` (mapping.go) **[Unverified catalogue]**; unmapped → `unknown`. HTTP: 401/403 → authentication, 422 validation → bad_request (definitive), 409/422 + 704 → Maybe + retry same key, 429 → rate_limited, 5xx → Maybe; `transient-error` sets RetryableSameOp. |
| Webhooks | Standard notifications (JSON). Per item `additionalData.hmacSignature` = base64(HMAC-SHA256(hex-decoded HMAC key, `pspReference:originalReference:merchantAccountCode:merchantReference:value:currency:eventCode:success`)), empty fields kept as empty strings **[Verified 2026-12; known vector from Adyen library tests passes]**. Ack body `[accepted]` (`VerifiedWebhook.AckBody`) **[Unverified this revision]**. Dedupe `pspReference:eventCode:success` (signed fields only). A body with more than one `NotificationRequestItem` is rejected: JSON webhooks carry exactly one **[Verified 2026-12, docs.adyen.com/development-resources/webhooks/webhook-types]**, and separately signed items could otherwise be recombined into a "new" notification. No event ID or signed timestamp → no replay window. Events: AUTHORISATION, CAPTURE, CAPTURE_FAILED, CANCELLATION, CANCEL_OR_REFUND, OFFER_CLOSED, EXPIRE, PENDING, REFUND, REFUND_FAILED, REFUNDED_REVERSED, NOTIFICATION_OF_CHARGEBACK, CHARGEBACK, CHARGEBACK_REVERSED, SECOND_CHARGEBACK, PREARBITRATION_WON/LOST, REQUEST_FOR_INFORMATION, NOTIFICATION_OF_FRAUD, INFORMATION_SUPPLIED, DISPUTE_DEFENSE_PERIOD_ENDED **[Unverified semantics beyond spec 07]**. Items for another merchant account or whose `live` flag mismatches the connection are ignored. |
| Refund API | `POST /payments/{pspReference}/refunds` (amount, reference, optional `merchantRefundReason`), asynchronous (`status: received`), partial and multiple **[Unverified]**. |
| Capture/void semantics | Manual capture per payment via `additionalData.manualCapture=true` **[Unverified]** (or account configuration, setting `capture_mode`); `POST /payments/{psp}/captures` (amount required; defaults to the payment amount), `POST /payments/{psp}/cancels`; asynchronous — the adapter returns `processing`; CAPTURE / CANCELLATION webhooks finalize **[Unverified]**. |
| 3-D Secure request (`ThreeDS`, contract 2.1) | `RequestThreeDS` → `authenticationData.attemptAuthentication=always` on card `/sessions` (sdk and hosted): "attempt 3D Secure 2", overriding Dynamic 3D Secure rules for this payment. Without it the account's Dynamic 3DS rules apply. Not sent for wallets/APMs. Source: https://docs.adyen.com/online-payments/3d-secure/api-reference/ (`authenticationData.attemptAuthentication`, accepted on `/sessions`) **[Verified 2026-12 from docs; Unverified against a test account]**. |
| Mandates/recurring | Not implemented. |
| Settlement and transaction reports | Adyen reports are files (Settlement details report, etc.) — not implemented. |
| Rate limits | Not published per merchant **[Unverified]**; manifest declares 20 rps create, 10 rps modifications. |
| Amount format and exponent handling | Integer minor units by Adyen's table: ISO except **CLP 2, CVE 0, IDR 0, ISK 2** **[Verified 2026-12]**; conversion is exact; fractional IDR/CVE are rejected before sending. |
| Known edge cases | (1) Only the eight signed fields are authenticated; `live`, `eventDate`, `reason`, and other `additionalData` are not. The adapter never lets unsigned data upgrade a state: `additionalData.metadata.paymesh_capture` (echo of our metadata **[Unverified]**) may only downgrade an AUTHORISATION from succeeded to authorized. (2) With automatic capture Adyen does not normally send CAPTURE webhooks, so AUTHORISATION success = succeeded. With a *delayed* automatic capture configured on the account, "succeeded" is reported before the scheduled capture happens; set `capture_mode: manual` if that is not acceptable. (3) CAPTURE_FAILED / CAPTURE success=false are reported as authorized with a processing_error failure for merchant attention. (4) `/sessions` expiry is not sent (keeps bodies deterministic); Adyen's default session lifetime applies. |
| Terms restricting third-party platforms | Platform/marketplace use may require Adyen for Platforms **[Unverified]**; not used. |

## Configuration

Credentials: `api_key` (secret), `client_key` (public, fingerprint), `hmac_key` (secret hex,
webhook). Settings: `merchant_account` (required), `live_url_prefix` (required for live),
`capture_mode` (`automatic`|`manual`), `client_environment` (Adyen Web environment string).

## Tests

`go test ./adapters/adyen/...` and `go test -fuzz FuzzParseWebhook`.
