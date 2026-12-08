# Saved payment methods

> **Sandbox only in this release.** No real provider's adapter declares the `SaveMethod`
> capability yet, so outside the sandbox a payment with `setup_future_usage` ends in
> `routing_no_eligible_provider`. For recurring debits use
> [mandates](accepting-upi.md#upi-autopay-mandates).

PayMesh stores **references** to provider-issued tokens (`pmt_...`), never card numbers. A saved
method belongs to a customer and, in the Community Edition, to the provider connection that
issued it.

## 1. Create a customer

```http
POST /v1/customers
Idempotency-Key: ...
{ "name": "Asha Rao", "email": "asha@example.com", "phone": "+919800000000",
  "reference": "user_4411", "metadata": { "plan": "gold" } }
```

`name`, `email` and `phone` are encrypted at rest and masked in responses unless you request
`expand[]=customer_pii` with a key that has the `customers:read_pii` scope.

## 2. Save a method during a payment

Ask the provider to tokenize the method with `setup_future_usage`:

```http
POST /v1/payments
{
  "amount": 99900, "currency": "INR", "order_id": "order_9001",
  "customer": { "id": "cus_01JD..." },
  "payment_method": { "type": "card", "card": { "provider_hosted": true } },
  "setup_future_usage": "off_session",
  "return_url": "https://merchant.example/r"
}
```

- `on_session`: the customer will be present for future payments (one-click checkout).
- `off_session`: you will charge without the customer present (subject to mandate and stored
  credential rules; recurring card debits in India use e-mandates, see
  [accepting UPI](accepting-upi.md#upi-autopay-mandates) for the mandate API). **[Legal review]**

The routed connection must declare the `SaveMethod` capability; otherwise the connection is
excluded from routing with reason `capability_missing`.

## 3. List and use saved methods

```http
GET /v1/customers/cus_01JD.../payment_methods
```

```json
{
  "object": "list",
  "data": [
    {
      "id": "pmt_01JD...",
      "object": "payment_method",
      "customer_id": "cus_01JD...",
      "type": "card",
      "card": { "brand": "visa", "last4": "4242", "issuer_country": "IN", "type": "credit" },
      "connection_id": "conn_01JD...",
      "provider_token_kind": "provider_token",
      "portable": false,
      "status": "active",
      "livemode": false,
      "created_at": "2026-11-29T07:00:00.000Z"
    }
  ],
  "has_more": false,
  "next_cursor": null
}
```

Pay with it:

```json
{ "amount": 99900, "currency": "INR", "order_id": "order_9002",
  "customer": { "id": "cus_01JD..." },
  "payment_method": { "type": "card", "card": { "token": "pmt_01JD..." } } }
```

Delete it: `DELETE /v1/customers/{id}/payment_methods/{pmt_id}`.

## Portability and routing

| `provider_token_kind` | `portable` | Routing effect |
|---|---|---|
| `provider_token` | `false` | Usable only on `connection_id`. Routing treats this as a hard constraint. |
| `network_token` | `true` where the provider exposes network tokens for portability | May route to other connections that accept the token |

Consequences of a non-portable token:

- If its connection is disabled or its circuit breaker is open, the payment fails with
  [`routing_no_eligible_provider`](../reference/errors/routing_no_eligible_provider.md) and an
  exclusion reason `token_not_portable` for every other connection. PayMesh will not try the card
  elsewhere because the token does not exist there.
- Switching providers does not move saved cards. Customers re-save their method on the new
  connection (or you use network tokens where available).
- Cross-provider card portability through a PayMesh PCI DSS card vault is a planned
  Enterprise/Cloud option, not part of the Community Edition.

## Deleting a customer

`DELETE /v1/customers/{id}` erases the customer's personal data (data-subject erasure, spec
09 §9.6) and returns the customer with `anonymised: true`. Amounts and references needed for
accounting and disputes are kept, and payments stay under the retention policy.

What is removed:

- the customer's name, e-mail, phone and saved-method links, and its sticky routes;
- the copies in its payments (customer, billing and shipping details, browser data, IP, VPA),
  checkout sessions and mandate set-ups;
- stored idempotent responses that show the customer, so replaying the original request returns
  the anonymised customer;
- browser IP addresses in request logs;
- the display values of blocklist entries for its e-mail, phone and VPA. The entries keep their
  keyed hash, so a block still applies to a returning fraudster.

The customer is anonymised at once; the copies are erased in the background in batches. If a
customer has a very large history, repeat the DELETE to finish (it is safe to repeat). An
anonymised customer cannot be used for new payments, checkout sessions or mandates (`400`).

Not removed: dispute evidence, exports until they expire, data held by the provider, and payment
data sent inline without a customer object. Erase those through the provider and your own
systems. See [known limitations](../operations/known-limitations.md#security-and-privacy).
