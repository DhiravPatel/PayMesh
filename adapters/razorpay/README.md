# Razorpay adapter (`razorpay`)

Maturity: **experimental**. The adapter was checked against Razorpay's official docs on 2026-12-19.
Its live tests and a card payment passed with a Razorpay test account on 2026-12-20. The test fixtures are synthetic (REQ-ADP-001/003).

**[Verified]** means read in an official source on 2026-12-08. **[Unverified]** means only a real
account can tell.

## How it works

1. PayMesh creates an order (`POST /v1/orders`) with `receipt` = the attempt ID and
   `unique_receipt: true`.
2. The customer pays in Razorpay Standard Checkout, opened with the options in
   `next_action.sdk_handoff.client_payload`. PayMesh's hosted checkout does this for you.
3. A webhook or a status inquiry gives the result.

With `upi_s2s=true`, UPI intent and collect payments are created server-to-server
(`POST /v1/payments/create/upi`). Razorpay needs the customer's e-mail, phone, IP address and browser
for that. An intent payment without them uses Checkout instead; a collect payment is refused.

## Capabilities

| Feature | Support |
|---|---|
| Methods | UPI (intent, QR; collect with `upi_s2s` and `upi_collect`), card, netbanking, wallet, EMI (card, cardless), pay later |
| Currency, country | INR, India. Smallest payment INR 1.00 |
| Capture | Automatic or manual (full amount, within 3 days) |
| Cancel a pending payment | No: Razorpay orders cannot be cancelled |
| Void | No: Razorpay sends uncaptured money back after 3 days |
| Refunds | Partial, several, instant (`optimum`); within six months |
| Disputes | Yes: webhooks, list, contest (at least one file, text up to 1000 characters), accept |
| Reports | Settlements and transactions |
| [Mandates](../../docs/guides/recurring-payments.md) | UPI AutoPay and card, see below |
| Saved cards | No, see below |
| [Transfers](../../docs/guides/transfers.md) | Route: to linked accounts, INR, with holds and reversals, see below |
| [Virtual accounts](../../docs/guides/virtual-accounts.md) | Bank account and UPI ID receivers, INR, once Razorpay turns Smart Collect on for the account, see below |
| [UPI QR codes](../../docs/guides/qr-codes.md) | Single and multiple use, INR, once Razorpay turns them on for the account, see below |
| Request 3-D Secure | No: Checkout always runs it by itself |
| Idempotency | Payment: strong (`unique_receipt`), weak with `upi_s2s`. Refund and capture: weak |

## What is sent

| Field | Content |
|---|---|
| Order | `amount` in paise, `currency`, `receipt`, `notes` (PayMesh reference, allowed metadata), `payment.capture` with a 3-day window |
| Checkout options | `key` (public key ID), `order_id`, `amount`, `currency`, `name` (setting `checkout_name`), `description`, `timeout`, `notes`, `retry` off, `config.display` |
| `config.display` | Only the chosen method. A chosen bank, wallet or EMI bank comes first, the rest of the method after it |
| S2S UPI only | E-mail, phone, IP address, browser, referer, UPI ID (collect), expiry |
| Refund | `amount`, `speed`, `receipt`, `notes`, header `X-Refund-Idempotency` |

Not sent: customer data to Checkout (it asks for the phone number itself, and `next_action` must
hold no personal data), addresses (Razorpay documents them only for import orders), statement text
(no field), EMI tenure (no Checkout option; the customer picks it).

## What you must set up

1. Create API keys and a webhook secret in the Razorpay Dashboard.
2. Set `checkout_name` to your business name.
3. Add the PayMesh webhook URL with these events:
   - `payment.authorized`, `payment.captured`, `payment.failed`, `order.paid`
   - `refund.created`, `refund.processed`, `refund.failed`, `refund.speed_changed`
   - `payment.dispute.created`, `payment.dispute.under_review`, `payment.dispute.action_required`,
     `payment.dispute.won`, `payment.dispute.lost`, `payment.dispute.closed`
   - mandates: `token.confirmed`, `token.rejected`, `token.paused`, `token.cancelled`
4. For `upi_s2s`, ask Razorpay support to enable S2S UPI. UPI collect ended on 28 February 2026 for
   most merchants.
5. For mandates, ask Razorpay support to enable recurring payments and `save_vpa`.

Good to know:

- Razorpay retries a webhook for 24 hours and then switches it off. Check the dashboard after a long
  outage.
- Accounts on Direct Settlement, and bank transfers, are always captured automatically.
- In-app browsers (WebViews) need Razorpay's `callback_url`, which PayMesh does not offer yet.
- If you use your own page: pass `client_payload` to `new Razorpay(...)` unchanged. The key ID is in
  `key`; before version 0.2.0 it was in `key_id`.

## Status mapping

