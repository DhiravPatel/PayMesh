# Adyen adapter (`adyen`)

Maturity: **experimental**. The adapter follows Adyen's public documentation and the Checkout v71
specification, read on 2026-12-19, but nothing has run against an Adyen account yet. All fixtures
are synthetic. The core keeps experimental methods out of live routing unless the tenant opts in
(REQ-ADP-001/003).

## What it can do

| Capability | Supported |
|---|---|
| Card, hosted page | Yes: `/sessions` with `mode=hosted`, the customer is redirected |
| Card, in your page | Yes: `/sessions` with Drop-in (`sdk_handoff`) |
| Apple Pay, Google Pay | Yes, with Drop-in |
| iDEAL, EPS, Alipay | Yes: `/payments`, the customer is redirected |
| Bancontact, SEPA Direct Debit, BLIK | Yes, with Drop-in |
| Manual capture, partial capture, void | Cards, wallets and SEPA Direct Debit. The other methods capture at once, so manual capture is refused for them before anything is sent |
| Refunds | Full, partial and several per payment |
| 3-D Secure on request | Cards: `authenticationData.attemptAuthentication=always` |
| [Disputes](../../docs/guides/disputes.md) | Read from webhooks; defended (a defence reason and documents) and accepted through the Disputes API v30 |
| [Saved cards](../../docs/guides/saved-methods.md) | Cards, with Drop-in or the hosted page; charged off-session, and on-session only with `one_click_without_cvc`. Not off-session in INR. See below |
| Payouts | The settlement details report is downloaded when `REPORT_AVAILABLE` arrives (credential `report_api_key`), or uploaded. See [payouts](../../docs/guides/payouts.md) |
| [Mandates](../../docs/guides/recurring-payments.md) | Cards, not in INR, see below |
| Status lookup | No |

## What you must configure

1. **Credentials**: `api_key`, `client_key` and `hmac_key` (hex, from the Standard webhook). Optional:
   `report_api_key`, the API key of a Report user with the Merchant Report Download role, to download
   payout reports.
   Under Client settings > Allowed origins of the API credential add the address of your checkout page, or
   Drop-in does not load. `hmac_key` exists only after you made the webhook, so add it to the connection then.
2. **Settings**: `merchant_account`; for live also `live_url_prefix` (Customer Area > Developers >
   API URLs); `capture_mode` must match the account's capture setting (`automatic` or `manual`);
   `client_environment` if your live region is not `live`; `one_click_without_cvc` for saved cards
   (see below).
3. **Standard webhook** (JSON, with HMAC) and these events:
   - Payments: `AUTHORISATION`, `CAPTURE`, `CAPTURE_FAILED`, `CANCELLATION`, `CANCEL_OR_REFUND`,
     `TECHNICAL_CANCEL`, `EXPIRE`. Also turn on `OFFER_CLOSED`: it is off by default, and tells
     PayMesh that the customer left.
   - Refunds: `REFUND`, `REFUND_FAILED`, `REFUNDED_REVERSED`.
   - Disputes: all dispute events. In Additional Settings > Risk turn on "Include the
     originalReference for CHARGEBACK_REVERSED events". Without it PayMesh cannot connect
     `CHARGEBACK_REVERSED`, `SECOND_CHARGEBACK` and `PREARBITRATION_WON`/`LOST` to their dispute.
     To answer disputes, give the API user the role **API dispute management**.
   - Payouts: `REPORT_AVAILABLE`, with the settlement details report generated at batch close.
4. **Delayed automatic capture**: a payment counts as succeeded when it is authorised. Use
   `capture_mode: manual` if that is too early for you.

5. **Mandates and saved cards**: give the API user the roles **API tokenise payment details** and
   **Merchant Recurring**.
6. **Saved cards**: in the webhook's Additional Settings turn on "Include Metadata in payment webhook
   for 3D Secure payments" and "Include Shopper Details". Either tells PayMesh that an
   `AUTHORISATION` saved a card, so it fetches the card (see below).

## Mandates

The customer saves a card on the hosted page with a payment of zero and 3-D Secure. Debits use
`shopperInteraction: ContAuth` and `recurringProcessingModel: UnscheduledCardOnFile`.

- `shopperReference` is the PayMesh mandate ID, so every mandate has its own token.
- The account must capture automatically (`capture_mode`), or nobody would capture a debit.
- INR is not offered: Indian cards need a mandate object and a notice before each debit.
- SEPA is not offered: Adyen does not check the account, and an unpaid debit arrives as a chargeback weeks later.
- A refused debit that Adyen's Auto Rescue tries again stays `processing`.

**[Unverified]**: a zero-value hosted session for this model on v71 (one page names only `CardOnFile`), and
Adyen's answer for a shopper without a token.

## What is sent

