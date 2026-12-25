# Payment pages

A payment page is a public page where anyone can pay you: workshop places, school fees, donations, a small
catalogue. You list what you sell and what you need to know about the buyer; the customer chooses, fills in the form
and pays on the hosted checkout, through whichever provider your routing picks. It needs no website and no code.

Use a [payment link](payment-links.md) to ask one customer for one amount, and a payment page to let many customers
choose what they buy. In the dashboard, open **Payment pages**.

## Create a page

```http
POST /v1/payment_pages
Idempotency-Key: ...
{
  "title": "Pottery workshop",
  "description": "Two hours on Saturday morning.\nClay is included.",
  "slug": "pottery-workshop",
  "currency": "INR",
  "items": [
    { "name": "Place", "amount": 150000, "required": true, "max_quantity": 4, "stock": 20 },
    { "name": "Apron", "amount": 30000 },
    { "name": "Donation", "amount": 10000, "amount_type": "customer_choice", "min_amount": 5000 }
  ],
  "customer_fields": { "name": "required", "email": "required", "phone": "optional" },
  "fields": [
    { "key": "level", "label": "Your level", "type": "select", "options": ["Beginner", "Advanced"], "required": true }
  ],
  "button_text": "Book a place",
  "success_message": "See you on Saturday!"
}
```

The answer has the page's public `url`, `/page/pottery-workshop`. Add `?expand[]=qr_code` to
`GET /v1/payment_pages/{id}` for a QR code of it, as an SVG image.

