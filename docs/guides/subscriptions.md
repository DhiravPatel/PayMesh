# Subscriptions

A **plan** is a price and how often it is billed. A **subscription** bills one customer for a plan:
PayMesh debits the customer on every billing date, tries failed debits again, and tells you by webhook.

Subscriptions debit a [mandate](recurring-payments.md), so they work with the same providers and need the
same provider set-up: Razorpay, Cashfree, PhonePe, Stripe, Adyen and the sandbox. Like mandates, they have **not been
tested with real provider accounts yet**.

API keys need the scopes `mandates:read` and `mandates:write`. In the dashboard, open **Subscriptions**.

## 1. Create a plan

```http
POST /v1/plans
Idempotency-Key: ...
{ "name": "Gold", "amount": 49900, "currency": "INR", "frequency": "monthly", "trial_days": 14 }
```

`frequency` is `daily`, `weekly`, `monthly`, `quarterly`, `half_yearly` or `yearly` (see [daily plans](#daily-plans)).
The price and frequency never
change, because customers approved them. To raise a price, create a new plan and close the old one with
`PATCH /v1/plans/{id}` and `{"active": false}`. Existing subscriptions continue.

## 2. Subscribe a customer

```http
POST /v1/subscriptions
Idempotency-Key: ...
{
  "customer_id": "cus_01JD...",
  "plan_id": "plan_01JD...",
  "method": { "type": "upi" },
  "return_url": "https://merchant.example/subscribed"
}
```

Send the customer to `checkout_url` to approve. The subscription is `incomplete` until then, and is
cancelled if nobody approves within 30 days. The link works all that time: a customer who declines by
mistake, or comes back after the provider's page has ended, can start again.

- `mandate_id` instead of `method` uses a mandate the customer already approved. A mandate can have only
  one running subscription.
- `max_amount` is the limit the customer approves. Set it above the price if you may move them to a
  dearer plan later.
- `start_at` is the first billing date. Without it, billing starts on approval, after the trial days.
- `total_cycles` ends the subscription after that many periods.
- `transfers` sends a share of every payment on to [recipients](transfers.md#payment-pages-and-subscriptions), such as
  the seller whose product the customer subscribed to.
- `notify_customer` e-mails the customer the approval link, the start, failed payments and their cancellation. Live mode only, with
  [e-mail configured](../reference/configuration.md), and at most 500 an hour for each account. With a [message endpoint](customer-messages.md) these
  notices also go to the customer's phone by SMS or WhatsApp, for the kinds the endpoint asks for.

## 3. Give access

Give access on `subscription_charge.paid`, up to its `period_end`. A debit takes time: UPI and Indian card
debits about a day, SEPA about 5 working days. So the first UPI payment arrives about a day after approval.

| Status | Meaning |
|---|---|
| `incomplete` | Waiting for the customer's approval |
| `active` | Billed on schedule |
| `past_due` | A debit failed and will be tried again |
| `unpaid` | The last try failed. Nothing more is billed until you act |
| `paused` | `pause_reason` says who paused it: you, or the customer or bank (`mandate`) |
| `cancelled`, `completed` | Ended |

## Billing dates

Billing dates are counted from the first one, in your account's time zone. A subscription of the 31st is
billed on the last day of shorter months.

UPI allows one successful debit in each calendar week, month or quarter, and none on its last day. PayMesh
moves UPI billing dates that fall on a last day: the first one a day later, the others a day earlier.

After an outage, PayMesh bills only the period that is running, not the ones it missed.

## Daily plans

A daily plan, such as a milk or meal delivery, bills every day at the hour the subscription started, in your
account's time zone (the same hour after a clock change).

- **UPI:** the customer approves an `as_presented` mandate ("when payment is due" at their bank), not a daily
  one. A daily UPI AutoPay mandate allows one debit per bank day, and the customer is told of every debit a day
  before, so each debit would land in the next day's cycle and that day's own debit would fail. A subscription
  with `mandate_id` and a daily plan needs such an `as_presented` mandate (a card mandate works too); a daily UPI
  mandate is refused.
- **Cards:** the mandate is daily. Razorpay does not take daily card mandates; use Stripe, Adyen or UPI there.
- **Failed payments** are tried again once, 6 hours later, the same day. If that fails too, the subscription
  becomes `unpaid`, so a customer who stopped paying is not debited every day. The e-mail and message say at what time
  the retry happens.
- **Access:** a UPI debit takes about a day, so the payment for a day often arrives after that day. Deliver on
  schedule while the subscription is `active` or `past_due`, and stop when it becomes `unpaid`.
- **Invoices:** every paid day gets its own [invoice](invoices.md). The charge line reads "Milk (12 Jan 2027)".
- **Revenue metrics** count a daily price as 365/12 of it a month.

## Failed payments

A failed debit is tried again after 1, 2 and 3 more days (weekly plans: 1, 1 and 2; daily plans: once, after 6 hours), but never on or after the
next billing date. Failures that cannot get better, such as an expired card, are not tried again. If a retry is
overdue when the next period begins, after an outage or a pause, the charge becomes `unpaid` instead:
customers are never debited for two periods at once.

The customer can also pay the failed charge themselves, with any payment method and any of your
providers. Send them its `pay_url`: it is in `subscription_charge.failed`, in the list of charges, in the
dashboard (**Copy payment link**) and in the e-mail of `notify_customer`. When they pay, the charge becomes
`paid` and billing continues. The mandate stays as it is, so the next period is debited as usual. Retries wait while the
customer is paying.

`pay_url` is missing while a payment would be wrong: during a debit, when a result is not known, and once the
charge is paid or void or the subscription has ended.

When the subscription is `unpaid`, choose one:

- Send the customer the `pay_url`.
- `POST /v1/subscriptions/{id}/charges/{charge_id}/retry` debits again.
- `POST /v1/subscriptions/{id}/charges/{charge_id}/void` gives the charge up. Use it too when the
  customer paid another way.

## No double charges

- Each period has one charge, and each debit an order ID that is stored before it is sent and used only
  once. A crash or a second worker cannot send it again.
- A debit whose result is unknown is never repeated automatically. If the money arrives later, the
  charge becomes `paid`. You cannot retry such a charge either: check it at the provider, and void it
  if you settle it another way. After about a week without an answer, its charge becomes `unpaid` with
  `outcome_uncertain`.
- A charge is never debited while the customer is paying it, and the other way round. Retry and void
  are refused meanwhile.
- A provider can report a failure and still take the money later. If the charge was paid again by then,
  you get `subscription_charge.duplicate_payment`: refund the payment in `duplicate_payment_id`.
- Before a retry, PayMesh closes the provider page on which the customer's own payment was declined.
  Only Stripe and Cashfree allow this. At the others the customer could still pay on that page, which
  is also reported as a duplicate.

## The customer's page

Every subscription has a `manage_url`. The customer sees their plan, the next payment and past payments
there. They can approve, pay a failed payment, cancel, and take their own cancellation back. Link to it from your
website, or copy it in the dashboard. With `notify_customer` it is in the e-mails for the start, a failed payment and
a cancellation.

- Cancelling keeps the period they paid for. During a trial, or when a payment has failed, the
  subscription ends at once and the payment is not tried again. `cancellation_reason` is
  `requested_by_customer`.
- Anyone with the link can cancel, so send it only to the customer. The API returns it only to keys and
  users with `mandates:write`. It shows no name, e-mail or card data.
- To handle cancellations yourself, switch them off in **Settings**, or with `subscription_self_cancel`. Many
  countries require an easy way to cancel. **[Legal review]**

## Change, pause, cancel

- **Change** (`PATCH /v1/subscriptions/{id}`): a new plan applies from the next billing date. It needs the
  same currency and a price the mandate allows. To charge or credit the rest of the running period too, see
  [Change with proration](#change-with-proration). For a plan of another frequency, see
  [Change the frequency](#change-the-frequency).
- **Mandate** (`POST .../mandate_change`): moves the subscription to another mandate. See
  [Change the mandate](#change-the-mandate).
- **Split** (`PATCH` with `transfers`): replaces the [split plan](transfers.md#payment-pages-and-subscriptions) for
  payments that start from now on; `null` ends it.
- **Pause** and **resume** (`POST .../pause`, `POST .../resume`): periods that start while you paused are not
  billed later. If the customer paused in their UPI app, only they can resume; the running period is
  then billed.
- **Cancel** (`POST .../cancel`): now, or with `{"at_period_end": true}` on the next billing date. Nothing
  is refunded. `PATCH` with `{"cancel_at_period_end": false}` takes a planned cancellation back. If the customer had cancelled, `notify_customer` tells them. A mandate made for the subscription is revoked; one you gave as `mandate_id` is not.
- The subscription also ends when its mandate is revoked or expires, and when the customer is deleted.

### Change with proration

Add `"proration": "next_payment"` to a change of `plan_id`. The unused time of the running period is
credited, and the rest of the period is charged at the new price. A mandate allows one debit a period, so
the difference waits for the next payment. Gold costs 49900 a month; 15 of 31 days are left when the
customer moves to Platinum at 80000:

```http
GET /v1/subscriptions/{id}/plan_change_preview?plan_id=plan_01JE...
```

```json
{
  "object": "plan_change_preview",
  "plan_id": "plan_01JE...",
  "proration": [
    { "description": "Unused time on Gold (27 Jan – 10 Feb 2027)", "amount": -24145 },
    { "description": "Remaining time on Platinum (27 Jan – 10 Feb 2027)", "amount": 38710 }
  ],
  "proration_amount": 14565,
  "next_payment_amount": 94565,
  "currency": "INR",
  "next_billing_at": "2027-02-11T00:00:00+05:30"
}
```

The preview changes nothing. To make the change:

```http
PATCH /v1/subscriptions/{id}
Idempotency-Key: ...
{ "plan_id": "plan_01JE...", "proration": "next_payment" }
```

- Until the next payment, the subscription shows the difference in `pending_amount` and `pending_lines`.
  The charge of that payment lists its parts in `lines`; they add up to its `amount`.
- The mandate must allow the next payment, 94565 here. Set `max_amount` high enough when you subscribe.
- A move to a cheaper plan gives a credit. A credit larger than a payment pays it: the charge is `paid`
  with `amount` 0 and no `payment_id`, and the rest carries over to the next payment.
- Without `proration`, or with `"none"`, the new price simply applies from the next payment.
- Refused when the mandate debits a fixed amount. Nothing is prorated during a trial.
- Cancelled at the end of the period with a difference still owed: the next payment never comes, so the
  difference alone is debited on the last day, as a last charge. The subscription ends once that charge is
  settled, and until then nothing can be changed, paused or taken back. A customer who cancels on their
  page is told the amount. A credit left when the subscription ends can be
  [refunded](#refund-a-credit).

### Change the frequency

A plan of another frequency, such as yearly instead of monthly, starts a new schedule on the next billing
date:

```http
PATCH /v1/subscriptions/{id}
Idempotency-Key: ...
{ "plan_id": "plan_01JE..." }
```

- The running period keeps the dates and price it was paid for. The first payment of the new plan is on the
  next billing date, and the periods after it follow the new frequency from that date.
- Nothing is prorated: `proration: next_payment` is refused. `plan_change_preview` shows the new `frequency`.
  Until the first period of the new schedule is billed, later plan changes cannot be prorated either: the
  running period was paid at the old frequency's price.
- The mandate must allow the new frequency: a monthly mandate allows monthly, quarterly, half-yearly and
  yearly payments, not weekly or daily ones. For those, first
  [move the subscription to another mandate](#change-the-mandate), for daily UPI payments an `as_presented` one.
- Only for an `active` or `past_due` subscription with no cancellation planned. `total_cycles` counts the
  payments of both plans.
- With `notify_customer`, the customer is told the new price and how often it is paid.

### Change the mandate

The customer changes bank account, card or UPI app, or the mandate is about to end. Ask them for a new
mandate:

```http
POST /v1/subscriptions/{id}/mandate_change
Idempotency-Key: ...
{ "method": { "type": "upi" }, "max_amount": 100000 }
```

The subscription returns `pending_mandate` with the new mandate's `id`, `approve_by` and, for one
subscription, the `checkout_url` to send the customer. With `notify_customer`, PayMesh e-mails it.

- Until the customer approves, the subscription goes on debiting its current mandate. Once the new mandate
  is active, it is debited from the next debit on, and a mandate made for the subscription is revoked
  (three days later when a debit on it may still be taken). A mandate you gave as `mandate_id` is not.
- The customer has 7 days to approve. After that, or with `POST .../mandate_change/cancel`, the change is
  dropped and the new mandate withdrawn. A new request replaces a waiting one.
- If the current mandate ends while the change waits, the subscription is paused (`pause_reason`
  `mandate`) instead of ending, and continues once the customer approves. It ends if they do not.
- With `{"mandate_id": "mdt_..."}` instead of `method`, an existing mandate of the same customer is used:
  at once when it is active, otherwise once the customer approves it. It must allow the subscription's
  amount and frequency, and not be another subscription's.
- A subscription that is still `incomplete` cannot change its mandate: cancel it and create a new one.

### Refund a credit

A credit pays the next payments while the subscription lives. When it is cancelled or completed with a
credit left, `refundable_credit` shows it, and it can be paid back to the customer:

```http
POST /v1/subscriptions/{id}/refund_credit
Idempotency-Key: ...
{ "amount": 10000 }
```

- Without `amount`, all of `refundable_credit` is refunded. The paid charges are refunded newest first, each
  as far as it can be: a payment already refunded, charged back or past the provider's refund window is
  skipped. The answer lists the refunds and what is still left.
- Needs `refunds:write`. The refunds count toward the key's or the user's refund limits and, in live, toward the
  amount above which the dashboard asks for the password again. Each carries `metadata.subscription_id`.
- A refund that fails, is cancelled or is reversed gives its part of the credit back to `refundable_credit`.
- In the dashboard, an ended subscription with a credit shows **Refund credit**.

## Coupons

A coupon takes a percentage or a fixed amount off the plan's price, for the next payment (`once`), for a number of
payments (`repeating`) or for all of them (`forever`):

```http
POST /v1/coupons
Idempotency-Key: ...
{ "code": "WELCOME10", "name": "Welcome", "percent_off": 1000, "duration": "repeating", "duration_periods": 3 }
```

`percent_off` is in basis points: 1000 is 10%. Or give `amount_off` with its `currency`, such as
`"amount_off": 10000, "currency": "INR"`. The terms never change, because subscriptions were sold with them. In the dashboard,
open **Subscriptions**, then **Coupons**.

- **Give** a coupon with `"coupon"` in `POST /v1/subscriptions`, or later with `PATCH /v1/subscriptions/{id}`. Use its
  id or its `code` (any case). A new coupon replaces the current one, from the next payment.
- **Remove** it with `PATCH /v1/subscriptions/{id}` and `{"coupon": null}`.
- The subscription shows `coupon_id` and `coupon_periods_left`, the payments it still reduces (absent: all). Both
  disappear after the last one. A payment counts when it is made, even if it is never paid in the end.
- **E-mails** to the customer quote the plan's price and, when the coupon or a credit changes it, the amount of
  the next payment.
- **On payments** the charge's `lines` have `Discount: Welcome` with a negative amount after the plan line. The
  discount is never more than the price, and does not apply to [proration](#change-with-proration) lines. The
  plan change preview includes it. The customer's page shows it. A prorated change credits the unused time at
  what the period was paid at, after its discount: a period that a coupon made free gives no credit.
- **On invoices** there are no negative lines: the discount is shared out over the other lines, and the note says so.
- **Limits:** `max_redemptions` is how many subscriptions can take it, `redeem_by` the last moment. Every time a
  coupon is given counts; removing it gives nothing back. `PATCH /v1/coupons/{id}`
  with `{"active": false}` stops new redemptions; subscriptions that have it keep it.
- Refused when the mandate debits a fixed amount, for an `amount_off` in another currency, and when the
  subscription has that coupon already.
- A subscription that ends before it is first billed (never approved, or cancelled in its trial) gives its coupon's use back.
- **Where it can be used:** `applies_to` lists `subscriptions` (the default) and `payment_pages`, where customers type
  the code on [payment pages](payment-pages.md#discount-codes) that accept codes. A coupon for payment pages needs a
  `code`. `PATCH /v1/coupons/{id}` can change `applies_to`; a coupon without `subscriptions` is refused on
  subscriptions. `max_redemptions` counts both: a use held by a payment running on a payment page is not given
  to a subscription.

## Revenue metrics

`GET /v1/admin/analytics/subscriptions` gives your monthly recurring revenue (MRR) and how it moved, per
month, week or day in your account's time zone. In the dashboard, open **Subscriptions**, then **Revenue**.

```http
GET /v1/admin/analytics/subscriptions?interval=month&currency=INR&from=2027-01-01T00:00:00%2B05:30
```

- **What counts.** A subscription counts from its first billed period (not during a trial or before the
  customer approved it) while it is `active` or `past_due`, at the price of its next payment after its coupon's
  discount, normalised to a month: weekly × 52 ÷ 12, quarterly ÷ 3, half-yearly ÷ 6, yearly ÷ 12. Prorated
  differences are one-off payments and do not count. `current` has MRR, ARR (MRR × 12), the subscriptions that
  count, their customers and ARPU (MRR per customer).
- **Movements.** Every change is one movement, with its subscription:

  | Kind | When |
  |---|---|
  | `new` | It counts for the first time (a subscription paused or unpaid at the upgrade also counts as `new` when it comes back) |
  | `expansion` | Its MRR goes up: a dearer plan, or a coupon that ended |
  | `contraction` | Its MRR goes down: a cheaper plan, or a coupon |
  | `churn` | It stops counting: cancelled, completed, unpaid or paused, or a 100 % coupon makes its next payments free |
  | `reactivation` | It counts again after a churn: resumed, or paid after it was unpaid |

  A cancellation at the end of the period churns when the period ends. List the movements with
  `GET /v1/admin/analytics/subscriptions/movements` (filters `kind`, `subscription_id`, `currency`, `from`, `to`).
- **Per period:** MRR at its start and end, the five movements (contraction and churn negative), net new MRR,
  subscriptions at start and end, how many started and stopped counting, the subscription churn rate (stopped ÷
  at start) and the revenue churn rate ((churn + contraction) ÷ MRR at start), as fractions: 0.05 is 5 %.
- **One currency at a time**, the account's default unless you ask for another. Amounts are never converted.
- **History starts with the upgrade** that added these metrics (migration 0040): subscriptions that counted then
  start with one `new` movement at their first charge, at the price they have then. Earlier plan changes,
  pauses and cancellations are not known.

You need the `analytics:read` scope.

## Not possible yet

- Taking the first payment together with the approval. The providers do not document it well enough to do
  it safely.
- A UPI retry late in a month can use up the next month's debit. To avoid this, use an `as_presented`
  mandate with `mandate_id`.

## Test it

With a sandbox connection in test mode, open `checkout_url` and approve. Then
`POST /v1/subscriptions/{id}/bill_now` bills the next period, or the next retry, without waiting. It works in
test mode only.

To test a failed payment, use a plan price that ends in `17`, such as `49917`: every debit is declined, and the
customer can pay by card through `pay_url`. A price that ends in `01` is declined there too. Set `max_amount` to
a round amount above the price, because the same endings apply to the approval.