| Razorpay | PayMesh |
|---|---|
| Payment `created`, order `created` | `requires_action` |
| Order `attempted` without a visible payment | `processing` |
| Payment `authorized` | `authorized` with manual capture, `processing` with automatic capture |
| Payment `captured`, or `refunded` after a capture | `succeeded` |
| Payment `refunded` but never captured | `cancelled` (the authorization ran out) |
| Payment `failed` | `failed` |
| Refund `pending` / `processed` / `failed` | `processing` / `succeeded` / `failed` |

- The first captured payment is the order's; further captured ones are reported as duplicates and
  can be refunded one by one. An authorized payment wins over a later failed one.
- Failure codes follow Razorpay's [error list](https://razorpay.com/docs/errors/payments/list).
  Unknown ones become `unknown`.
- "Duplicate request", "already processed", "in progress", HTTP 409 and server errors sent with
  HTTP 400 do not count as a refusal: PayMesh asks for the status before it does anything else.

## Webhooks

`X-Razorpay-Signature` = hex HMAC-SHA256(raw body, webhook secret). There is no timestamp header, so
there is no replay window; a repeated body is processed once. `x-razorpay-event-id` is not signed and
only recorded. A refund of a payment that was never captured is not recorded as a refund.

## UPI QR codes

The QR Codes API (`/v1/payments/qr_codes`, `type: upi_qr`). Razorpay turns it on for an account on request; until
then creating a code fails with Razorpay's `BAD_REQUEST_ERROR`, and the code is `failed`.

| PayMesh | Razorpay |
|---|---|
| `usage`, `amount` | `usage`, `fixed_amount`, `payment_amount` (paise) |
| `name` | `name`, cut to 40 characters |
| `description` | `description` |
| PayMesh's code id | `notes.paymesh_qr_code_id`: after a lost answer the code is found in the codes made from 5 minutes before to 10 minutes after the request (`GET /v1/payments/qr_codes?from=&to=`) |
| `expires_at` of a single-use code | `close_by`. PayMesh allows 15 minutes to 2 hours (see below) |
| `expires_at` of a multiple-use code | not sent (Razorpay refuses `close_by` for them): PayMesh closes the code |
| Payments | webhook `qr_code.credited` (payment and code), and `GET /v1/payments/qr_codes/{id}/payments` |
| Closed | `qr_code.closed` (only sent when closed on request), `close_reason` `on_demand` or `paid`; a code past its `close_by` counts as expired |

Subscribe the connection's webhook to `qr_code.credited` and `qr_code.closed`. Payments are refunded like any other
(`POST /v1/payments/{id}/refund`).

## Transfers

Route (`/v1/payments/{id}/transfers`, `/v1/transfers`). Recipients are linked accounts (`acc_...`) the merchant opened
and verified at Razorpay.

| PayMesh | Razorpay |
|---|---|
| Transfers of a payment | `POST /v1/payments/{id}/transfers` with `account`, `amount`, `currency`, `on_hold`, `on_hold_until` and `notes.paymesh_transfer_id`; only captured payments |
| After a lost answer | `GET /v1/payments/{id}/transfers`, matched by the notes; never asked again |
| Status | `created` and `pending` are `pending`; `processed`, `failed`, `reversed`, `partially_reversed` as is; `settlement_status` passed on |
| Reversal | `POST /v1/transfers/{id}/reversals` with `amount` (at least ₹1) and `notes.paymesh_reversal_id`; a reversal exists once its id is returned (no event) |
| Hold, release | `PATCH /v1/transfers/{id}` with `on_hold`, `on_hold_until` |
| Events | `transfer.processed`, `transfer.failed` |

Subscribe the connection's webhook to `transfer.processed` and `transfer.failed`.

