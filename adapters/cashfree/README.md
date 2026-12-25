# Cashfree Payments adapter (`cashfree`)

Maturity: **experimental**. The adapter was checked against Cashfree's official docs, OpenAPI files
and server SDK on 2026-12-19. No Cashfree account was used, so all test fixtures are synthetic
(REQ-ADP-001/003).

**[Verified]** means read in an official source on 2026-12-08. **[Unverified]** means only a real
account can tell.

## How it works

1. PayMesh creates an order (`POST /pg/orders`) with `order_id` = the attempt ID.
2. The customer pays in Cashfree's checkout, opened by the Cashfree JS SDK with the
   `payment_session_id`. Cashfree has no plain checkout URL; `hosted_checkout_url` lets you name a
   Cashfree-hosted page for it. It must be on Cashfree's hosts for the environment
   (`sandbox.cashfree.com` or `payments-test.cashfree.com` in test, `api.cashfree.com` or
   `payments.cashfree.com` in live); any other URL is refused, and one stored earlier is ignored.
3. A webhook or a status inquiry (`GET` order and its payments) gives the result.

API version: header `x-api-version: 2023-08-01` (setting `api_version`). The newest is 2026-01-01.
Webhooks of versions 2023-08-01, 2025-01-01 and 2026-01-01 are understood.

## Capabilities

| Feature | Support |
|---|---|
| Methods | UPI (intent, QR; collect with `upi_collect`), card, netbanking, wallet, EMI (card, cardless), pay later |
| Currency, country | INR, India. Smallest payment INR 1.00 |
| Capture | Automatic only. Pre-authorisation is not supported, see below |
| Cancel a pending payment | Yes, by terminating the order |
| Refunds | Partial, several, instant; within six months |
| Disputes | Yes: webhooks, evidence (at least one file, each with a type), accept. No list |
| [Mandates](../../docs/guides/recurring-payments.md) | UPI AutoPay and card, see below |
| Saved cards | No, see below |
| Payouts | Yes, with their payments, refunds and fees, see below |
| Request 3-D Secure | No: the checkout always runs it by itself |
| Idempotency | Payment and refund: strong (`x-idempotency-key`, and `order_id`/`refund_id` are unique). Cancel: weak |

## What is sent

| Field | Content |
|---|---|
| `order_id`, `order_amount`, `order_currency` | Attempt ID, amount in rupees with two decimals |
| `customer_details` | `customer_id` (letters and digits of the PayMesh customer ID, or a hash), phone (required), e-mail and name |
| `order_meta` | `return_url`, `notify_url`, `payment_methods` (only the chosen method; for EMI the chosen kind) |
| `order_expiry_time` | Expiry of the payment. If Cashfree refuses it, the order is made with 20 minutes more |
| `order_note`, `order_tags` | Description; attempt ID |
| Refund | `refund_id`, `refund_amount`, `refund_speed`, `refund_note` |

Optional values that Cashfree would reject (a name under 3 characters, a bad e-mail address, a URL
over 250 characters) are left out, so they cannot lose a sale.

Not sent, because the order API has no field for it: addresses, statement text, EMI bank and
tenure. The customer picks the bank and tenure in the checkout. Card payments allow the options
`cc` and `dc`; prepaid (`ppc`) and corporate (`ccc`) cards are separate Cashfree options and are not
requested.

## What you must set up

1. Copy the App ID and secret key from **Payment Gateway > Developers > API Keys**. The secret key
   also signs the webhooks.
2. Whitelist the domain that opens the checkout (**Developers > Whitelisting**). Cashfree blocks
   every other domain in live mode.
3. Add the PayMesh webhook URL under **Developers > Webhooks** for these events: Success Payment,
   Failed Payment, User Dropped Payment, Refund, and the Dispute events. For mandates, also the
   Subscription events.
4. Collect the customer's phone number. Cashfree needs one for every order. With
   `default_customer_phone` all customers without a number share it, and Cashfree ties saved cards
   to the phone number.
