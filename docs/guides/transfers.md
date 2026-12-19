# Transfers (split payments)

A marketplace or platform takes a customer's payment, then sends parts of it on to the sellers or partners who
provided what was sold, and keeps the rest as its commission. PayMesh calls this a **transfer**: part of a captured
payment sent to a **recipient** account at the same provider. Razorpay calls it Route, with linked accounts.

```
Customer pays ₹1,000 ──▶ your Razorpay account ──▶ ₹600 to seller A
                                                ├─▶ ₹300 to seller B (held until delivery)
                                                └─▶ ₹100 stays with you
```

In the dashboard, open **Transfers**.

## Which providers make them

| Provider | Notes |
|---|---|
| Razorpay | Route: transfers to linked accounts, INR. You open and verify each linked account at Razorpay (its KYC: PAN, bank account, GST as required), then add it here as a recipient. |
| Cashfree | Easy Split, INR. Recipients are vendors (`vendor_id`) you add and verify at Cashfree; Cashfree turns Easy Split on for an account on request. Up to 5 recipients per payment; transfers are taken from about 2 minutes after the payment (PayMesh waits for it) and within the order's split window (1 to 2 days by default). No holds: Cashfree's settlement delays are set in its dashboard. A reversal takes the amount back from the vendor's unsettled balance (at least ₹10). |
| Sandbox (test mode) | Any account id. An id starting with `acc_fail` fails its transfers, `acc_slow` stays pending for a minute, `acc_poor` refuses reversals, to try each path. |

A [plugin](../reference/plugin-protocol.md) cannot make transfers yet.