| PayMesh field | Adyen field |
|---|---|
| Provider reference | `reference`, with `-manual` added for manual capture and `-direct` for methods that capture at once. You see these endings in Adyen's reports |
| `statement_descriptor` | `shopperStatement`, if it has at most 22 characters and only letters, digits, spaces and `. , ' _ - ? + * /` |
| `billing_address`, `shipping_address` | `billingAddress`, `deliveryAddress`, for cards. Adyen refuses an incomplete address, so it is sent only with street, house number, city, postal code and a valid country, and in the US and Canada a two-letter state. The house number is read from the start or end of `line1` |
| `card.installments` | `installmentOptions`, only for BRL (2-99): the customer can choose that number or pay at once. Not sent for Mexico and Japan, where Adyen documents no "pay at once" choice and other cards would be refused |

## Saved cards

A payment with `setup_future_usage` stores the card in the `/sessions` request
(`storePaymentMethodMode: enabled`, `shopperInteraction: Ecommerce`, `recurringProcessingModel`
`CardOnFile` for `on_session` and `UnscheduledCardOnFile` for `off_session`).

- `shopperReference` is the attempt's provider reference (without `-manual`/`-direct`), so every
  saved card has its own shopper. Removing one card touches no other, and the shopper of a
  mandate is never used.
- The token is never read from the webhook, where it is unsigned. After a successful
  `AUTHORISATION` that is marked as a save (the `paymesh_save` metadata, the shopper details, or
  `tokenization.*` fields), PayMesh reads the shopper's card with `GET /storedPaymentMethods`.
  Brand, last four digits and expiry come from that answer. The legacy `RECURRING_CONTRACT`
  webhook is not used.
- If the webhook says a card was stored but the lookup does not show it yet, or the lookup fails
  with an error that may pass, the webhook is processed again, for at most five minutes after the
  event. After that the payment state is applied without the card, because Adyen has no other way
  to tell PayMesh the payment's state. A missing role is not retried. The card then stays at
  Adyen under the attempt's reference: delete it in the Customer Area.