Debits of mandates (recurring payments) are transferred like any captured payment (`TransferCaps.MandateDebits`). The
[Route documentation](https://razorpay.com/docs/payments/route/) names no exception for them, but does not confirm it
either; not tried against a Razorpay account.

## Virtual accounts

Smart Collect, which Razorpay now calls Customer Identifiers (`/v1/virtual_accounts`). Razorpay turns it on for an
account on request; until then opening an account fails with Razorpay's error, and the account is `failed`.

| PayMesh | Razorpay |
|---|---|
| `receivers` | `receivers.types` (`bank_account`, `vpa`) |
| `description` (else `name`) | `description` |
| PayMesh's account id | `notes.paymesh_virtual_account_id`, searched for after a lost answer like QR codes |
| `expires_at` | `close_by`, at least 15 minutes ahead |
| Credits | webhook `virtual_account.credited` (payment with `bank_transfer` or `upi_transfer`), and `GET /v1/virtual_accounts/{id}/payments`, each bank transfer completed by `GET /v1/payments/{id}/bank_transfer` |
| Mode, UTR, payer | `bank_transfer.mode`, `.bank_reference`, `.payer_bank_account` (last 4 digits and IFSC only); UPI: `upi_transfer.rrn`, `.payer_vpa` (masked) |
| Closed | `virtual_account.closed`; an account unused for 90 days closes without an event and is seen when PayMesh reads it |

Subscribe the connection's webhook to `virtual_account.credited` and `virtual_account.closed`.

## Why saved cards are not offered

- Cards saved in Standard Checkout belong to the customer's Razorpay login and open with an OTP.
- Charging a saved token from the server needs `POST /v1/payments/create/json`. Razorpay enables
  server-to-server cards only for PCI DSS certified merchants, and the customer must still pass an
  OTP or 3-D Secure page.
- Charges without the customer need an RBI mandate, see below.

PayMesh stays out of PCI scope, so `SaveMethod` is not declared. Sources:
[S2S integration](https://razorpay.com/docs/payments/payment-gateway/s2s-integration),
[saved cards](https://razorpay.com/docs/payments/payment-methods/cards/features/saved-cards),
[TokenHQ](https://razorpay.com/docs/payments/payment-methods/cards/token-hq/razorpay-requestor/apis).

## Mandates

| Step | What happens |
|---|---|
| Create | A Razorpay customer (name, e-mail, phone) and an order of INR 1 with the terms |
| Approve | Razorpay Checkout with `recurring`. You keep the INR 1. The order expires after 24 hours |
| Debit | An order and `POST /v1/payments/create/recurring`. Razorpay tells the customer and debits about a day later. Never resent, because it has no idempotency key |
| Revoke | UPI: cancelled, confirmed later by webhook. Card: the token is deleted |

Debits above `mandate_debit_limit` (rupees) are refused, because they need an OTP. Without `save_vpa`
Razorpay hides UPI tokens: a paid approval then counts as active after 30 minutes.

## Still [Unverified]

- Transfers: whether the provider's fee counts against the captured amount ("payment amount + fee" in one guide);
  whether transfers to a linked account not yet activated are refused; that one create call is all or nothing; how a
  failed transfer's `error` looks (an object in the samples, "string" in the field list). No transfer has been made
  against a Razorpay account.

- Virtual accounts: what closing a closed account answers; the order of `/payments` (PayMesh sorts them); that
  `bank_transfer` credits are captured at once (the samples show it); whether refunds of bank transfers need the payer's
  details (PayMesh uses the normal refund call); that `payment.captured` is not sent too. No account has been opened
  against a Razorpay account.

- QR codes: the limits of `close_by` (the docs say both "2 minutes" and "15 minutes" ahead, and both "2 hours" and
  "45 days" at most; PayMesh uses 15 minutes to 2 hours); whether a multiple-use code may have a fixed amount (not
  ruled out, so allowed); what closing a closed code answers (PayMesh then reads the code); that QR payments are
  captured at once (the samples show `captured: true`). No QR code has been made against a Razorpay account.

- The time zone of `day` in the settlement recon API (India time assumed).
- Rate limits per endpoint (not published), and how soon a new order is visible to an inquiry (60
  seconds assumed).
- What a repeated `X-Refund-Idempotency` key returns, so refunds stay "weak".
- The payment amount when the customer pays the Razorpay fee. A status inquiry limits the captured
  amount to the order amount; a payment webhook does not carry the order amount.
- Automatic refunds of second payments also appear in `GET /v1/refunds` and can show up as unmatched
  in reconciliation.

## Sources

Below `https://razorpay.com/docs/`: `payments/payment-gateway/web-integration/standard/integration-steps`
and `.../configure-payment-methods`, `payments/payments/capture-settings/api`,
`payments/payment-gateway/s2s-integration`, `api/orders`, `api/refunds/create-normal`,
`payments/refunds/auto-refunds`, `webhooks/payments`, `webhooks/orders`, `webhooks/refunds`,
`webhooks/disputes`, `api/disputes`, `api/documents`, `webhooks/validate-test`, `webhooks/best-practices`, `api/settlements`,
`errors/payments/list`, `announcements/upi-collect-migration/s2s-integration`, `api/qr-codes` (create, fetch-with-id,
fetch-all, close, fetch-payments), `webhooks/qr-codes`, `payments/qr-codes/how-it-works` (read 2026-12-14), `api/payments/smart-collect` (create-cust-id-bank-account,
fetch-with-id, fetch-all, close, fetch-payments-cust-id, fetch-payments-bank-transfer), `webhooks/smart-collect`,
`payments/smart-collect` (read 2026-12-16), `api/payments/route` (create-transfers-payments, create-transfers-orders,
fetch-a-transfer, fetch-transfers-payment, reverse-a-transfer, fetch-reversals, refund-payments-and-reverse-transfer,
modify-settlement-hold, create-linked-account), `webhooks/route`, `payments/route/integration-guide` (read 2026-12-16).
