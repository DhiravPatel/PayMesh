# Stripe adapter (`stripe`)

Maturity: **experimental**. The adapter follows Stripe's public documentation and API
specification, read on 2026-12-19, and its live tests and a hosted card payment passed with a Stripe test account on 2026-12-20. All fixtures
are synthetic. The core keeps experimental methods out of live routing unless the tenant opts in
(REQ-ADP-003).

## What it can do

| Capability | Supported |
|---|---|
| Card, hosted page | Yes: a Checkout Session, the customer is redirected |
| Card, in your page | Yes: an unconfirmed PaymentIntent for Stripe.js (`sdk_handoff`) |
| Saved card | Yes: on-session and off-session |
| Apple Pay, Google Pay | Yes, through Stripe.js |
| iDEAL, Bancontact, SEPA Direct Debit, EPS, P24, BLIK, Alipay | Yes, through Stripe.js |
| Manual capture, partial capture, void | Cards and wallets only. One capture per payment; the rest is released |
| Refunds | Full, partial and several per payment |
| Cancel before the customer paid | Yes: the Checkout Session is expired, or the PaymentIntent cancelled |
| 3-D Secure on request | Cards: `request_three_d_secure=any` |
| Disputes | Yes: webhooks, list, evidence with files, accept. Appeals only in the Stripe Dashboard |
| Transactions and payouts | Yes; payout items only for automatic payouts |
| [Mandates](../../docs/guides/recurring-payments.md) | Card (not in INR) and SEPA Direct Debit, see below |
| Installments | No |

## What you must configure

1. **Keys**: `secret_key` and `publishable_key`; add `webhook_secret` once the endpoint exists. Test keys work only on test
   connections and live keys only on live ones. A restricted key (`rk_...`) needs write access to
   PaymentIntents, Checkout Sessions, Refunds, Customers, PaymentMethods, Disputes and Files, and read access to
   SetupIntents, Balance transactions and Payouts.
2. **Webhook endpoint** with these events:
   - `payment_intent.created`, `.requires_action`, `.processing`, `.amount_capturable_updated`,
     `.succeeded`, `.payment_failed`, `.canceled`
   - `checkout.session.completed`, `.expired`, `.async_payment_succeeded`, `.async_payment_failed`
   - `setup_intent.succeeded` (mandates)
   - `refund.created`, `refund.updated`, `refund.failed`, `charge.refunded`, `charge.refund.updated`
   - `charge.dispute.created`, `.updated`, `.closed`, `.funds_withdrawn`, `.funds_reinstated`
3. **API version of the endpoint**: create it with `2025-03-31.basil` or newer.
4. **Statement prefix** in the Dashboard (shortened descriptor, 2-10 characters): Stripe puts it in
   front of the payment's statement text on card statements.
5. **Saved cards**: your terms must tell customers that the card is stored and how it is charged.

The setting `api_version` changes the `Stripe-Version` header. The default is
`2026-07-29.dahlia`. A version before 2025-03-31 is replaced by the default: those versions create
a refund object for every partial capture and cancelled authorization, and PayMesh would record
refunds that never happened.

## What is sent

| PayMesh field | Stripe field |
|---|---|
| Provider reference | `metadata[paymesh_ref]`, and `client_reference_id` for Checkout |
| `statement_descriptor` | `statement_descriptor_suffix` for cards and wallets, `statement_descriptor` for other methods (5-22 characters). Text Stripe would refuse is left out: it must be ASCII, at most 22 characters, with a letter and without `< > \ ' " *` |
| `shipping_address` | `shipping`, for cards and wallets, only when the customer name and `line1` are known |
| `billing_address` | Not sent: Stripe has no field for it here, and takes it from what Stripe.js or Checkout collects |
| `card.installments` | Not sent: Stripe offers plans only to accounts in some countries, and only after it has seen the card. The customer is charged in full |

If your own page passes `shipping` to Stripe.js, do not send `shipping_address` as well.

## Saved cards

