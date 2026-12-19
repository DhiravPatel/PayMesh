# Payment links

A payment link is a URL you send a customer: by e-mail, chat or a QR code. It opens PayMesh's hosted
page, where the customer chooses a method and pays through whichever provider your routing picks. A
link needs no website and no code on your side.

Links work with every provider PayMesh supports. In the dashboard, open **Payment links**.

## Create a link

```http
POST /v1/payment_links
Idempotency-Key: ...
{
  "amount": 250000, "currency": "INR",
  "description": "Annual maintenance, flat 4B",
  "reference": "INV-2026-0142",
  "expires_at": "2027-01-31T18:29:59Z",
  "customer_notify": { "email": "asha@example.com" },
  "reminder_days": [3, 7],
  "remind_before_expiry": true
}
```

The answer has the link's `url`. Add `?expand[]=qr_code` to `GET /v1/payment_links/{id}` for a QR code
of it, as an SVG image.

| Field | Meaning |
|---|---|
| `amount`, `currency` | What the customer pays. They never change. |
| `description` | Shown to the customer, at most 255 characters. |
| `reference` | Your own reference, such as an invoice number: up to 64 printable characters without spaces, unique among your links in this environment. Find the link with `GET /v1/payment_links?reference=...`. |
| `expires_at` | After this the link takes no payments (status `expired`). At most a year ahead. |
| `max_uses` | How many payments the link takes. Without it, any number. |
| `customer_notify` | `email` and `phone` of the customer. A live link is e-mailed to `email` when it is created, and sent to `phone` by SMS or WhatsApp when your [message endpoint](customer-messages.md) asks for payment links. |
| `reminder_days`, `remind_before_expiry` | [Reminders](#reminders). |
| `accept_partial`, `min_partial_amount` | [Payment in parts](#payment-in-parts). |
| `amount_type`, `min_amount`, `max_amount`, `presets` | [The customer chooses the amount](#the-customer-chooses-the-amount). |
| `allowed_methods`, `return_url`, `metadata` | As for checkout sessions (`api/openapi.yaml`). Payments of the link carry `metadata.payment_link_id`. |

To create many links at once, use a [batch](bulk-operations.md); to let customers choose what they buy, use a
[payment page](payment-pages.md). To pay a seller their share of every payment of a link automatically, give the link a
[split plan](transfers.md#split-automatically-split-plans).

## What the customer sees

The link opens a page with the amount and your account's name, and continues to the payment page at
once. Chat apps that preview a link only read the page; a session opens when a person continues.

Each visit opens a checkout session of 30 minutes. A session that is not paid expires; the link
stays usable. List the payments of a link with `GET /v1/payments?payment_link_id=plink_...`.

## Statuses

| Status | When |
|---|---|
| `active` | Takes payments. |
| `inactive` | You deactivated it (`POST /v1/payment_links/{id}/deactivate`). `POST /v1/payment_links/{id}/activate` undoes it. |
| `expired` | `expires_at` passed. Give it a later `expires_at` to take payments again. |
| `completed` | It reached `max_uses`, or a link paid in parts was paid in full, also through a payment that was still in progress when the link expired or was deactivated. Final. |

Every captured payment adds one to `uses` and its amount to `amount_paid`, also a payment that
succeeds after its session had expired. An authorization counts once it is captured, as it may still
be voided. Refunds do not reduce them. When a link completes, sessions
opened earlier can no longer start a payment; a customer whose payment was already in progress may
still finish it, so `uses` can end above `max_uses`. Refund such payments if you did not want them.

## Change a link

```http
PATCH /v1/payment_links/{id}
{ "expires_at": "2027-02-28T18:29:59Z", "reminder_days": [3], "reference": null }
```

You can change `description`, `expires_at`, `max_uses` (more than the uses so far), `metadata`,
`customer_notify`, `reference`, `min_partial_amount`, `reminder_days`, `remind_before_expiry` and `transfers`
(the [split plan](transfers.md#split-automatically-split-plans), for customers who continue to the payment from then on).
Fields you leave out stay; `null` clears `expires_at`, `max_uses`, `customer_notify`, `reference`,
`min_partial_amount` and `reminder_days`, and ends the split (an empty `description` or `metadata` clears those). The amount, currency, methods and `return_url` never
change, because customers may hold the link already: create a new link instead. A completed link
cannot be changed.

A new `customer_notify.email` is not e-mailed by itself: use **Send** (`POST /v1/payment_links/{id}/send`).
Removing the e-mail address or the expiry also stops the reminders that need them, unless the same
request sets them again.

## Reminders

PayMesh sends an unpaid link again to `customer_notify.email`, and to `customer_notify.phone` through your
[message endpoint](customer-messages.md):

- on each day after creation listed in `reminder_days` (up to three, from 1 to 60), and
- a day before `expires_at` with `remind_before_expiry: true`.

`next_reminder_at` shows when the next one is due and `reminders_sent` how many went. Reminders stop
when the link is paid (for a link paid in parts, when nothing is left to pay), completes, expires or
is deactivated. They are sent only:

- for **live** links (test links are never e-mailed, so `next_reminder_at` stays empty), and
- when the server sends e-mail (`PAYMESH_EMAIL_TRANSPORT`, see [configuration](../reference/configuration.md)).

A reminder due within an hour of another e-mail of the same link (a **Send**, for example) is skipped.
Every account can e-mail at most 500 links an hour; a reminder over that limit waits an hour. If the
worker was stopped, a missed reminder is sent once, late, and the next one follows on its own day.

## Payment in parts

With `"accept_partial": true` the customer chooses how much to pay each time, until `amount` is paid.
That suits invoices paid in instalments, or several people sharing one bill.

```http
POST /v1/payment_links
{ "amount": 900000, "currency": "INR", "accept_partial": true, "min_partial_amount": 100000,
  "reference": "INV-2026-0143", "customer_notify": { "email": "accounts@buyer.example" } }
```

- The page asks for the amount: at least `min_partial_amount`, unless that is more than what is left,
  and at most what is still due (`amount_due`). The amount is typed in major units with a `.` for
  decimals (`1500.50`); commas may only group digits (`1,500.50`, `1,50,000`).
- Each payment is a payment of its own, and the link's `amount_paid` and `amount_due` follow them.
  The link completes when `amount_due` reaches 0.
- Two customers paying at the same moment cannot pay more than is due between them: a payment holds
  its amount from the moment it starts until it fails. A customer who asks for more than is free at
  that moment is told how much can still be paid.
- Reminders state what is still due.
- `max_uses` cannot be combined with it, and `amount` never changes.

Only a payment that PayMesh had already given up on and that the provider completes later can take a
link above its `amount`. PayMesh logs a warning; refund the difference.

## The customer chooses the amount

For donations, tips or fees, let the customer type the amount:

```http
POST /v1/payment_links
{ "amount": 50000, "currency": "INR", "amount_type": "customer_choice",
  "min_amount": 10000, "max_amount": 5000000, "presets": [25000, 50000, 100000],
  "description": "Support our school library" }
```

- `amount` is the suggestion the field starts with. `min_amount` and `max_amount` bound what the customer may
  pay; both are optional, and the suggestion must lie within them.
- `presets` are up to four amounts shown as buttons; one tap continues to the payment.
- Each payment counts in `uses` and `amount_paid`. The link takes payments until `max_uses`, its expiry or
  until you deactivate it.
- You can change `min_amount`, `max_amount` and `presets` later, not the suggestion. It cannot be combined
  with payment in parts.
- The e-mail invites the customer to pay an amount of their choice and names the suggestion.

## Events

| Event | When | `data` |
|---|---|---|
| `payment_link.paid` | A payment of the link succeeded | `object`: the link; `payment`: its `id` and `amount` |
| `payment_link.completed` | The link takes no more payments: `max_uses` reached, or paid in full | `object` |
| `payment_link.expired` | `expires_at` passed | `object` |

The payment itself also has its `payment.*` events. See [webhooks](webhooks.md).

## Permissions

API keys need `payment_links:write` (or `payments:write`) to create and change links, and
`payment_links:read` (or `payments:read`) to read them. A split plan needs `payments:write`. In the dashboard, owners, administrators and
finance users manage links; developers only in test mode.

## Limits

See [known limitations](../operations/known-limitations.md#operations).
