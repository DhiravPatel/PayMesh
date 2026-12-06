# Stripe adapter (`stripe`)

Maturity: **experimental**. Nothing in this adapter has been exercised against a Stripe test
account; all fixtures are synthetic, written from the public API reference. Every method
capability is declared `Verified: experimental`, so the core excludes it from live routing unless
the tenant opts in (REQ-ADP-003).

## Provider research record (spec 11.1)

Facts are **[Verified 2026-12]** when checked against the official page listed during this
review (2026-12-04), otherwise **[Unverified]** and must be confirmed with a test account before
promoting maturity.

| Item | Record |
|---|---|
| Official docs URL(s) and review date | https://docs.stripe.com/api (2026-12-04); webhooks: https://docs.stripe.com/webhooks ; idempotency: https://docs.stripe.com/api/idempotent_requests ; currencies: https://docs.stripe.com/currencies |
| API version(s) pinned | `Stripe-Version` header from setting `api_version`, default `2024-06-20` **[Unverified that this is still accepted]**. Webhook payload shape follows the *endpoint's* API version, not this header. |
| Authentication scheme | `Authorization: Bearer <secret key>`; `sk_test_`/`sk_live_` or restricted `rk_test_`/`rk_live_` **[Unverified this revision]**. The adapter refuses a key whose mode does not match the connection environment (ReachNo). |
| Test environment and how to get access | Test mode keys from the Dashboard (free account) **[Unverified]**. |
| Merchant eligibility | Depends on the Stripe account country; Indian merchant availability has changed over time **[Unverified]**. |
| Methods and flows | card `hosted` (Checkout Session → redirect), `sdk` (unconfirmed PaymentIntent → `sdk_handoff` with `client_secret`, `publishable_key`, `payment_intent_id`), `token` (server-side confirm with a `pm_…` PaymentMethod; 3DS → `redirect` or `sdk_handoff`); wallets `apple_pay`/`google_pay` via `sdk` (card PaymentMethods in Stripe.js); international APMs `ideal`, `bancontact`, `sepa_debit`, `eps`, `p24`, `blik`, `alipay` via `sdk` **[Unverified per method/currency]**. |
| Create-payment model | PaymentIntent (`pi_…`), amount in Stripe minor units, form-encoded POST `/v1/payment_intents`; hosted flow: POST `/v1/checkout/sessions` (`cs_…`, PaymentIntent created lazily) **[Unverified this revision]**. |
| Merchant reference | `metadata[paymesh_ref]` = ProviderReference (also `client_reference_id` and `payment_intent_data[metadata]` for sessions). Metadata limits 50 keys / key 40 / value 500 chars **[Unverified]**; not unique-enforced by Stripe. |
| Idempotency | `Idempotency-Key` header on every POST, derived with `IdempotencyKeyFor(OperationID, 255)`; keys ≤ 255 chars; pruned after ≥ 24 h; replay returns the saved response *including 500 errors*; parameter mismatch → `idempotency_error`; validation failures and concurrent conflicts are not saved **[Verified 2026-12]**. Declared `strong`, KeyValidity 24 h. The request body is built deterministically (sorted form keys, sorted metadata, no clock-derived fields) so a replay is byte-identical. |
| Status inquiry | By PaymentIntent ID (`GET /v1/payment_intents/{id}?expand[]=latest_charge`) and by Checkout Session ID. By our reference only through the Search API, which is eventually consistent → `ByProviderReference: false`, lost responses resolve by idempotent replay. Refunds: by ID, or list `/v1/refunds?payment_intent=` and match `metadata[paymesh_ref]` **[Unverified consistency]**. |
| Status vocabulary | `requires_payment_method`/`requires_confirmation`/`requires_action` → requires_action (requires_payment_method with `last_payment_error` → failed); `processing` → processing; `requires_capture` → authorized; `canceled` → cancelled; `succeeded` → succeeded **[Unverified this revision]**. Refund: `pending`/`requires_action` → processing, `succeeded`, `failed`, `canceled` → failed. Dispute: see `mapping.go`. Unknown status → `unknown`. |
| Error codes | `decline_code` then `code` via `declineCodes` (mapping.go); unmapped → `unknown` **[Unverified catalogue]**. HTTP: 400 → bad_request (definitive), 401/403 → authentication, 402 card_error on server-side confirm → *failed observation* (nil error), 404 → not_found, 409 → in-flight key conflict (Maybe, retry same key), 400 `idempotency_error` → not definitive, 429 → rate_limited, 5xx → Maybe; `Stripe-Should-Retry` header honoured **[Unverified header semantics]**. |
| Webhooks | `Stripe-Signature: t=…,v1=…[,v1=…][,v0=…][,secret=…,destination=…,payload=…]`; v1 = hex HMAC-SHA256(endpoint secret, `t + "." + raw body`); any v1 may match (several during secret roll, up to 7 days); ignore v0 and debug entries; tolerance 300 s in official libraries; constant-time compare **[Verified 2026-12]**. Dedupe on event `id`. Retries up to 3 days live; no ordering guarantee **[Verified 2026-12]**. Events: `payment_intent.*`, `checkout.session.*`, `refund.created/updated/failed`, `charge.refund.updated`, `charge.refunded`, `charge.dispute.*`. Events whose `livemode` mismatches the connection are ignored. |
| Refund API | `POST /v1/refunds` with `payment_intent`, `amount`, `metadata[paymesh_ref]`, optional `reason` (duplicate/fraudulent/requested_by_customer); partial and multiple **[Unverified]**. |
| Capture/void | `capture_method=manual`; `POST /v1/payment_intents/{id}/capture` with `amount_to_capture` (partial, single capture; remainder released); void = `POST …/cancel` **[Unverified]**. Authorization validity ~7 days for cards **[Unverified]**. |
| 3-D Secure request (`ThreeDS`, contract 2.1) | `RequestThreeDS` → `payment_method_options[card][request_three_d_secure]=any` on every card flow (PaymentIntent and Checkout Session create). `any` requests 3DS with a preference for frictionless; `challenge` would force a prompt, which is not needed to satisfy an `authentication_required` soft decline; the issuer decides the flow either way. Without it Stripe's default (`automatic`) applies. Not sent for wallets/APMs. Source: https://docs.stripe.com/payments/3d-secure/authentication-flow **[Verified 2026-12 from docs; Unverified against a test account]**. |
| Mandates/recurring | Not implemented (SetupIntents / off-session not declared). |
| Settlement and transaction reports | `GET /v1/balance_transactions` (TransactionLister, `expand[]=data.source`), `GET /v1/payouts` (SettlementReporter), `GET /v1/balance_transactions?payout=` for payout items (automatic payouts only) **[Unverified]**. Amounts are in the balance currency with Stripe's sign. |
| Rate limits | Per-account limits, lower in test mode **[Unverified]**; manifest declares 25 rps reads/creates, 10 rps modifications. |
| Amount format and exponent handling | Integer minor units per Stripe's table: ISO exponent except **ISK and UGX** (sent as two-decimal, ×100), **MGA** (zero-decimal at Stripe, ISO 2 → must be whole ariary), **HUF/TWD** zero-decimal for payouts only **[Verified 2026-12 for ISK/UGX/HUF/TWD; MGA list membership Unverified]**; three-decimal BHD/JOD/KWD/OMR/TND must end in 0 **[Unverified]**. Unrepresentable amounts are rejected before sending (ReachNo), never rounded. |
| Known edge cases | (1) Idempotent replay of a 500 returns the same 500, so a lost-then-500 create cannot be resolved by replay; the attempt stays unknown until a webhook arrives. (2) `charge.refunded` no longer carries refunds by default (API ≥ 2022-11-15); refund.* events are primary. (3) Checkout Session expiry is not sent (would make the body clock-dependent); Stripe's default applies and the core enforces PayMesh expiry. (4) PaymentMethods attached to a Customer need `customer` on confirm; the token flow supports only unattached `pm_` IDs. |
| Terms restricting third-party platforms | Platforms acting for other merchants may need Stripe Connect **[Unverified]**; not used. |

## Configuration

Credentials: `secret_key` (secret), `publishable_key` (public, fingerprint), `webhook_secret`
(secret, webhook). Settings: `api_version`.

## Tests

`go test ./adapters/stripe/...` (fixtures for every mapped status, errors, idempotency, reach,
webhooks, money, redaction, reconciliation) and `go test -fuzz FuzzParseWebhook`.
