# Customer portal

The customer portal is a page where one of your customers sees their subscriptions, payments and invoices
and removes saved payment methods, without an account at PayMesh. Put a "Manage billing" button in your app
that asks your server for a portal link and sends the customer there.

## Open the portal

```http
POST /v1/customer_portal/sessions
Idempotency-Key: ...
{ "customer": "cus_01JD...", "return_url": "https://shop.example/account", "expires_in": 3600 }
```

```json
{ "id": "cps_01JD...", "object": "customer_portal_session", "customer_id": "cus_01JD...",
  "url": "https://pay.example.com/portal/cps_01JD...?token=...", "return_url": "https://shop.example/account",
  "expires_at": "2027-01-11T11:00:00.000Z", "revoked_at": null, "livemode": true, "created_at": "..." }
```

- Send the customer to `url` straight away, in the same response of your server. Only a hash of its secret
  is stored, so `url` appears only in this answer: an idempotent replay returns it without its secret, and a
  server that lost the answer creates a new session.
- The link works until `expires_at`: one hour by default, from 5 minutes (`expires_in: 300`) to 24 hours
  (`86400`). Create a new one each time the customer clicks your button, not one to keep.
- `return_url` is where the page's **Return** button leads. It must be https and, when your account lists
  `return_url_domains`, on one of them.
- End a link early with `POST /v1/customer_portal/sessions/{id}/expire`.
- In the dashboard: **Customers**, a customer, **Open customer portal**, for example to help a customer on a call.

The link hands the customer what these scopes allow, so your key needs all of them: `customers:write`
(removing saved methods), `payments:read` (payments and receipts) and `mandates:write` (each subscription's page,
where the customer can cancel). Invoices and credit notes link to their own pages, which show the buyer's name,
tax number and address, only when the key also has `customers:read_pii`; otherwise they are listed without a link.

## What the customer sees

- **Subscriptions:** plan, price, status and next payment. **Manage** opens the subscription's own page, where
  the customer can pay a failed charge and, when your account allows it, cancel
  ([the customer's page](subscriptions.md#the-customers-page)).
- **Payments:** their 25 newest successful payments, with refunds and a receipt, and payments authorised but not
  yet captured, as pending and without a receipt. A payment captured in part shows the amount captured.
- **Invoices:** invoices and credit notes; a draft waiting for their tax details says so.
- **Saved payment methods:** cards they saved with you, which they can remove. A removed card is also removed
  at the provider ([saved methods](saved-methods.md)).

The page shows the customer's e-mail address masked, never their name or phone number. It shows nothing of
other customers.

## Security

- **Treat the link like a password** until it expires: whoever opens it sees the customer's payments and can
  remove their saved cards. Do not e-mail it or put it in a URL of your own app; create it when the customer
  clicks and redirect them.
- On the first visit the secret moves from the address bar into a cookie for this page only, so it does not
  stay in the browser history.
- The subscription, receipt and invoice pages the portal links to have their own links, which keep working after
  the portal expires, as the links in receipt e-mails do.
- Removing a card is audited as `payment_method.detached` with `via` `customer_portal`; opening a portal as
  `customer_portal_session.create`.

## Limits

- The customer cannot change their e-mail address, phone number or tax details here, nor add a payment method.
- Payments without a customer (`customer` not given when the payment was made) do not appear.
- At most the newest 25 subscriptions, payments and invoices are shown.