At a provider that takes transfers only a while after the capture (Cashfree), a transfer asked for too early is
refused with the time to try again (`409` with `Retry-After`), and nothing is stored: send the same request, with the
same `Idempotency-Key`, again then. A split plan waits for that time by itself. In test
mode the sandbox connection's `sandbox_profile` can behave the same way: `{"transfer_delay": "3m",
"transfer_idempotent": true}`; `{"transfer_no_mandates": true}` refuses split plans on mandates and subscriptions.

## Add a recipient

```http
POST /v1/transfer_recipients
Idempotency-Key: ...
{
  "provider_account_id": "acc_GRWKk7qQsLnDjX",
  "name": "Seller A",
  "reference": "seller-a"
}
```

PayMesh keeps only the provider's account id and your label: the seller's KYC stays at the provider. A recipient is a
destination for money, so adding one needs `connections:write`, and in live mode a dashboard user confirms their
password. `PATCH` disables a recipient (no new transfers) or enables it again.

## Transfer a payment

Once a payment has `succeeded` (it is captured), split it, up to 10 transfers at once:

```http
POST /v1/payments/pay_01J.../transfers
Idempotency-Key: ...
{
  "transfers": [
    { "recipient_id": "trcp_01J...", "amount": 60000, "description": "Order 1042" },
    { "recipient_id": "trcp_01K...", "amount": 30000, "on_hold": true }
  ]
}
```

Rules:

- The recipients belong to the connection that captured the payment.
- The payment's transfers, less what was reversed, never exceed what was captured, also when requests arrive at the
  same moment.
- A payment with a refund cannot be transferred (providers refuse it). Transfer first, and refund with
  [`reverse_transfers`](#refunds) if the recipients should give their share back.

A good moment to transfer is when you receive `payment.succeeded`, or when the order is delivered.

## Split automatically (split plans)

Instead of calling the API after each payment, give the split when the payment is made: on a payment, a checkout
session, a payment link, a [payment page or a subscription](#payment-pages-and-subscriptions), or a mandate debit. PayMesh makes the transfers once the payment is captured.

```http
POST /v1/payment_links
{
  "amount": 50000, "currency": "INR", "description": "Handmade lamp",
  "transfers": [
    { "recipient_id": "trcp_01J...", "percent": 87.5 },
    { "recipient_id": "trcp_01K...", "amount": 2000, "on_hold": true, "hold_days": 7 }
  ]
}
```

| Field | Meaning |
|---|---|
| `amount` or `percent` | A fixed amount, or a percentage of the captured amount (at most two decimals, rounded down to the paisa). Where the amount varies only percentages are taken: payment pages, subscriptions, and links paid in parts or at the customer's choice. |
| `on_hold`, `hold_days` | Hold the transfer; with `hold_days` it is released by itself that many days later. |
| `description` | Copied to the transfer. |

- The `transfers` field works the same on `POST /v1/payments`, `POST /v1/checkout/sessions` and
  `POST /v1/payment_links`. A link passes its plan to every payment made with it, and `PATCH /v1/payment_links/{id}`
  replaces the plan or ends it (`{"transfers": null}`) for customers who continue to the payment from then on. A payment
  that sets up a mandate cannot be split.
- A split payment is captured at its recipients' connection: PayMesh routes it there, and refuses a `routing` that
  points elsewhere. Keep that connection active while links, pages and sessions with plans are open: if it is disabled,
  their customers cannot pay.
- The plan is checked when you create the payment, session or link. A recipient disabled later never stops a
  customer from paying: the plan then fails, and you receive `transfer_plan.failed`.
- Within about a minute of the capture, PayMesh makes the transfers once, by the rules of the next section, and
  `GET /v1/payments/{id}/transfer_plan` shows the plan's `status`: `pending` (not captured yet), `done` (with
  `transfer_ids`), `failed` (`failure_message`), or `skipped` (the payment failed, expired or was cancelled, or was not
  captured within 30 days). Should a skipped payment still succeed later (a late success), its plan is carried out
  then.
- The checkout page of a split session, link or page offers only the methods of the recipients' connection.

### Payment pages and subscriptions

A payment page and a subscription keep a plan that splits every payment they make. Percentages only: discount codes,
coupons, prorated changes and credits change what is paid.

```http
PATCH /v1/subscriptions/sub_01J...
{ "transfers": [{ "recipient_id": "trcp_01J...", "percent": 80 }] }
```

- Give `transfers` when you create a page or a subscription, or later with `PATCH`, which replaces the whole plan;
  `{"transfers": null}` ends it. In the dashboard: **Split plan** on the page or subscription (and on a payment link).
- A subscription payment takes the plan in effect when it starts (the first debit, each retry, and the payment a
  customer makes for a failed one); an order takes the plan of when its customer continues to the payment. A change
  never reaches payments already started.
- A new subscription's mandate is made at the recipients' connection. With `mandate_id`, and for a change later, the
  recipients must be of the mandate's connection: a mandate cannot move to another provider.
- A debit is never held back for its plan. If a recipient was disabled meanwhile the customer is still debited, the
  plan fails, and you receive `transfer_plan.failed` (transfer that payment yourself with the API).
- The link a customer gets for a failed charge uses the recipients' connection when it can take the payment, and
  another one when it cannot: the customer can always pay. Paid elsewhere, the payment cannot be split and the plan
  fails.
- A subscription payment covered by a credit moves no money and transfers nothing.

A single [mandate debit](recurring-payments.md#3-debit) can be split as well, by amount or percent: `transfers` in
`POST /v1/mandates/{id}/executions`.

The connection must transfer mandate debits (capability `transfers.mandate_debits`): Razorpay and the sandbox do.
Cashfree does not: it splits an order, and PayMesh's mandate debits there have none. PayMesh refuses the plan when
you save it, so you find out before a customer pays. Payment pages can be split at every provider in the table above.

### A split per item of a page

A page that sells the work of several people can pay each of them for their own: give the item `transfers`, by
percent, in `items` of `POST` or `PATCH /v1/payment_pages`.

```http
POST /v1/payment_pages
{
  "title": "Craft fair", "currency": "INR",
  "items": [
    { "name": "Pot", "amount": 10000, "max_quantity": 5, "transfers": [{ "recipient_id": "trcp_01J...", "percent": 90 }] },
    { "name": "Shawl", "amount": 30000, "transfers": [{ "recipient_id": "trcp_01K...", "percent": 80 }] },
    { "name": "Entry", "amount": 20000 }
  ],
  "transfers": [{ "recipient_id": "trcp_01L...", "percent": 50 }]
}
```

- An item's plan splits what is paid for that item **in place of** the page's plan, which splits the rest of the order. With no
  plan on the page, what is paid for the other items stays with you. Two pots, a shawl and an entry here send ₹180 to
  the potter, ₹240 to the weaver and ₹100 to the venue.
- A discount code is shared by all items of the order, by their amounts.
- An order has one payment: the parts are added up into its plan, as amounts, when the customer continues to the payment.
  A recipient named by several items on the same terms (hold, days and description) gets one transfer. Each share is
  rounded down.
- All recipients of a page and its items belong to one connection, and they name at most 10 different transfers (fewer
  where the provider takes fewer, such as 5 at Cashfree), so that any order can be carried out.
- On an update an item sent without `transfers` keeps its plan, and `"transfers": null` ends it; an item you leave out of
  `items` is gone with its plan. A key without `payments:write` can change pages only if every plan stays; otherwise it gets
  `403`.
- Providers can have a least amount for a transfer (such as ₹1), and refuse a smaller share; the order's plan then fails
  and you receive `transfer_plan.failed`. Mind it for very cheap items.

In the dashboard: **Split this item its own way** when you create or edit the page.

## Statuses

| Status | Meaning |
|---|---|
| `creating` | The provider did not answer in time. At Razorpay PayMesh looks for the transfer by its id and **never sends it again**; if Razorpay never shows it within a day, it becomes `failed` (`failure_code: provider_unconfirmed`): check your provider's dashboard before transferring again. At Cashfree, whose requests carry an idempotency key, PayMesh asks again with the same key for 30 minutes, which returns the original result and never splits twice; a refusal of the repeat does not fail the transfer, since the first request may have gone through. If Cashfree has not answered by then, PayMesh waits, and after a day the transfer becomes `failed` (`provider_unconfirmed`) in the same way. |
| `pending` | The provider accepted it; PayMesh reads it every 15 minutes until it is processed or failed. |
| `processed` | The money reached the recipient's account at the provider. |
| `failed` | The provider refused it or it failed there (`failure_code`, `failure_message`), e.g. your balance was too low. It does not count against the payment. |
| `partially_reversed`, `reversed` | Some or all of it was taken back. |

`settlement_status` is the provider's own state of the recipient's money (`pending`, `on_hold`, `settled`).

## Hold and release

A transfer made with `on_hold` (optionally `hold_until`) stays with the provider until you release it, for example
until the order is delivered:

```http
POST /v1/transfers/xfr_01J.../release
```

`POST /v1/transfers/{id}/hold` holds a transfer again. The recipient's settlement schedule still applies after the
release (Razorpay: a release on day 7 of a T+10 schedule settles on day 10).

## Reverse a transfer

Take money back from a recipient, for example before refunding the customer:

```http
POST /v1/transfers/xfr_01J.../reversals
{ "amount": 20000 }
```

Without `amount` all that is left is reversed. The reversal is `succeeded`, or `failed` when the provider refuses it
(Razorpay: the recipient's balance is too low; at least ₹1). What was reversed may be transferred again. As for
transfers, a reversal whose answer was lost is looked for at the provider and never asked for twice.

## Refunds

A refund is paid from your own balance; by default the recipients keep what was transferred to them. To have them
give their share back, refund with `reverse_transfers`:

```http
POST /v1/payments/pay_01J.../refunds
{ "amount": 50000, "reverse_transfers": true }
```

Once the refund has **succeeded**, PayMesh reverses each transfer of the payment in proportion to the refund: a
transfer of ₹600 on a ₹1,000 payment gives back ₹300 for a ₹500 refund (rounded down to the paisa). When this refund
completes the payment's refunds (counting the refunds that succeeded before it, not those that succeed later) and
every one of them asked for `reverse_transfers`, all that is left of every transfer comes back, rounding included. A
refund without it is paid by you alone: a later refund with it takes back only its own share. Nothing is taken back before the refund
succeeds, and nothing at all when it fails. Transfers still being made are waited for.

Follow it with `GET /v1/refunds/{id}/transfer_reversal`:

| Status | Meaning |
|---|---|
| `pending` | The refund has not succeeded yet. |
| `reversing` | The reversals (`reversal_ids`) were stored and are being made. |
| `done` | Every reversal succeeded, or nothing was left to take back. |
| `failed` | A reversal could not be made (`failure_message`), for example a recipient's balance was too low; you receive `refund_transfer_reversal.failed`. The refund stands: reverse the rest yourself or settle it with the recipient. |
| `skipped` | The refund did not succeed. Should the provider report it succeeded after all, it is `pending` again. |

Each reversal carries the refund's id (`refund_id`) and is listed with the transfer's other reversals. The refund
needs `payments:write` as well as `refunds:write`, and a payment with transfers left to reverse; in a
[batch of refunds](bulk-operations.md) each row can have `reverse_transfers`. A duplicate charge
was never transferred, so it cannot take transfers back. Cashfree takes back at least ₹10 per reversal: a smaller
share is refused, and the reversal is reported failed.

## Statements

Every movement of a recipient's money is an **entry**: a positive one when a transfer is processed, a negative one
for each amount taken back, by a reversal, a refund with `reverse_transfers` or in the provider's own dashboard.

```http
GET /v1/transfer_totals?from=2026-12-01T00:00:00%2B05:30&to=2027-01-01T00:00:00%2B05:30
```

```json
{
  "object": "list",
  "data": [{
    "id": "trcp_01J...:INR", "object": "transfer_total",
    "recipient_id": "trcp_01J...", "recipient_name": "Seller A", "recipient_reference": "seller-a",
    "currency": "INR", "transferred": 6000000, "transfer_count": 41,
    "reversed": 250000, "reversal_count": 2, "net": 5750000, "livemode": true
  }],
  "has_more": false, "next_cursor": null
}
```

- `GET /v1/transfer_totals` has one row per recipient and currency that had a movement in the period (at most 366 days). With
  `group_by=currency` it has one row per currency, for all recipients.
- `GET /v1/transfer_entries` lists the entries, newest first, with the payment's `order_id`, and the `reversal_id` and
  `refund_id` of what was taken back. Filters: `recipient_id`, `transfer_id`, `currency`, `from`, `to`.
- `from` is included and `to` is not, so use the start of the next month as `to`: no entry is missed or counted twice.
- An entry has the time PayMesh recorded the movement. Entries are only added and their amounts never change, so the statement of a
  month that is over stays as you sent it: a transfer of November reversed in December lowers December's `net`, which can
  be negative.
- A reversal can have more than one entry, with the same `reversal_id`, when the provider's total shows its amount in
  parts; add them up. `reversal_count` counts it once. A reversal made in the provider's dashboard has no `reversal_id`.
- `net` is what reached the recipient's account at the provider, not what the provider paid out to their bank.
- Transfers made before the upgrade to migration 0054 are entered at the time they were processed, and their
  reversals at the time they were recorded.

In the dashboard, **Transfers, Statements** shows every recipient for a month or other period, and a recipient's page
its lines, to download as CSV or to print (or save as PDF) and send to the seller.

For files, [data exports](reports.md) take the objects `transfers` and `transfer_entries`, with
`"filters": {"recipient_id": "trcp_..."}` for one recipient; a scheduled report can e-mail your team a link to last
month's `transfer_entries`.

## Events

| Event | When |
|---|---|
| `transfer.processed` | A transfer reached its recipient. |
| `transfer.failed` | A transfer failed, or the provider never confirmed it. |
| `transfer.reversed` | Money was taken back from a transfer (all or part). |
| `transfer_plan.failed` | The split plan of a captured payment could not be carried out (`data.object` is the plan). |
| `refund_transfer_reversal.failed` | A refund with `reverse_transfers` could not take every share back (`data.object` is its transfer reversal). |

## Permissions

| Action | Scope |
|---|---|
| Add, enable a recipient | `connections:write` (and the password again for dashboard users in live mode) |
| Disable or rename a recipient | `connections:write` |
| Transfer, reverse, hold, release | `payments:write` |
| Set, replace or end a split plan | `payments:write`, besides the scope of the request (such as `mandates:write` for a subscription or `payment_links:write` for a link or page) |
| Refund with `reverse_transfers` | `refunds:write` and `payments:write` |
| Read recipients, transfers and statements | `payments:read` |

Every recipient added or changed, transfer, reversal, hold and release is in the audit log.