5. Do not switch on pre-authorisation for the account. If you do, a blocked card payment stays
   `processing` until you capture or void it at Cashfree. Payment webhooks have no field for this;
   PayMesh goes by the text `PRE_AUTH` in their message [Unverified].

## Status mapping

| Cashfree | PayMesh |
|---|---|
| Order `ACTIVE` without payments | `requires_action` |
| Payment `SUCCESS`, or order `PAID` | `succeeded` |
| Payment `PENDING`, `FLAGGED` (under review), order `TERMINATION_REQUESTED` | `processing` |
| Payment `FAILED`, `USER_DROPPED`, `CANCELLED` (confirmed too late, money sent back) | `failed` |
| Order `EXPIRED` | `expired`, but `processing` while a payment is still running (up to the account's transaction time limit, at most 24 hours) |
| Order `TERMINATED`, payment `VOID` | `cancelled` |
| Refund `SUCCESS` / `PENDING`, `PENDING_APPROVAL`, `ONHOLD` / `CANCELLED`, `REJECTED` | `succeeded` / `processing` / `failed` |

- A customer can try again on the same order after a failure. PayMesh then records a late success.
- The captured amount is never more than the order. A service fee that Cashfree adds for the
  customer is not part of the payment. With a Cashfree offer the customer pays less, and that lower
  amount is recorded.
- Failure codes follow Cashfree's
  [payment error list](https://gocashassets.s3.ap-south-1.amazonaws.com/repostmancollection/Error+List.xlsx).
  Unknown ones become `unknown`.

## Webhooks

- Signature: `x-webhook-signature` = Base64(HMAC-SHA256(`x-webhook-timestamp` + raw body, secret
  key)), without a separator [Verified: official Node SDK and docs samples].
- Accepted for 24 hours: Cashfree retries after 2, 10 and 30 minutes by default, and up to 10 times
  with your own policy. A repeated body is processed once.
- Handled: `PAYMENT_SUCCESS_WEBHOOK`, `PAYMENT_FAILED_WEBHOOK`, `PAYMENT_USER_DROPPED_WEBHOOK`,
  `REFUND_STATUS_WEBHOOK`, `DISPUTE_CREATED`, `DISPUTE_UPDATED`, `DISPUTE_CLOSED`.
- `AUTO_REFUND_STATUS_WEBHOOK` is ignored. Cashfree documents it for payments that did not pay the
  order, such as a second payment.
- Refund webhooks do not cover every status, so PayMesh also polls.

## Payouts

PayMesh reads `POST /pg/settlements`, `/pg/settlement/recon` and `/pg/recon`, always with
`x-api-version: 2026-01-01`. Payments that did not succeed are left out, because their order can
still be paid. Cashfree's sandbox returns no transactions for a payout, so only a live account can
prove this part.

## Why saved cards are not offered

Cashfree's checkout saves cards by phone number, shows them after an OTP, and gives the merchant no
token. To charge a saved card (`instrument_id`), PayMesh would have to call the Order Pay API with
server-to-server cards enabled. Cashfree asks for a PCI DSS certificate for that, and the customer
must still enter an OTP. PayMesh stays out of PCI scope, so `SaveMethod` is not declared. Sources:
[token vault](https://www.cashfree.com/docs/payments/features/token-vault),
[Order Pay](https://www.cashfree.com/docs/api-reference/payments/latest/payments/order-pay).


## Transfers (Easy Split)

| PayMesh | Cashfree |
|---|---|
| Recipient's `provider_account_id` | `vendor_id` of a vendor added and verified at Cashfree (status ACTIVE) |
| Transfers of a payment | `POST /easy-split/orders/{order_id}/split` with `split[]` (`vendor_id`, `amount` in rupees, `tags.paymesh_transfer_id`), `disable_split: false`; `x-idempotency-key` from PayMesh's transfer ids |
| Transfer id | Cashfree has none per split: `split:<order_id>:<vendor_id>:<PayMesh id>` |
| Status | `processed` once Cashfree accepts the split; `settlement_status` `settled` when the order's split details show a `settlement_id` for the vendor (`GET /easy-split/orders/{order_id}`) |
| Lost answer | asked again with the same idempotency key (TransferCaps.Idempotent) for 30 minutes; a refusal then does not fail the transfer; after that PayMesh only looks, and after a day marks it `provider_unconfirmed` |
| Reversal | `POST /easy-split/vendors/{vendor_id}/transfer` with `transfer_from: VENDOR`, `transfer_type: ADJUSTMENT` (at least ₹10, from the vendor's unsettled balance) |
| Hold | not offered: settlement delays are configured in Cashfree's dashboard |

Easy Split is enabled per account by Cashfree (and only payments made after it was enabled can be split), at most 5
vendors per payment, from about 2 minutes after the payment (PayMesh waits 3) until the split window ends (default 1
to 2 days). `VENDOR_SETTLEMENT_*` events are per vendor settlement, not per split, and are not used.

Mandate debits are not split (`TransferCaps.MandateDebits` is not declared): a split names a Cashfree order, and the
subscription payments PayMesh creates have none. Cashfree splits those by a
[static split configuration](https://www.cashfree.com/docs/api-reference/payments/latest/split/configuration/static-split.md)
of the account, which PayMesh does not manage.

Unverified: that the idempotency key returns the original split (the header is documented for Easy Split, the replay
behaviour only in general terms); that an ADJUSTMENT from the vendor returns the money to the merchant; the shape of
`settlement_id` (number or string). No split has been made against a Cashfree account.

## Mandates

Cashfree Subscriptions, always with `x-api-version: 2026-01-01`.

| Step | What happens |
|---|---|
| Create | A subscription with an `ON_DEMAND` plan, whatever the `frequency`. Without `end_at` it lasts 10 years |
| Approve | Cashfree's subscription checkout, with INR 1 that Cashfree sends back |
| Debit | A `CHARGE` for the next day (the day after from 20:55 India time), or for `debit_at` up to 13 days ahead. Cashfree tells the customer the day before. A charge that has not started can be cancelled |
| Refund | UPI debits: normal speed only |
| Revoke | `CANCEL` |

## Still [Unverified]

- Mandates: that `cf_txn_id` is the payment ID in payout reports.
- Payouts: what the dates of a request compare with, the unit of amounts (rupees assumed), and how the
  last page is marked.
- The shortest and longest `order_expiry_time` the API takes (the dashboard says 5 minutes to 30 days).
- How long an idempotency key is kept.
- Whether a retried webhook gets a new timestamp, and how soon a new order is visible to an inquiry
  (60 seconds assumed).
- Whether `refund_id` may contain `_` in every case. The docs say "alphanumeric", but their own
  example is `refund_00912`.
- What Cashfree does when `payment_methods` names a method the account does not have.

## Sources

Below `https://www.cashfree.com/docs/`: `api-reference/payments/previous/v2023-08-01/orders/create`,
`api-reference/payments/latest/orders/terminate-order`,
`api-reference/payments/latest/payments/get-payments-for-an-order`,
`api-reference/payments/latest/payments/webhooks`, `api-reference/payments/latest/refunds/create-refund`,
`api-reference/payments/latest/refunds/webhooks`, `api-reference/payments/latest/disputes/dispute-webhooks`
(and the pages to read, contest and accept a dispute),
`api-reference/payments/latest/settlement-reconciliation/get-all-settlements`,
`api-reference/payments/latest/settlement-reconciliation/settlement-reconciliation`,
`api-reference/payments/latest/pg-reconciliation/pg-reconciliation`,
`api-reference/payments/errors`, `api-reference/payments/rate-limits`,
`payments/online/resources/payment-lifecycle`, `payments/online/webhooks/signature-verification`,
`payments/online/go-live/whitelist`, `payments/features/pre-authorisation`.