- Off-session payments: `/payments` with `storedPaymentMethodId`, `shopperInteraction: ContAuth`,
  `recurringProcessingModel: UnscheduledCardOnFile` and no security code. A bank that asks for
  3-D Secure fails the payment with `authentication_required`. Before charging, PayMesh reads the
  card with `GET /storedPaymentMethods`: a card saved with `on_session` (its
  `supportedRecurringProcessingModels` lack `UnscheduledCardOnFile`, "the type of recurring payment
  that the stored payment details can be used for", managing-tokens page, 2026-12-10) is refused
  before anything is sent. If the lookup fails, nothing is sent either.
- On-session payments (one-click) use `CardOnFile`. Adyen refuses them without the security code
  unless Adyen Support enabled `skipCvcForOneClick` for the merchant account. PayMesh never
  handles the security code, so set the connection setting `one_click_without_cvc` to `true`
  only after Support enabled it; otherwise these payments are refused before anything is sent.
  If the bank asks for 3-D Secure, the customer gets Adyen's action like any card payment.
- Manual capture works as for other card payments.
- INR: saving for `off_session` and off-session payments are refused. Indian cards fall under the
  RBI card-on-file rules, and recurring debits need an e-mandate, which this adapter does not offer:
  use a [mandate](../../docs/guides/recurring-payments.md) on another connection. Saving for
  `on_session` is allowed.
- Deleting a saved card calls `DELETE /storedPaymentMethods/{id}`. Adyen keeps no customer record
  apart from the card, so erasing a customer needs nothing more.

**[Unverified]**: Adyen's answer for deleting a card that is already gone (PayMesh lists the
shopper's cards to check); whether a 3-D Secure step on a one-click payment completes without a
`/payments/details` call (redirect actions do for redirect methods; the native `threeDS2` action is
handed to Adyen Web without a details callback); which payment methods carry `tokenization.*` in
the webhook.

## Facts and sources

Read on 2026-12-08 in the page named, unless marked **[Unverified]**.

| Item | Record |
|---|---|
| Requests | Every request body of the tests was checked against Adyen's OpenAPI specification for Checkout v71 |
| Endpoints | Test `checkout-test.adyen.com/v71`, live `{prefix}-checkout-live.adyenpayments.com/checkout/v71`. https://docs.adyen.com/development-resources/live-endpoints |
| Browser SDK | checkout.js loads Adyen Web Drop-in 5.68.0 with Subresource Integrity (`ADYEN_SDK` in web/checkout/src/provider-sdk.ts). Installment options need 5.21.0 or newer |
| Idempotency | Every create, capture, void and refund has a key made from the PayMesh operation: at most 64 characters, valid for 7 days or more, per company account. 409, or 422 with code 704, means the first request is running or done: the outcome is unknown and the same request is sent again. `transient-error: true` allows a resend. https://docs.adyen.com/development-resources/api-idempotency |
| Same key, other body | **[Unverified: not documented]**. Bodies are always the same for one operation |
| Redirect methods | The payment is authorised without `/payments/details`, which only reads the result. The webhook brings it. https://docs.adyen.com/online-payments/release-notes |
| Result codes | https://docs.adyen.com/online-payments/build-your-integration/payment-result-codes |
| Refusal reasons | https://docs.adyen.com/development-resources/refusal-reasons. Unknown reasons become `unknown` |
| Capture | `additionalData.manualCapture=true` overrides the account setting. Automatic captures send no `CAPTURE` event. https://docs.adyen.com/online-payments/capture |
| Webhook signature | HMAC-SHA256 over eight fields, among them the merchant reference. Everything else in the body is unsigned and never makes a payment succeed. https://docs.adyen.com/development-resources/webhooks/secure-webhooks/verify-hmac-signatures |
| Webhook answer | Any 2xx status; the adapter also sends `[accepted]`. https://docs.adyen.com/development-resources/webhooks/handle-webhook-events |
| Disputes | `CHARGEBACK_REVERSED` is not final (under review); `ISSUER_RESPONSE_TIMEFRAME_EXPIRED` means won; `DISPUTE_DEFENSE_PERIOD_ENDED` means lost. https://docs.adyen.com/risk-management/disputes-api/dispute-notifications |
| Disputes API | v30 at `ca-test.adyen.com/ca/services/DisputeService/v30`; live `ca-live.adyen.com` from Adyen's Go library **[Unverified on docs.adyen.com]**. Reasons, documents (PDF 2 MB, JPEG/TIFF 10 MB), defend, accept; no status call; refusals are `success: false` with a documented `errorMessage`. Role "API dispute management". https://docs.adyen.com/risk-management/disputes-api and its reference page; DisputeService-v30.json in github.com/Adyen/adyen-openapi (2026-12-09) |
| Second defence | Answered "Dispute already defended.", which PayMesh takes as proof that the first arrived. That supplying documents gives the same answer is **[Unverified]** |
| `disputeStatus` | Unsigned; only lets `Lost`/`Accepted` on `CHARGEBACK` mean lost (`Pending` is defined only for `CHARGEBACK_REVERSED`, so it never ends the time to respond). Not sent for payments in Brazil. https://docs.adyen.com/risk-management/disputes-api/dispute-notifications |
| Report download | `REPORT_AVAILABLE`: `pspReference` is the file name (signed), `reason` the URL (unsigned, not used). GET with the Report user's `X-API-Key`. Live host `ca-live.adyen.com` **[Unverified: only the test URL is shown]**. https://docs.adyen.com/reporting/automatically-get-reports (2026-12-09) |
| Amounts | ISO decimals except CLP 2, CVE 0, IDR 0, ISK 2. ANG, BGN and LBP are not on the page, so they are not offered. https://docs.adyen.com/development-resources/currency-codes |
| Metadata | 20 keys, 20 characters per key, 80 per value (v71 specification) |
| Reference length | 80 characters (v71 specification of `/payments`); PayMesh references are much shorter |
| Saved cards | Storing, token payments, `GET`/`DELETE /storedPaymentMethods` and the roles: https://docs.adyen.com/online-payments/tokenization/create-tokens, https://docs.adyen.com/online-payments/tokenization/make-token-payments, https://docs.adyen.com/online-payments/tokenization/managing-tokens (2026-12-09) |
| Webhook metadata | Included for 3-D Secure payments only with the additional setting named above. https://docs.adyen.com/development-resources/webhooks/webhook-types/additional-settings |
| Rate limits | **[Unverified: no published limits found]**; the manifest is careful (20 creates and 10 changes a second) |
| Currencies and methods per account | **[Unverified: only an account can tell]** |

## Known limits

- `CAPTURE_FAILED` can arrive days after a capture succeeded. The payment stays `succeeded` with
  `capture_failed: true`, and you get `payment.capture_failed` with Adyen's reason. What to do
  depends on it: https://docs.adyen.com/online-payments/capture/failure-reasons/
- After a refused card the customer can try again in the same session. PayMesh reports the refusal
  as a failed attempt and corrects it if a later try is captured.
- `PREARBITRATION_ISSUER_WITHDRAWN` stays under review, because it can be pending or won.
- Pre-arbitration answers (`acceptPreArbitration` and the others) need Adyen's approval and are not offered:
  answer them in the Customer Area and record that with `handled_externally`.
- Only the batch settlement details report is downloaded; other reports are uploaded by hand.

## Tests

`go test ./adapters/adyen/...` and `go test -fuzz FuzzParseWebhook`.
