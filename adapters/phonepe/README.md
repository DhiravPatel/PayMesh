# PhonePe PG adapter (`phonepe`) — legacy "PG v1" checksum scheme

> **Warning — legacy API.** This adapter implements PhonePe's older "PG v1" integration
> (`/pg/v1/pay`, `X-VERIFY` salted SHA-256 checksums). During the 2026-12-04 review the PG v1
> reference pages (`developer.phonepe.com/v1/reference/...`) redirected to the newer Standard
> Checkout (v2) documentation or returned 404. Newer PhonePe API generations authenticate with
> OAuth-style client credentials. New merchants are likely to be onboarded only on v2, so a
> separate v2 adapter (or a v2 mode of this one) is probably required before PhonePe can be
> offered generally. Use this adapter only for merchants who hold PG v1 credentials
> (merchant ID + salt key + salt index).

Maturity: **experimental**. No PhonePe UAT account was used; all fixtures are synthetic. Per
REQ-ADP-001/003 nothing here may be promoted until a conformance report against a PhonePe UAT
account exists.

Status markers: **[Verified 2026-12 via search result snippets of developer.phonepe.com]** —
the v1 pages themselves could not be opened, only search-engine snippets of them;
**[Unverified]** — from the PayMesh spec or prior knowledge of PG v1, must be confirmed.

## Provider research record (spec 11.1)

