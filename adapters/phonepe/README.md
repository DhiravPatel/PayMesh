# PhonePe adapter (`phonepe`)

Maturity: **experimental**. The adapter follows PhonePe's official documentation and SDK sources,
read on 2026-12-08. It has never run against a PhonePe account, so test it with your own UAT
account before you go live.

It uses **Standard Checkout v2**: PayMesh creates an order and sends the customer to PhonePe's
page. The old PG v1 API (merchant ID, salt key, salt index) no longer works: PhonePe says it "has
been deprecated and is no longer supported"
([troubleshooting](https://developer.phonepe.com/payment-gateway/website-integration/standard-checkout/api-integration/troubleshooting)).

## Set up

1. In the PhonePe Business dashboard, open Developer Settings and copy the **Client ID**,
   **Client version** and **Client secret**.
2. In Developer Settings > Webhook, add the PayMesh webhook URL of the connection (HTTPS, no port,
   no IP address). Choose the authentication type **SHA** and a username and password. Enter the
   same two values in PayMesh. For UAT, PhonePe's integration team sets the webhook up.
3. Choose these events: `checkout.order.completed`, `checkout.order.failed`, `pg.refund.completed`,
   `pg.refund.failed`. For mandates also the `subscription.*` events below.
4. Register the website the customer pays from. It must be the domain of your PayMesh checkout page
   or, if you redirect customers from your own site, that site. PhonePe allows **one** website per
   merchant ID.
5. The page that sends the customer to PhonePe must send a referrer. With
   `Referrer-Policy: no-referrer` PhonePe blocks live payments (`INTERNAL_SECURITY_BLOCK_1`).

Coming from adapter 0.1.0: enter the new credentials. Payments and refunds made through v1 can no
longer be looked up or refunded by PayMesh; finish them in PhonePe's dashboard.

## Capabilities

| | |
|---|---|
| Methods | UPI (apps and QR), card, net banking, PhonePe wallet, EMI on a credit card |
| Currency | INR, from Rs. 1 |
| Refunds | partial and multiple, from Rs. 1, within 90 days |
| Status check | by PayMesh reference |
| Webhooks | yes, confirmed with PhonePe before use |
| Manual capture, void, cancel | no (Standard Checkout has no such call) |
| [Mandates](../../docs/guides/recurring-payments.md) | UPI AutoPay, see below |
| Saved cards | no, see below |
| 3-D Secure request | no (PhonePe's page decides) |
| Settlements, disputes | no |

All methods open PhonePe's page with only the chosen method on it. UPI shows a QR code on computers
and apps on phones. UPI collect is not offered.

## What is sent

| PhonePe field | Value |
|---|---|
| `merchantOrderId`, `merchantRefundId` | PayMesh attempt or refund ID |
| `amount` | in paise |
| `expireAfter` | time until the payment expires, 5 minutes to 1 hour |
| `paymentFlow.merchantUrls.redirectUrl` | PayMesh return URL |
| `paymentFlow.paymentModeConfig` (V2) | the chosen method; for net banking also the bank, if PhonePe lists it |
| `prefillUserLoginDetails.phoneNumber` | the customer's number, if it is an Indian mobile number |

Not sent, because PhonePe has no field for it: name, e-mail, addresses, statement text, EMI bank
and tenure, card installments.

## How it stays safe

- **Duplicates.** PhonePe answers a repeated order ID and an invalid request with the same
  `BAD_REQUEST`. After such an answer the adapter asks for the order. Only "no such order" counts
  as a rejection, so PayMesh never moves to another provider while an order may exist. Refunds work
  the same way.
- **Webhooks.** The `Authorization` header is `SHA256(username:password)`. It is the same on every
  delivery and does not protect the body. The adapter takes only the event and the PayMesh
  reference from the body and then reports what PhonePe's status API says.
- **Order state.** Only the order's own `state` counts: `COMPLETED` is paid, `FAILED` is failed,
  `PENDING` is open. A customer can try again on the same order.
- **Refund state.** `PENDING` and `CONFIRMED` are processing, `COMPLETED` is done, `FAILED` is
  failed. Wait for one refund to finish before you start another one for the same payment.
- **Access tokens** are kept in memory only and renewed after half their life.

## Mandates

PhonePe must enable AutoPay for your account. Extra webhook events: `subscription.paused`,
`subscription.unpaused`, `subscription.revoked`, `subscription.cancelled`, `subscription.notification.failed`,
`subscription.redemption.order.completed`, `subscription.redemption.order.failed`.

- The customer approves on PhonePe's page within an hour, with a penny drop of Rs. 2 that PhonePe
  sends back. The subscription is `ON_DEMAND` and `VARIABLE`, up to Rs. 15,000.
- A debit is one order with `autoDebit` and PhonePe's own retries (`STANDARD`). It cannot be cancelled.
- The test environment needs PhonePe's simulator app with a "Subscription V2" template.

## Saved cards

Not supported, for two reasons:

- On Standard Checkout, PhonePe saves the card itself, the customer enters the CVV on every
  payment, and the merchant gets no token
  ([FAQ](https://developer.phonepe.com/payment-gateway/general-faqs)).
- The recurring card API needs the encrypted card number (or token) and CVV from the merchant's
  server, a mandate and a notice before each debit
  ([subscription setup](https://developer.phonepe.com/payment-gateway/cards-recurring/subscription-setup)).
  PayMesh never touches card numbers.

## Checked sources

Below `https://developer.phonepe.com/payment-gateway/website-integration/standard-checkout/api-integration/`:
`api-reference/authorization`, `create-payment/initiate-payment`, `create-payment/configure-payment-modes`,
`create-payment/supported-values`, `order-status`, `refund`, `webhook`; also `error-codes/common-errors`,
`uat-testing-go-live/uat-checklist`, the AutoPay pages below `autopay/standard-checkout/` and the sources of PhonePe's Java (2.2.2), Node (2.0.6) and Python
(3.0.1) SDKs.

**[Unverified]**, only a PhonePe account can tell:

- the answer for an unknown refund (until then such a refund stays open instead of failing);
- the HTTP status of `INVALID_MERCHANT_ORDER_ID` (any non-5xx status is accepted, except 401, 403 and 429);
- how long a new order takes to show up in the status API (60 seconds assumed), and rate limits;
- mandates: the characters allowed in `merchantSubscriptionId` (PayMesh sends `mdt_...`), whether the set-up needs
  `productType` (only PhonePe's code samples send it), the answer for an unknown subscription, and what
  happens to a notified debit when the mandate is cancelled;
- the algorithm of the **HMAC** webhook type. It is not documented, so it is not supported.
