# Saved payment methods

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
      "object": "payment_method_token",
      "type": "card",
      "card": { "brand": "visa", "last4": "4242", "exp_month": 12, "exp_year": 2029, "issuer_country": "IN" },
      "connection_id": "conn_01JD...",
      "provider_token_kind": "provider_token",
      "portable": false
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

`DELETE /v1/customers/{id}` anonymises the customer's PII (`anonymised: true`) while keeping
amounts and references required for accounting and disputes. Payments are retained under the
retention policy.
