# Customer portal

The customer portal is a page where one of your customers sees their subscriptions, payments and invoices
and removes saved payment methods, without an account at PayMesh. When you allow it, they also update their
name, e-mail address, phone number, tax number and billing address there. Put a "Manage billing" button in your app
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
- `allow_details_update: true` adds a form where the customer updates their own details (see
  [below](#the-customer-updates-their-details)). It is off by default.
- End a link early with `POST /v1/customer_portal/sessions/{id}/expire`.
- In the dashboard: **Customers**, a customer, **Open customer portal**, for example to help a customer on a call.
  Tick **Let the customer update their contact details, tax number and billing address** to allow the form.

## List and expire a customer's links

```http
GET /v1/customer_portal/sessions?customer=cus_01JD...&status=open
```

```json
{ "object": "list", "has_more": false, "data": [
  { "id": "cps_01JD...", "object": "customer_portal_session", "customer_id": "cus_01JD...", "status": "open",
    "allow_details_update": true, "last_used_at": "2027-01-11T10:05:00.000Z", "expires_at": "2027-01-11T11:00:00.000Z",
    "revoked_at": null, "livemode": true, "created_at": "2027-01-11T10:00:00.000Z" } ] }
```

- The links of one customer (`customer` is required), newest first, in pages (`limit`, `starting_after`). Needs
  `customers:read`. A list never carries `url`: the secret is not stored.
- `status` is `open` while the link works, `expired` after `expires_at` and `revoked` once it was expired early.
  `status=open` lists only links that still work.
- `last_used_at` is when the customer last opened the page; `null` if they never did.
- In the dashboard the customer's page lists their open links under **Open portal links**, with **Expire** for
  users who may edit customers. Expire every open link when a customer reports that a link was shared.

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

The page shows the customer's e-mail address masked, never their name or phone number, unless the link allows
updating details. It shows nothing of other customers.

## The customer updates their details

With `allow_details_update: true` the page has a **Your details** form: name, e-mail address, phone number, GSTIN
or tax number, and billing address. Next to each field it shows the current value masked (`cu***@example.com`,
`*********3210`), never in full, so a link that leaks shows no more than a link without the form.

- The customer fills in only what changes; empty fields keep their value. An address needs its first line and a
  two-letter country code. The values are checked as `PATCH /v1/customers/{id}` checks them (an e-mail address,
  a phone number with its country code, a GSTIN for an address in India) and a mistake is shown on the page.
- The change is saved to the customer at once. Invoices issued later use the new details; issued invoices do not
  change. A draft invoice waiting for the customer's tax details still needs them on the invoice's own page.
- It is audited as `customer.updated` with `via` `customer_portal` and the portal link as actor, and sends a
  [`customer.updated`](webhooks.md#event-catalogue) event with `data.via` `customer_portal` and `data.changed_fields`,
  so your own system can copy the new details: read the customer with `customer_pii` to get them in full.
- A link allows at most 10 saves an hour.

Allow the form only where your own app does not keep the customer's details as the source of truth, or where you
copy them back from the event.

## Security

- **Treat the link like a password** until it expires: whoever opens it sees the customer's payments and can
  remove their saved cards. Do not e-mail it or put it in a URL of your own app; create it when the customer
  clicks and redirect them.
- On the first visit the secret moves from the address bar into a cookie for this page only, so it does not
  stay in the browser history.
- The subscription, receipt and invoice pages the portal links to have their own links, which keep working after
  the portal expires, as the links in receipt e-mails do. Receipt pages do not link to invoices.
- Removing a card is audited as `payment_method.detached` with `via` `customer_portal`; updating details as
  `customer.updated` with `via` `customer_portal`; opening a portal as `customer_portal_session.create`.
- Whoever holds a link that allows the form can change the customer's e-mail address, and so where receipts go.
  Allow it for links you hand to the signed-in customer only, and expire the customer's open links if one leaks.

## Limits

- The customer cannot add a payment method here, nor change their `reference` or metadata.
- Payments without a customer (`customer` not given when the payment was made) do not appear.
- At most the newest 25 subscriptions, payments and invoices are shown.
