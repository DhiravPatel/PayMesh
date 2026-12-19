# PayU India adapter (`payu`)

Maturity: **experimental**. The adapter follows PayU's official documentation and SDK sources, read
on 2026-12-19. It has never run against a PayU account, so test it with your own test account
before you go live.

It uses **PayU Hosted Checkout**: the customer's browser posts a signed form to PayU's page.

## Set up

1. Enter the **Merchant key** and **Merchant salt** (v1, 32 characters; not v2) from the PayU dashboard.
2. Ask PayU to whitelist the domain of your PayMesh checkout page. Otherwise PayU refuses the
   payment (`E347`).
3. In the dashboard, open Developers > Webhooks and add the PayMesh webhook URL of the connection:
   type **Payments**, events **Successful** and **Failed**. Refund and dispute webhooks carry no
   hash, so PayMesh rejects them; refunds are followed by status checks.
4. PayU needs an e-mail (at most 50 characters) and a phone number for every payment. Collect both,
   or set `default_email` and `default_phone`. Without them the payment is refused before anything
   is sent.

Settings: `preflight_verify` (default `true`: ask PayU for the transaction before a form is issued),
`default_email`, `default_phone`, `default_firstname`, `default_productinfo`, and `upi_collect`
(default `false`; NPCI ended UPI collect on 28 February 2026 except for a
[few categories](https://docs.payu.in/docs/upi-collect-disablement-information)).

Testing: PayU's test server completes refunds of INR 100 to 200, fails smaller ones and leaves larger ones in
progress. If a firewall protects PayMesh, let PayU's webhooks in: from 180.179.174.1, 3.6.73.183 and 3.6.83.44
in test; from 3.7.89.1 to 3.7.89.3, 52.140.8.88, 52.140.8.89 and 52.140.8.64 in production.

## Capabilities

| | |
|---|---|
| Methods | UPI, card, net banking, wallet, EMI (card and cardless) |
| Currency | INR |
| Refunds | partial and multiple; the time limit depends on the bank |
| Status check | by PayMesh reference |
| Webhooks | payments only, checked with PayU's reverse hash |
| Manual capture, void, cancel | no (an authorised payment is shown as processing) |
| Saved cards, mandates | no, see below |
| 3-D Secure request | no (PayU's page decides) |
| Payouts | yes, with their transactions (`GET /settlement/range`, 3 days per request) |
| Disputes | no |

## What is sent

| PayU field | Value | In the hash |
|---|---|---|
| `txnid` | PayMesh attempt ID, packed into 23 characters (PayU allows 25) | yes |
| `udf1` | full PayMesh attempt ID | yes |
| `amount`, `productinfo` | rupees with two decimals; payment description | yes |
| `firstname`, `email` | customer | yes |
| `phone`, `lastname` | customer; Indian numbers as 10 digits | no |
| `address1`, `address2`, `city`, `state`, `zipcode`, `country` | billing address, each only if known; country only for India | no |
| `surl`, `furl` | PayMesh return URL | no |
| `enforce_paymethod` | the chosen method | no |

`|` and control characters are removed from customer text, so it cannot shift the hash.

**EMI.** With a bank and/or tenure, the page shows only the matching plans from
[PayU's EMI tables](https://docs.payu.in/docs/emi-codes) that the amount qualifies for (`emi.go`).
If none matches, it shows all EMI plans. Cardless EMI needs the billing postal code.

Not sent, because PayU has no documented field for it on this page: shipping address, statement
text, expiry time. `card.installments` is not sent either; use the `emi` method.

## How it stays safe

- **Webhooks and browser returns** are accepted only with a valid reverse hash, with or without
  `additionalCharges` and `splitInfo`, under either salt. PayU does not sign its payment ID, bank
  reference or error code, so PayMesh reads IDs only from `verify_payment`.
- **Amounts** come from `transaction_amount`. `amt` can be lower when an offer applies.
- **Refunds.** Only answers that PayU documents as a refusal count as "not refunded". After any
  other answer the refund stays open and `check_action_status` decides. A refund is "not found"
  only when PayU returns its list without it, or says that there is none.

## Saved cards

Not supported, for two reasons:

- With Hosted Checkout, PayU keeps the card, the customer enters the CVV on PayU's page, and no
  token for the merchant is documented
  ([which model](https://docs.payu.in/docs/which-model-you-should-choose),
  [Model 1](https://docs.payu.in/docs/payu-hosted-checkout-integration-with-vault-model-1)).
- Paying with a `store_card_token` is documented only for the Merchant Hosted and server-to-server
  flows, where the merchant's page handles card data
  ([reference](https://docs.payu.in/reference/process-transaction-with-a-saved-card)).

PayU's [recurring API](https://docs.payu.in/reference/recurring_payment_api) is a mandate: it needs
a registration payment and a notice before each debit. It is not a saved card.

Mandates are not supported because the documentation (read 2026-12-08) leaves open what decides about
double charges: what a repeated `si_transaction` with the same `txnid` does, and which of its two
documented forms PayU applies. The notice period is given as 24, 25, 36, 37 and 48 hours. The signed
callback does not say whether the mandate exists (`payment_source` is outside the hash).

## Checked sources

On [docs.payu.in](https://docs.payu.in): `docs/hashing-request-and-response`,
`docs/prebuilt-checkout-page-integration`, `docs/payu-payment-page-customization`, `docs/emi-codes`,
`docs/create-a-new-webhook`, `reference/addl_info-payment-apis`,
`reference/verify_payment_api`, `reference/payment-state-explanations`,
`reference/refund_transaction_api`, `reference/check_action_status_api_with_payu_id`,
`reference/settlement-detail-range-api`,
`reference/issuer-decline-error-codes`, `reference/payu-errors-v2`,
`reference/error-codes-for-refund-initiation`; also the sources of PayU's Go, Node, PHP and Python SDKs.

**[Unverified]**, only a PayU account can tell:

- `surl` and `furl` are documented with 50 characters, but PayU's own samples are longer, as are
  PayMesh's URLs;
- payouts: whether the test server has any, the time zone (India time assumed), the sign of refunds
  and what `totalCount` counts;
- one table calls the method field `enforced_payment`; every sample uses `enforce_paymethod`;
- the plan code `EMI` (HDFC, 3 months) differs from the category `emi` only in upper case;
- how long a new transaction takes to show up in `verify_payment` (60 seconds assumed), and the rate
  limits of the live server.

Seen on PayU's test server on 2026-12-08, without an account: a wrong key answers `Invalid Hash.`,
and after a few calls it answers `429` until about 30 seconds without a call. Each payment makes one
`verify_payment` call first, so quick test payments can fail with `rate_limited`; set
`preflight_verify` to `false` on a test connection to avoid that.
