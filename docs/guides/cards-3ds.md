# Cards and 3-D Secure

In the Community Edition, card data never reaches PayMesh. Cards are collected by the provider's
hosted page, hosted fields or client SDK; PayMesh orchestrates the payment and receives only
tokens, masked details and results.

## Rules that apply to every card integration

- PayMesh rejects any request field that looks like a PAN (a Luhn-valid 13–19 digit string in any
  field, including `metadata`) with [`invalid_request`](../reference/errors/invalid_request.md) and
  logs the event without the value (REQ-PCI-001). Never send card numbers to PayMesh.
- Supported networks (Visa, Mastercard, RuPay, Amex, Diners, Discover, JCB) depend on each
  connection's declared capability.
- 3DS 2.x and India's AFA are performed by the provider. PayMesh relays the provider's challenge as
  `next_action.redirect` or `next_action.sdk_handoff`.
- checkout.js is still a script on your payment page. PCI DSS v4.0.1 payment-page script
  requirements (6.4.3, 11.6.1) apply to your page. **[Legal review / QSA review]**
- In India, RBI card-on-file tokenization rules forbid merchants and their technology providers
  from storing actual card data; PayMesh stores only provider or network token references.
  **[Legal review]**

## Integration patterns

| Pattern | `payment_method` | PAN reaches PayMesh? |
|---|---|---|
| Provider-hosted checkout or redirect (default) | `{"type":"card","card":{"provider_hosted":true}}` | No |
| Provider hosted fields / client SDK via `sdk_handoff` | `{"type":"card","card":{"provider_hosted":true}}`, `next_action.sdk_handoff` returned | No |
| Saved card (provider token) | `{"type":"card","card":{"token":"pmt_..."}}` | No |

## Hosted card payment

```http
POST /v1/payments
Idempotency-Key: 0c1b2a3d-...
{
  "amount": 499900,
  "currency": "INR",
  "order_id": "order_778",
  "payment_method": { "type": "card", "card": { "provider_hosted": true } },
  "return_url": "https://merchant.example/payment-result",
  "browser_info": { "ip": "203.0.113.7", "user_agent": "Mozilla/5.0 ...", "accept_header": "text/html", "language": "en-IN" }
}
```

Response: `status: requires_customer_action` with either

```json
"next_action": { "type": "redirect", "redirect": { "url": "https://...", "method": "GET" } }
```

(for POST redirects, `method: "POST"` plus `form_fields`), or

```json
"next_action": { "type": "sdk_handoff", "sdk_handoff": { "provider": "stripe", "client_payload": { "...": "..." }, "sdk_min_version": "..." } }
```

`client_payload` is opaque and contains only values the provider documents as safe for browsers.
checkout.js handles both: it redirects, or loads the provider's official script in its own iframe
or container. A customer who closes the provider's form or comes back from the bank's page can
continue or choose another method. Pass `browser_info` when you can; providers use it for 3DS and risk.

The customer returns to `return_url` through `/checkout/return/{attempt_id}/done`, which triggers a
status inquiry and then redirects with `payment_id` and a **non-authoritative** status hint. Fulfil
only after `payment.succeeded` or a `GET /v1/payments/{id}` from your server.

## Soft declines and 3DS

| `failure_code` | Meaning | What PayMesh does |
|---|---|---|
| [`authentication_required`](../reference/errors/authentication_required.md) | Soft decline: issuer wants 3DS | Re-attempts once on the **same** connection with 3DS requested. This is not a failover (see below). |
| [`authentication_failed`](../reference/errors/authentication_failed.md) | 3DS failed or abandoned | Payment fails; no failover |
| [`card_declined`](../reference/errors/card_declined.md), [`do_not_honor`](../reference/errors/do_not_honor.md), [`insufficient_funds`](../reference/errors/insufficient_funds.md), [`expired_card`](../reference/errors/expired_card.md), [`incorrect_cvc`](../reference/errors/incorrect_cvc.md) | Hard declines | Payment fails; another provider cannot fix the customer's card |

A decline is a payment result (`201`, `status: failed`) unless the tenant setting
`decline_as_error` is on, in which case a confirmed create returns `402`.

### The 3DS re-attempt after `authentication_required`

When a card attempt (card, or EMI on a card) is soft-declined with `authentication_required`,
PayMesh creates a second attempt on the **same connection** and asks the provider to authenticate
the cardholder with 3-D Secure (Stripe: `payment_method_options[card][request_three_d_secure]=any`;
Adyen: `authenticationData.attemptAuthentication=always`). The issuer then chooses a frictionless
flow or a challenge; a challenge reaches your customer as the usual `next_action`, so the payment
goes (back) to `requires_customer_action`:

```json
"attempts": [
  { "sequence": 1, "status": "failed", "failure_code": "authentication_required", "connection_id": "conn_A" },
  { "sequence": 2, "status": "requires_action", "connection_id": "conn_A",
    "three_ds_requested": true, "reattempt_reason": "authentication_required" }
]
```

- **Not a failover.** The re-attempt has `reattempt_reason` and no `failover_reason`; it does not
  count against the policy's `max_attempts`, emits no `payment.attempt_failed`, and is not counted
  as a failover in analytics. The events are the ones of a 3DS payment: `payment.created`,
  `payment.requires_action`, then the result.
- **Once per payment.** If the 3DS re-attempt fails, that failure goes through the normal
  [failover procedure](failover-behaviour.md): a hard decline or `authentication_failed` fails the
  payment; a failure that is failover-eligible (for example the provider was unreachable) can still
  fail over to another connection. A later soft decline is not re-attempted again.
- **Only where the connection can request 3DS.** The connection's adapter must declare the
  `three_ds` capability (adapter contract 2.1: it maps PayMesh's 3DS request to the provider's
  "request 3DS" parameter). Stripe, Adyen and the sandbox do. The India adapters (Razorpay,
  Cashfree, PayU, PhonePe) do not: 3DS/AFA runs on their hosted pages on its own and their APIs
  have no per-payment request for it, so there an `authentication_required` decline fails the
  payment as before.
- **Never for off-session payments.** Saved-card payments (`card.token`) and mandate executions are
  charged without the customer present, so PayMesh does not turn them into a 3DS challenge; the
  soft decline is their result. Ask the customer to pay on-session (hosted card, or checkout) if
  the issuer insists on authentication.
- **Time and state guards.** No re-attempt when less than 60 seconds remain before the payment
  expires, while a cancel is in progress, while another attempt's outcome is still unknown, or
  when the customer already saw a provider page for the failed attempt and there is no open
  checkout session to show the new challenge in (a server-to-server integration then re-initiates
  the payment, as for failover).
- **Crash safety.** The re-attempt and its operation are committed before the provider is called,
  exactly like any attempt; after a crash, recovery sends it once with its original idempotency
  key.

## Manual capture (authorize now, capture later)

```http
POST /v1/payments
{ "amount": 499900, "currency": "INR", "order_id": "order_779",
  "payment_method": { "type": "card", "card": { "provider_hosted": true } },
  "capture_method": "manual", "return_url": "https://merchant.example/r" }
```

- Allowed only for cards and wallets on connections declaring `ManualCapture`; UPI with
  `capture_method: manual` returns [`capability_not_supported`](../reference/errors/capability_not_supported.md).
- After authorization the payment is `authorized` (`payment.authorized` event) with
  `amount_capturable` set.
- Capture: `POST /v1/payments/{id}/capture` with optional `{"amount": 300000}`. Partial capture
  needs `capture.partial`; several partial captures need `capture.multiple`.
- Void: `POST /v1/payments/{id}/cancel` on an `authorized` payment voids the authorization
  (`payment.cancelled`).
- Authorization validity differs by network, provider and region. PayMesh does not assume a fixed
  number of days; adapters report `capture_before` when the provider returns it, and an expired
  authorization moves the payment to `expired`.
- Capture and void never fail over to another provider. If a capture call fails before the
  provider processed it, the worker retries on the same connection (same reference and
  idempotency key) up to 3 times over 10 minutes; `payment.capture_failed` is emitted if it still
  fails.
- Some providers (Adyen) confirm a capture later, by webhook. If it is refused, you get
  `payment.capture_failed`, the payment stays `authorized` and you can capture again.
- A provider can also take back a capture it had confirmed, even days later. You get
  `payment.capture_failed` and the payment shows `capture_failed: true`. Its status stays
  `succeeded`, but the money has not arrived: check the provider's dashboard before you ship. If
  the provider captures again, the field disappears and `payment.succeeded` is sent once more.

## Card routing

Policies can match on `card.network`, `card.issuer_country` and `card.type` when that metadata is
known from a token or provider BIN data. `card.bin` never matches real payments, because PayMesh
does not see card numbers. See
[routing rules](routing-rules.md). A saved card token that is not portable restricts routing to the
connection that issued it ([saved methods](saved-methods.md)).

## Testing

Sandbox amounts: `16` (3DS challenge page), `17` (`authentication_required` then success with
3DS), `18` (manual capture: authorized, capture succeeds), `19` (authorization expires after 7
simulated days), `01` (`card_declined`), `02` (`insufficient_funds`). See [sandbox.md](sandbox.md).
