# Accepting UPI

UPI is PayMesh's first-class method. PayMesh never connects to NPCI and never issues VPAs: it
orchestrates the UPI APIs of your providers (payment gateways/aggregators working with a sponsor
bank). Regulatory rules for UPI change often; every limit is configuration, not code.
**[Legal review]**

## Flows

| Flow | `payment_method` | `next_action.type` | Use |
|---|---|---|---|
| Intent | `{"type":"upi","upi":{"flow":"intent"}}` | `upi_intent` | Mobile web and apps (recommended default) |
| QR | `{"type":"upi","upi":{"flow":"qr"}}` | `upi_qr` | Desktop and POS |
| Collect | `{"type":"upi","upi":{"flow":"collect","vpa":"name@bank"}}` | `upi_collect_pending` | Only where the routed connection supports and enables `upi.collect` |
| AutoPay | `POST /v1/mandates` with `method.type = upi` | mandate `next_action` | Recurring debits |

The shorthand `"payment_method": "upi"` is also accepted.

### Intent (mobile)

```http
POST /v1/payments
Authorization: Bearer sk_test_...
Idempotency-Key: 7d3f1c2e-0b4c-4a7e-9a55-3c1d2e4f5a6b
Content-Type: application/json

{
  "amount": 250000,
  "currency": "INR",
  "order_id": "order_12345",
  "payment_method": { "type": "upi", "upi": { "flow": "intent" } },
  "customer": { "name": "Customer", "email": "customer@example.com" },
  "return_url": "https://merchant.example/payment-result"
}
```

The payment comes back `requires_customer_action` with:

```json
"next_action": {
  "type": "upi_intent",
  "upi_intent": {
    "intent_url": "upi://pay?pa=...&pn=...&am=2500.00&cu=INR&tr=...",
    "app_specific_urls": { "...": "..." }
  }
}
```

- The provider builds the intent URL; PayMesh never constructs it. The amount in the URL is a
  decimal rupee string (`2500.00`), while the API amount is always integer paise.
- `app_specific_urls` is present only when the provider returns app-specific deep links.
  checkout.js offers an app chooser on Android and a list of known app URL schemes on iOS (iOS
  cannot query installed apps without declared schemes).
- The simplest integration is to redirect the customer to `checkout_url`; the hosted page handles
  every `next_action` type.

### QR (desktop, POS)

`next_action.upi_qr` contains `qr_payload` (the `upi://pay?...` string), an optional
`qr_image_url`, and `expires_at`. Default QR expiry is 10 minutes. checkout.js renders the QR
client-side and shows a countdown. Static QR codes (merchant VPA without an amount) are out of
scope because they cannot be tied to one payment.

### Collect (restricted)

NPCI discontinued **person-to-person** collect requests from 1 October 2025. Merchant (P2M)
collect is subject to separate restrictions and may be limited by providers.
**[Unverified current P2M status] [Legal review]**

PayMesh therefore accepts `flow: "collect"` only when the routed connection declares the
`upi.collect` capability and lists `collect` in its enabled methods. Hosted and embedded checkout
offer it only when the account also sets `upi_collect_enabled` (off by default). Otherwise the
request fails with
[`capability_not_supported`](../reference/errors/capability_not_supported.md) or
[`routing_no_eligible_provider`](../reference/errors/routing_no_eligible_provider.md). Prefer
intent and QR.

## Embedded checkout

Create a checkout session on your server and hand its `client_secret` to the browser:

```http
POST /v1/checkout/sessions
{
  "amount": 250000,
  "currency": "INR",
  "order_id": "order_12345",
  "allowed_methods": ["upi", "card", "netbanking", "wallet"],
  "method_order": ["upi", "card", "netbanking", "wallet"],
  "return_url": "https://merchant.example/payment-result",
  "ui": { "mode": "embedded", "locale": "en-IN" },
  "expires_in": 1800
}
```

```html
<div id="paymesh-checkout"></div>
<script src="https://<your-paymesh-host>/checkout/v1/checkout.js"></script>
<script>
  PayMesh.checkout({
    publishableKey: "pk_test_...",
    clientSecret: "<checkout session client_secret>",
    container: "#paymesh-checkout",
    locale: "en-IN",
    onComplete: ({ paymentId, status }) => {
      // status is only a hint; confirm on your server via the API or a webhook
      window.location.href = `/order/confirm?payment=${paymentId}`;
    },
  });
</script>
```

For INR, checkout.js shows UPI first (intent on mobile, QR on desktop). It polls
`GET /v1/checkout/sessions/{id}/public` (never the provider) while the customer approves in
their app.

## Waiting for the result

While a UPI payment is `requires_customer_action`, PayMesh learns the result from the provider
webhook or, if none arrives, by polling the provider: every 5 s for the first 2 minutes, then every
15 s until expiry, within per-connection rate limits.