| Field | Meaning |
|---|---|
| `title`, `description` | Shown at the top. Plain text; each line of the description is a paragraph. |
| `slug` | The end of the address: 3 to 64 lower-case letters, digits and hyphens. Addresses are shared by every account and both environments of your installation, so one can be taken. Without it, a random one. |
| `currency` | Of every item. It never changes. |
| `items` | 1 to 20 things to pay for: see [Items](#items). |
| `customer_fields` | Whether the page asks for `name`, `email` and `phone`: `required`, `optional` or `off`. Without it, name and e-mail are required and the phone is optional. |
| `fields` | Up to 10 questions of your own. Types: `text`, `textarea`, `number`, `date`, `select` (with `options`) and `checkbox`. A required checkbox must be ticked, for example to accept terms. |
| `button_text`, `theme_color` | The button's text and colour (`#RRGGBB`). |
| `success_message` | Shown after the payment. |
| `allowed_methods`, `return_url`, `metadata` | As for checkout sessions. Payments of the page carry `metadata.payment_page_id`. |
| `expires_at` | After this the page takes no payments. |

## Items

- **Fixed price.** `amount` is the price of one. With `max_quantity` above 1 the customer chooses how many, up to
  100.
- **Customer chooses the amount** (`amount_type: customer_choice`), for donations and tips. `amount` is the
  suggestion; `min_amount` and `max_amount` bound what can be paid.
- **`required`** items are in every order. A page's only item is always required.
- **`stock`** is how many can be sold in all. A payment holds what it pays for from its start until it fails, so
  customers paying at the same moment cannot buy more than there is. A sold-out item cannot be chosen; when a
  required item, or every item, is sold out, the page says so and takes no orders.

Only a payment that PayMesh had already given up on, and that the provider completes later, can sell more than the
stock. PayMesh logs a warning; refund it if you cannot deliver.

### Put items back into stock

A refund does not change the stock by itself. When you refund or cancel an order and can sell its items again, put
them back:

```http
POST /v1/payment_page_orders/ppo_01JD.../restock
Idempotency-Key: ...
{ "lines": [{ "item_id": "ppi_01JD...", "quantity": 1 }] }
```

- Each item's `sold` goes down by the quantity, so the page can sell it again; an item without `stock` only counts
  fewer sales.
- Without `lines`, everything of the order that is not back yet goes back.
- The order's lines show how much went back in `restocked`. At most the ordered quantity goes back, in one call or
  several, so nothing goes back twice, also when two people click at once.
- Only paid orders: an unpaid order holds nothing once its payment fails (`409`).
- The order and its payment do not change: refund the payment separately. The page's `orders_paid` and `amount_paid`
  stay as they are.
- It needs `payments:write` or `payment_links:write`, and is audited as `payment_page_order.restock`.
- In the dashboard: the page's **Orders**, **Return to stock** on a paid order.

## Discount codes

With `"allow_coupons": true` the page has a **Discount code** field. Customers can use your
[coupons](subscriptions.md#coupons) whose `applies_to` lists `payment_pages`:

```http
POST /v1/coupons
{ "code": "DIWALI10", "name": "Diwali", "percent_off": 1000, "duration": "once",
  "applies_to": ["payment_pages"], "max_redemptions": 200, "redeem_by": "2027-11-15T18:29:59Z" }
```

- The code takes its percentage, or its amount, off the order's total, once. `duration` only matters for
  subscriptions. A coupon with `amount_off` works only on pages in its currency.
- **Apply** shows the discount and the new total before the customer continues; any case is accepted.
- A code that would make an order free is refused: every order is paid. So is one that would take nothing off (a
  small percentage of a small total), which would only use up a redemption.
- `max_redemptions` holds like stock: a payment holds its use of the code from its start until it fails, so
  customers paying at the same moment cannot use it more often than allowed. Its use is counted
  (`times_redeemed`) when the order is paid.
- A code that was valid when the customer continued stays valid for that order if you deactivate it or it expires
  meanwhile; one used up by others meanwhile is refused at the payment.
- The order shows `discount` (`coupon_id`, `code`, `amount`); its `amount` is what the customer paid. On an
  [invoice](invoices.md) the discount is shared out over the item lines.

Only a payment that PayMesh had already given up on, and that the provider completes later, can use a code beyond
`max_redemptions`. It is logged and not counted.

## Put a button on your website

The page's address works anywhere. This makes a button on any website, without JavaScript:

```html
<a href="https://pay.example.com/page/pottery-workshop"
   style="display:inline-block;padding:12px 24px;background:#000;color:#fff;border-radius:8px;text-decoration:none">
  Book a place
</a>
```

The dashboard shows this code for each of your pages. The page itself cannot be shown inside a frame of another
site, so that no other site can trick customers on it.

## Orders

Each customer who continues to the payment makes an order: what they chose, at the price it had then, and what they
entered.

```http
GET /v1/payment_page_orders?payment_page_id=ppg_...&status=paid
```

Without more, the customer is masked and their answers are left out. `expand[]=customer_pii` shows both; it needs the
scope `customers:read_pii` and each read is written to the audit log. Names, contact details and answers are
encrypted in the database and never appear in webhook events.

Buyers on a page are guests: their payments name no [customer](customer-data.md). What they entered is removed with
the payment's other personal data, `customer_retention_days` after the payment.

An `open` order has not been paid. Orders whose customer never tried to pay are removed with their checkout session,
30 days after it expired. An order with a failed payment stays, without what the customer entered once that is
removed.

When [invoicing](invoices.md) is on, the invoice of a paid order lists its items.

## Change or close a page

`PATCH /v1/payment_pages/{id}` changes a page; fields you leave out stay. `items` and `fields` replace the whole
list: send an item with its `id` to keep it and its sales, without one to add it, and leave it out to stop offering
it. After a change of `slug` the old address stops working. Customers who already continued to the payment keep what they chose.

## Split the payments

`transfers` sends a share of every order's payment on to recipients, such as the artist whose work you sell, by
percent. Give it when you create the page, or with `PATCH`; `{"transfers": null}` ends it. An item can have `transfers` of
[its own](transfers.md#a-split-per-item-of-a-page), so that a page can sell for several artists and pay each for their work.
Orders are then paid at the recipients' connection. See [split plans](transfers.md#payment-pages-and-subscriptions).

`POST /v1/payment_pages/{id}/deactivate` closes the page, and `/activate` opens it again. A payment already waiting
for the customer may still complete.

## Events

| Event | When | `data.object` |
|---|---|---|
| `payment_page_order.paid` | An order was paid | The order, without the customer and their answers |

The payment also has its own `payment.*` events. See [webhooks](webhooks.md).

## Permissions

API keys need `payment_links:write` (or `payments:write`) to create and change pages, and `payment_links:read` (or
`payments:read`) to read pages and orders. A [split plan](transfers.md#permissions) needs `payments:write`. In the dashboard, owners, administrators and finance users manage pages;
developers only in test mode.

## Not included

Pictures, shipping costs, tax added at checkout, and discounts on single items. Prices are what the customer
pays, less a discount code.
