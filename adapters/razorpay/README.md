# Razorpay adapter (`razorpay`)

Maturity: **experimental**. No Razorpay test account was used to build or verify this adapter;
all fixtures in the tests are synthetic, shaped after the documented entities. Per REQ-ADP-001/003
nothing here may be promoted until a conformance report against a Razorpay test account exists.

Status markers: **[Verified 2026-12]** = checked against the official Razorpay docs on
2026-12-04 (URL given); **[Unverified]** = from the PayMesh spec or prior knowledge, must be
confirmed against current docs and a test account.

## Provider research record (spec 11.1)

| Item | Record |
|---|---|
| Official docs URL(s) and review date | https://razorpay.com/docs/api/ (reviewed 2026-12-04): orders/create, orders/fetch-all, payments, payments/capture, payments/fetch-with-id, refunds/create-normal, settlements, settlements/fetch-all, settlements/fetch-recon, webhooks/validate-test, webhooks/payments, errors/payments/list |
| API version(s) pinned | `v1` REST paths (Razorpay does not version by header) |
| Authentication scheme | HTTP Basic `key_id:key_secret` [Verified 2026-12, orders/create]. Test keys `rzp_test_`, live `rzp_live_` [Unverified]. Same host `api.razorpay.com` for test and live [Verified 2026-12]. |
| Test environment and how to get access | Test mode via test keys from the Razorpay Dashboard [Unverified]. |
| Merchant eligibility | Indian businesses; international acceptance needs activation [Unverified]. Adapter declares INR / IN only. |
| Methods and flows | Checkout handles card, UPI (intent/QR), netbanking, wallet, EMI, paylater [Unverified per account]. S2S UPI (`POST /v1/payments/create/upi`, `upi.flow` intent/collect, response `razorpay_payment_id` + `link`) [Unverified] — enabled only with connection setting `upi_s2s=true`. UPI collect declared only with `upi_s2s=true` and `upi_collect=true` (NPCI restrictions, spec 10.2.4). |
| Create-payment model | Order (`POST /v1/orders`, amount in minor units, `receipt`, `notes`) → payment via Checkout or S2S [Verified 2026-12 for orders]. Checkout handoff payload: `key_id` (public), `order_id`, `amount`, `currency`, `notes.paymesh_ref`, optional `method`, `callback_url`, `name`, `description`. Manual capture requested with `payment_capture: false` on the order [Unverified: the current orders/create page no longer documents `payment_capture`; confirm or switch to account-level capture settings]. |
| Merchant reference field | `receipt` = ProviderReference; max 40 chars, must be unique, ASCII only ("receipt: the length must be no more than 40", "BAD_REQUEST_ENCODING_VALIDATION_FAILED") [Verified 2026-12]. Attempt IDs (30 chars) fit. Also written into order/payment `notes.paymesh_ref` (≤ 15 notes, ≤ 256 chars each [Verified 2026-12]). |
| Idempotency mechanism | Orders: none documented; duplicate receipt → 400 "Duplicate request. This request has already been processed." [Verified 2026-12] → declared **weak**. The adapter maps that error to `ReachMaybe`, not definitive, so the core resolves it by status inquiry. Refunds: optional `X-Refund-Idempotency` header (≥ 10 chars, `[A-Za-z0-9_-]`) plus unique `receipt` [Verified 2026-12]; the adapter sends both (key = refund ProviderReference) but still declares **weak** until a test account confirms the replay semantics. Capture: second capture → "already captured" → weak. |
| Status inquiry | By order ID (`GET /v1/orders/{id}` + `/payments`), by payment ID (`GET /v1/payments/{id}`), and by our reference via `GET /v1/orders?receipt=` [Verified 2026-12, orders/fetch-all]. Visibility delay unknown; declared 60 s [Unverified]. Unknown IDs are reported as 400 "The id provided does not exist" [Verified 2026-12, capture errors] → mapped to not-found. |
| Status vocabulary | Payment: `created`→requires_action, `authorized`→authorized, `captured`→succeeded, `refunded`→succeeded (refunds tracked separately), `failed`→failed [statuses Verified 2026-12]. Order (used only when no payment is visible): `created`→requires_action, `attempted`→processing, `paid`→succeeded [Verified 2026-12]. Refund: `pending`→processing, `processed`→succeeded, `failed`→failed [Verified 2026-12]. Precedence across an order's payments: any captured → succeeded (extra captured payments reported as `DuplicateProviderPayments`); else any authorized → authorized; else the latest payment's status. |
| Error codes → normalized mapping | `errorMap` in `mapping.go` is total over every `error_reason` on https://razorpay.com/docs/errors/payments/list [Verified 2026-12 list]; mapping choices are PayMesh decisions, with per-method overrides (`upi:payment_cancelled` → `upi_customer_declined`, `netbanking:bank_not_available` → `netbanking_bank_unavailable`, ...). Unmapped → `unknown`. API error envelope `{"error":{code,description,source,step,reason,field}}` [Verified 2026-12]. |
| Webhook events, signature, retry, event ID, ordering | `X-Razorpay-Signature` = hex HMAC-SHA256(raw body, webhook secret) [Verified 2026-12]; `x-razorpay-event-id` is unique per event [Verified 2026-12] but outside the signature, so it is only recorded (provider event id); the dedupe key is a hash of the signed raw body (a replay with a changed header is a duplicate). No timestamp header → no replay window; the signed `created_at` is the webhook timestamp, and the core drops webhooks older than its 400-day dedupe horizon. Events mapped: `payment.authorized`, `payment.captured`, `payment.failed`, `order.paid`, `refund.created`, `refund.processed`, `refund.failed` [event names Unverified except payment.captured payload shape, Verified 2026-12]; others (disputes, subscriptions, ...) are ignored. Retry policy / ordering: duplicates and out-of-order delivery possible [Unverified]. Payment webhooks carry no receipt; the adapter reads `notes.paymesh_ref` (set via Checkout/S2S notes) and always fills `ProviderOrderID`/`ProviderPaymentID`. |
| Refund API | `POST /v1/payments/{id}/refund` with `amount`, `speed` (`normal`/`optimum`), `receipt`, `notes`; partial and multiple; "blocked due to ongoing dispute"; normal refunds fail for payments older than 6 months [Verified 2026-12]. `GET /v1/refunds/{id}` and `GET /v1/payments/{id}/refunds` [Unverified paths]. |
| Capture/void | `POST /v1/payments/{id}/capture` with `amount` + `currency`; amount must equal the authorized amount (no partial capture) [Verified 2026-12; note the capture page's endpoint line omits `/capture` while the payments index lists `/v1/payments/:id/capture` — the adapter uses the latter]. No void API; uncaptured payments are auto-refunded after a period [Unverified]. |
| Mandates/recurring | Subscriptions / recurring tokens exist [Unverified]; not implemented. |
| Settlement and transaction report APIs | `GET /v1/settlements` (from, to, count ≤ 100, skip; statuses created/processed/failed) and `GET /v1/settlements/recon/combined?year&month&day&count≤1000&skip` [Verified 2026-12]. The recon API is date-keyed, so `ListSettlementItems` queries the settlement's creation day (IST) and filters by `settlement_id` [Unverified that items always appear on that day]. Settlement `amount` treated as net and `fees` as fee incl. tax [Unverified]. `ListTransactions` pages `GET /v1/orders?expand[]=payments` then `GET /v1/refunds` [orders params Verified 2026-12; refunds listing Unverified]. |
| Rate limits | Not published per endpoint [Unverified]; manifest declares conservative token buckets. |
| Amount format | Integer minor units (paise) [Verified 2026-12]; three-decimal currencies need a trailing 0 [Verified 2026-12] — irrelevant while only INR is declared. Minimum INR 1.00 [Verified 2026-12]. |
| Known edge cases | `notes` is `[]` when empty (lenient decoding); order stays `paid` after refunds [Verified 2026-12]; a failed payment does not fail the order (customer can retry in Checkout) — the adapter reports the latest payment's state and relies on the core's late-success rule; "another operation is in progress" lock errors are retryable. |
| Terms restricting third-party platforms | Not reviewed [Unverified]. |

## Capabilities declared

Methods (all `experimental`): upi (intent, qr; collect only when enabled), card (hosted, sdk),
netbanking, wallet, emi (card, cardless), paylater. INR / IN. Manual capture (full amount only),
refunds (partial, multiple, instant via `optimum`, status inquiry, 180-day window), webhooks
(hmac-sha256-raw-body-hex, body-hash dedupe), idempotency weak/weak/weak, status by reference and by ID,
settlements + transactions. ThreeDS not declared: 3DS/AFA runs inside Checkout on its own and there
is no per-payment request for it, so `RequestThreeDS` (contract 2.1) cannot be honoured.

Optional interfaces: `Capturer`, `SettlementReporter`, `TransactionLister`, `HealthProber`.
Not implemented: `Voider`, `Canceller` (Razorpay orders cannot be cancelled), `MandateProvider`,
`DisputeProvider`.