Your server should act on webhooks (`payment.succeeded`, `payment.failed`, `payment.expired`) and,
if needed, `GET /v1/payments/{id}`. `POST /v1/payments/{id}/sync` forces an immediate status inquiry
(at most once per payment per 10 s).

## Expiry, pending and late success

- Default expiry for UPI is 15 minutes (`expires_in` 60–86400 s overrides it).
- PayMesh never marks a UPI payment `failed` while the provider reports it pending.
- `expired` is set only after the provider confirms non-payment, or, when the provider has no
  status inquiry, after the expiry grace (30 minutes for UPI) with
  `expired_without_confirmation: true`; reconciliation confirms later.
- **Late success**: banks sometimes confirm a UPI payment after PayMesh marked it `failed` or
  `expired`. PayMesh accepts this only from a verified provider observation and emits
  `payment.succeeded` with `late_success: true`. You must handle it: fulfil the order or refund
  it. See [failover behaviour](failover-behaviour.md#late-success).
- Provider auto-refunds of late successes, where a provider offers them, appear as refunds with
  `origin: "provider_auto"`. **[Unverified per provider]**

## UPI failure codes

| `failure_code` | Typical cause | Default customer message | Failover |
|---|---|---|---|
| [`upi_customer_declined`](../reference/errors/upi_customer_declined.md) | Customer rejected, or wrong PIN too many times | "Payment was declined in your UPI app." | No |
| [`upi_timeout_customer`](../reference/errors/upi_timeout_customer.md) | Customer did not approve in time | "Payment request expired. Please try again." | No |
| [`upi_vpa_invalid`](../reference/errors/upi_vpa_invalid.md) | VPA does not exist | "Check your UPI ID." | No |
| [`upi_daily_limit_exceeded`](../reference/errors/upi_daily_limit_exceeded.md) | Payer bank/app limit | "UPI limit reached. Try another method." | No |
| [`insufficient_funds`](../reference/errors/insufficient_funds.md) | Balance | "Insufficient balance." | No |
| [`upi_bank_unavailable`](../reference/errors/upi_bank_unavailable.md) | Remitter or beneficiary bank down | "Your bank is not responding. Try again or use another method." | Only if definitive and policy allows |
| [`provider_unavailable`](../reference/errors/provider_unavailable.md) | Provider side | "Payment service unavailable. Try again." | Yes if the provider did not process it |

A declined UPI payment is a payment result (`201`, `status: failed`, `failure_code` set), not an
HTTP error. `upi_bank_unavailable` fails over only inside an open checkout session whose policy
sets `after_customer_action: true`, because the customer has already seen an intent; a
server-to-server payment fails and you re-initiate it with the customer.

## UPI data on the payment

`payment_method.upi.payer_vpa_masked` (first 2 characters + `****` + handle), `upi_app` if
reported, `rrn`/`utr` on the attempt (bank references, useful for customer support), and
`payer_bank` if reported. The full VPA is stored encrypted only when the tenant enables
`store_payer_vpa`.

## UPI AutoPay (mandates)

```http
POST /v1/mandates
{
  "customer_id": "cus_01JD...",
  "method": { "type": "upi", "upi": { "flow": "intent" } },
  "amount_rule": "max",
  "max_amount": 500000,
  "currency": "INR",
  "frequency": "monthly",
  "start_at": "2026-12-01T00:00:00Z",
  "end_at": "2027-12-01T00:00:00Z",
  "first_payment": { "amount": 49900 },
  "return_url": "https://merchant.example/mandate-result"
}
```

- The customer approves once with their UPI PIN (`mandate.requires_action`, then `mandate.active`).
- Debits: `POST /v1/mandates/{id}/executions` with `{amount, debit_at, order_id}` creates a
  payment with `mandate_id` set. Pause, resume and revoke via `POST /v1/mandates/{id}/pause|resume|revoke`.
- A mandate is bound to one provider connection and never fails over. Moving recurring customers
  to another provider requires a new mandate approved by the customer.
- Authentication-free debit limits and pre-debit notification lead times are regulatory and
  provider-specific; PayMesh validates against the connection's configured limit
  ([`mandate_amount_exceeds_limit`](../reference/errors/mandate_amount_exceeds_limit.md)), never a
  hard-coded number. **[Legal review] [Unverified per provider]**

## Testing

Use the sandbox: amount ending `00` succeeds after approval, `01` is declined
(`upi_customer_declined`), `20` returns `upi_bank_unavailable`, `12` simulates late success;
VPAs `success@sandbox`, `fail@sandbox`, `invalid@sandbox`, `slow@sandbox`. Full table in
[sandbox.md](sandbox.md).