| Item | Record |
|---|---|
| Official docs URL(s) and review date | https://developer.phonepe.com/ (reviewed 2026-12-04). v1 pages `developer.phonepe.com/v1/reference/pay-api-1` → redirect to v2 create-payment reference; `.../v1/reference/check-status-api` → 404. |
| API version(s) pinned | PG v1 (`/pg/v1/*`). |
| Authentication scheme | No auth header; every request carries `X-VERIFY = hex(SHA-256(base64(payload) + apiPath + saltKey)) + "###" + saltIndex` [Verified 2026-12 via search result snippets, for `/pg/v1/pay`]. GET status: `X-VERIFY = hex(SHA-256(apiPath + saltKey)) + "###" + saltIndex` plus `X-MERCHANT-ID` [Unverified]. The path is the API path without the `/apis/...` base prefix [Unverified for status/refund]. |
| Test environment and access | UAT base `https://api-preprod.phonepe.com/apis/pg-sandbox` (pay endpoint `.../pg/v1/pay`), UAT salt index 1 [Verified 2026-12 via search result snippets]. Production base `https://api.phonepe.com/apis/hermes` [Verified 2026-12 via search result snippets]. UAT credentials from PhonePe onboarding [Unverified]. Calls must be made from the backend (CORS) [Verified 2026-12 via search result snippets]. |
| Merchant eligibility | Indian merchants onboarded with PhonePe PG [Unverified]. INR only. |
| Methods and flows | One endpoint for all instruments, selected by `paymentInstrument.type` [Verified 2026-12 via search result snippets]. Types used: `PAY_PAGE` (hosted page: cards, net banking, wallets), `UPI_INTENT` (optional `targetApp`), `UPI_QR`, `UPI_COLLECT` (`vpa`) [Unverified]. Collect declared only with setting `upi_collect=true` (NPCI restrictions, spec 10.2.4). |
| Create-payment model | `POST /pg/v1/pay`, body `{"request": base64(json)}`; payload `merchantId`, `merchantTransactionId`, `merchantUserId`, `amount` (paise), `redirectUrl`, `redirectMode` (`REDIRECT`/`POST`, setting `redirect_mode`), `callbackUrl`, `mobileNumber` (optional), `paymentInstrument` [Unverified]. Response `data.instrumentResponse`: `redirectInfo{url,method}` → `redirect`; `intentUrl` → `upi_intent`; `qrData` → `upi_qr`; collect → `upi_collect_pending` [Unverified]. |
| Merchant reference field | `merchantTransactionId` = ProviderReference; ≤ 38 chars, `[A-Za-z0-9_-]`, unique [Unverified]. Attempt and refund references (30 chars) fit. `merchantUserId` (≤ 36 chars [Unverified]) is derived as `"pm" + first 34 hex of SHA-256(payment reference)`: refund requests carry no customer, so a value derivable from the payment reference keeps pay and refund consistent and avoids forwarding tenant customer IDs. |
| Idempotency mechanism | No idempotency key; `merchantTransactionId` uniqueness → **weak** [Unverified]. Any error whose code/message contains "DUPLICATE" on create is mapped to `ReachMaybe`, not definitive, so the core resolves it by status inquiry. |
| Status inquiry | `GET /pg/v1/status/{merchantId}/{merchantTransactionId}` — keyed by our reference, so lost create responses need nothing else [Unverified]. `ByProviderID` false. Visibility delay unknown; 60 s declared. PhonePe has historically required merchants to poll status at a documented cadence (e.g. every few seconds early, backing off, until a terminal state or timeout) when callbacks are delayed [Unverified]; the core's polling schedule (spec 10.2.2) must be checked against it. |
| Status vocabulary | Envelope `code`: `PAYMENT_INITIATED`→requires_action, `PAYMENT_PENDING`→processing, `PAYMENT_SUCCESS`→succeeded, `PAYMENT_ERROR`→failed, `PAYMENT_DECLINED`→failed, `TIMED_OUT`→failed, `TRANSACTION_NOT_FOUND`→NotFound observation (2xx or 4xx). Fallback on `data.state`: `COMPLETED`→succeeded, `FAILED`→failed, `PENDING`→processing; anything else → unknown. `BAD_REQUEST`, `AUTHORIZATION_FAILED`, `INTERNAL_SERVER_ERROR`, `TOO_MANY_REQUESTS` are API errors, not states. Refunds use the same codes (`PAYMENT_SUCCESS`→succeeded, `PAYMENT_PENDING`/`PAYMENT_INITIATED`→processing, `PAYMENT_ERROR`/`PAYMENT_DECLINED`/`TIMED_OUT`→failed). All [Unverified]. |
| Error codes → normalized mapping | `data.responseCode` (NPCI-style UPI codes relayed by PhonePe) via `errorMap`: ZA, ZM, Z6 → upi_customer_declined; Z9 → insufficient_funds; Z8, Z7 → upi_daily_limit_exceeded; U69 → upi_timeout_customer; ZH, XH → upi_vpa_invalid; U16 → risk_rejected_by_provider; U30 → processing_error; XY → upi_bank_unavailable [all Unverified]. Without a responseCode the envelope code decides (`TIMED_OUT` → upi_timeout_customer for UPI else expired; `PAYMENT_DECLINED` → upi_customer_declined / card_declined; `PAYMENT_ERROR` → processing_error). An unmapped responseCode → `unknown`. Card/net-banking response codes on PAY_PAGE are not known and map to `unknown`. |
| Webhook events, signature, retry, event ID, ordering | Server-to-server callback to `callbackUrl`: body `{"response": "<base64 json>"}` (same shape as the status response), header `X-VERIFY = hex(SHA-256(base64response + saltKey)) + "###" + saltIndex` [Unverified]. The adapter verifies the hash and requires the salt index to match the configured one. No event ID and no timestamp → dedupe key = SHA-256 of the signed base64 response (identical retries dedupe; a state change produces a new key); no replay window. Payment vs refund: CreateRefund appends `paymesh_kind=refund` to the callback URL; that query hint is **not signed** — a mislabelled genuine callback only yields an observation the core cannot match to an object of that kind. Retry policy and ordering [Unverified]. Callbacks are best-effort; status inquiry is authoritative. |
| Refund API | `POST /pg/v1/refund` with `{merchantId, merchantUserId, originalTransactionId (payment merchantTransactionId), merchantTransactionId (refund reference), amount, callbackUrl}` [Unverified]. Partial and multiple declared [Unverified]; instant not supported; window unknown. Refund status via the status API with the refund's merchantTransactionId [Unverified]. |
| Capture/void | Not offered in PG v1 as far as known [Unverified]; not implemented. |
| Mandates/recurring | PhonePe AutoPay exists as a separate product [Unverified]; not implemented. |
| Settlement and transaction report APIs | None known for PG v1 [Unverified]; not implemented. |
| Rate limits | Not published in material reviewed [Unverified]; conservative manifest defaults. |
| Amount format | Integer paise [Unverified]; INR only. |
| Known edge cases | v1 docs no longer reachable; PENDING can persist (UPI) — never mapped to failed; `merchantTransactionId` cannot be reused after failure [Unverified]; status responses for a different transaction are rejected as protocol errors. |
| Terms restricting third-party platforms | Not reviewed [Unverified]. |

## Credentials and settings

`merchant_id` (fingerprint), `salt_key` (secret; webhook verification), `salt_index`.
Settings: `redirect_mode` (REDIRECT|POST), `upi_target_app`, `upi_collect`.

## Capabilities declared

Methods (all `experimental`): upi (intent, qr; collect only when enabled), card (hosted),
netbanking (redirect), wallet (redirect) — non-UPI methods only through PAY_PAGE. INR / IN.
No manual capture, void, cancel, mandates, settlements or disputes. Refunds: partial, multiple,
status inquiry. Webhooks: `sha256-salted-base64-response`, no event ID, no timestamp.
Idempotency weak/weak. Status by reference (not by provider ID), 60 s visibility delay. ThreeDS
not declared: 3DS/AFA runs on PAY_PAGE on its own; no per-payment request to honour
`RequestThreeDS` (contract 2.1).

Optional interfaces: `HealthProber` only.