| Step | What happens |
|---|---|
| Save, hosted page | `payment_intent_data[setup_future_usage]`. Checkout creates the Stripe Customer when the customer pays (`customer_creation=always`), so an abandoned page leaves nothing behind |
| Save, in your page | A Stripe Customer is created first. It holds only the PayMesh customer id, no personal data. If that call fails, no payment was attempted |
| Next save | The same Stripe Customer is used. If it was deleted at Stripe, a new one is made |
| Charge, customer present | `customer` + `payment_method`, confirmed on the server; 3-D Secure redirects the customer |
| Charge, customer absent | The same with `off_session=true`. A bank that wants authentication declines with `authentication_required` |
| Remove | The card is detached, which cannot be undone. Erasing a customer also deletes the Stripe Customer |

The saved card is read from the payment, not from webhooks, so it appears a moment after payment.

## Mandates

| Step | What happens |
|---|---|
| Create | A Stripe Customer without personal data, then a Checkout Session with `mode=setup` |
| Approve | The customer saves the card or bank account; the mandate is then the PaymentMethod |
| Debit | A PaymentIntent with `off_session=true`. SEPA debits stay `processing` for about 5 working days |
| Revoke | The PaymentMethod is detached, which cannot be undone |

Stripe keeps no terms for these, so PayMesh enforces the amount and the dates. Indian cards need an
e-mandate that PaymentIntents do not offer.

## Facts and sources

Read on 2026-12-08 in the page named, unless marked **[Unverified]**.

| Item | Record |
|---|---|
| Requests | Every request body of the tests was checked against Stripe's OpenAPI specification for `2026-07-29.dahlia`, and the create calls also for `2026-11-18.endive`. From 2026-08-26 (PaymentIntents) and 2026-09-30 (Checkout) `allowed_payment_method_types` replaces `payment_method_types`; the adapter switches by itself |
| Idempotency | Every create, capture, void and refund has a key made from the PayMesh operation. Keys have at most 255 characters and are kept for at least 24 hours; the first answer is returned again, also a 500. https://docs.stripe.com/api/idempotent_requests |
| Errors | 409: the same key is still running, send it again. 424 and 5xx: outcome unknown. `Stripe-Should-Retry` is followed. https://docs.stripe.com/error-low-level |
| Declines | https://docs.stripe.com/declines/codes and https://docs.stripe.com/error-codes. Unknown codes become `unknown` |
| Amounts | ISK and UGX are sent times 100; MGA has no decimals. https://docs.stripe.com/currencies. BHD, JOD, KWD, OMR, TND, BGN and STN are not on that page, so they are not offered |
| Currencies per account | The list depends on the account's country **[Unverified: only an account can tell]** |
| Authorization | Usually valid for 7 days (Visa: 5 days when the customer is absent). https://docs.stripe.com/payments/place-a-hold-on-a-payment-method |
| Lookup | By PaymentIntent or Checkout Session id. Search is delayed and not available in India, so lost answers are resolved by sending the same request again. https://docs.stripe.com/search |
| Refund lookup by reference | Lists the payment's refunds. That a new refund is listed at once is **[Unverified: not documented]** |
| Already detached card | Stripe documents no error code for it, so the adapter reads the PaymentMethod to decide **[Unverified: the exact answer needs an account]** |
| Webhook signature | HMAC-SHA256 over `t + "." + body`, any `v1` may match, 300 seconds tolerance. https://docs.stripe.com/webhooks |
| Dispute evidence | Final once submitted. One file per type, 4.5 MB together; files go to `files.stripe.com`. Accepting closes the dispute as lost. https://docs.stripe.com/api/disputes and https://docs.stripe.com/disputes/responding |
| Rate limits | 100 requests a second live, 25 in a sandbox, 25 per endpoint. https://docs.stripe.com/rate-limits |

## Known limits

- After a declined card, Stripe lets the customer try again on the same page. PayMesh reports the
  decline as a failed attempt and corrects it if a later try succeeds.
- A saved answer of 500 cannot be resolved by sending the request again. The payment stays
  `unknown` until a webhook arrives.
- Checkout pages live for 24 hours at Stripe, also when the PayMesh payment expires earlier.

## Tests

`go test ./adapters/stripe/...` and `go test -fuzz FuzzParseWebhook`.
