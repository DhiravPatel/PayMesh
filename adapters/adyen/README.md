# Adyen adapter (`adyen`)

Maturity: **experimental**. The adapter follows Adyen's public documentation and the Checkout v71
specification, read on 2026-12-08, but nothing has run against an Adyen account yet. All fixtures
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
| Disputes | Read from webhooks; answer them in the Customer Area |
| Saved cards | **No**, see below |
| Payouts | Upload the settlement details report, see [payouts](../../docs/guides/payouts.md) |
| [Mandates](../../docs/guides/recurring-payments.md) | Cards, not in INR, see below |
| Status lookup | No |

## What you must configure

1. **Credentials**: `api_key`, `client_key` and `hmac_key` (hex, from the Standard webhook).
2. **Settings**: `merchant_account`; for live also `live_url_prefix` (Customer Area > Developers >
   API URLs); `capture_mode` must match the account's capture setting (`automatic` or `manual`);
   `client_environment` if your live region is not `live`.
3. **Standard webhook** (JSON, with HMAC) and these events:
   - Payments: `AUTHORISATION`, `CAPTURE`, `CAPTURE_FAILED`, `CANCELLATION`, `CANCEL_OR_REFUND`,
     `TECHNICAL_CANCEL`, `EXPIRE`. Also turn on `OFFER_CLOSED`: it is off by default, and tells
     PayMesh that the customer left.
   - Refunds: `REFUND`, `REFUND_FAILED`, `REFUNDED_REVERSED`.
   - Disputes: all dispute events. In Additional Settings > Risk turn on "Include the
     originalReference for CHARGEBACK_REVERSED events". Without it PayMesh cannot connect
     `CHARGEBACK_REVERSED`, `SECOND_CHARGEBACK` and `PREARBITRATION_WON`/`LOST` to their dispute.
4. **Delayed automatic capture**: a payment counts as succeeded when it is authorised. Use
   `capture_mode: manual` if that is too early for you.

5. **Mandates**: give the API user the role **API tokenise payment details**.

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

## Why saved cards are not supported

Adyen can store cards, but the adapter contract cannot carry the flow safely:

- Adyen reports the stored card in a separate webhook (`recurring.token.created`) that has its own
  endpoint and no payment state. The core needs a state with every payment observation.
- The normal webhook has the token only for some payment methods, outside the signature. A missed
  token would leave a card stored at Adyen that PayMesh can never delete.
- There is no lookup to ask for it later: `GET /sessions/{id}` needs the `sessionResult` from the
  customer's return, which adapters do not get.
- Charging a saved card while the customer is present needs the security code in Adyen's encrypted
  form, or a 3-D Secure step in `/payments/details`. The contract has neither.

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
| Amounts | ISO decimals except CLP 2, CVE 0, IDR 0, ISK 2. ANG, BGN and LBP are not on the page, so they are not offered. https://docs.adyen.com/development-resources/currency-codes |
| Metadata | 20 keys, 20 characters per key, 80 per value (v71 specification) |
| Reference length | 80 characters (v71 specification of `/payments`); PayMesh references are much shorter |
| Rate limits | **[Unverified: no published limits found]**; the manifest is careful (20 creates and 10 changes a second) |
| Currencies and methods per account | **[Unverified: only an account can tell]** |

## Known limits

- `CAPTURE_FAILED` can arrive days after a capture succeeded. The payment stays `succeeded` with
  `capture_failed: true`, and you get `payment.capture_failed` with Adyen's reason. What to do
  depends on it: https://docs.adyen.com/online-payments/capture/failure-reasons/
- After a refused card the customer can try again in the same session. PayMesh reports the refusal
  as a failed attempt and corrects it if a later try is captured.
- `PREARBITRATION_ISSUER_WITHDRAWN` stays under review, because it can be pending or won.

## Tests

`go test ./adapters/adyen/...` and `go test -fuzz FuzzParseWebhook`.
