# Subscriptions

A **plan** is a price and how often it is billed. A **subscription** bills one customer for a plan:
PayMesh debits the customer on every billing date, tries failed debits again, and tells you by webhook.

Subscriptions debit a [mandate](recurring-payments.md), so they work with the same providers and need the
same provider set-up: Razorpay, Cashfree, Stripe and the sandbox. Like mandates, they have **not been
tested with real provider accounts yet**.

API keys need the scopes `mandates:read` and `mandates:write`. In the dashboard, open **Subscriptions**.

## 1. Create a plan

```http
POST /v1/plans
Idempotency-Key: ...
{ "name": "Gold", "amount": 49900, "currency": "INR", "frequency": "monthly", "trial_days": 14 }
```

`frequency` is `weekly`, `monthly`, `quarterly`, `half_yearly` or `yearly`. The price and frequency never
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
cancelled if nobody approves within 30 days.

- `mandate_id` instead of `method` uses a mandate the customer already approved. A mandate can have only
  one running subscription.
- `max_amount` is the limit the customer approves. Set it above the price if you may move them to a
  dearer plan later.
- `start_at` is the first billing date. Without it, billing starts on approval, after the trial days.
- `total_cycles` ends the subscription after that many periods.
- `notify_customer` e-mails the customer the approval link and failed payments. Live mode only, with
  [e-mail configured](../reference/configuration.md), and at most 500 an hour for each account.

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

## Failed payments

A failed debit is tried again after 1, 2 and 3 more days (weekly plans: 1, 1 and 2), but never on or after the
next billing date. Failures that cannot get better, such as an expired card, are not tried again.

When the subscription is `unpaid`, choose one:

- `POST /v1/subscriptions/{id}/charges/{charge_id}/retry` debits again.
- `POST /v1/subscriptions/{id}/charges/{charge_id}/void` gives the charge up. Use it too when the
  customer paid another way.

## No double charges

- Each period has one charge, and each debit an order ID that is stored before it is sent and used only
  once. A crash or a second worker cannot send it again.
- A debit whose result is unknown is never repeated automatically. If the money arrives later, the
  charge becomes `paid`. You cannot retry such a charge either: check it at the provider, and void it
  if you settle it another way.
- A provider can report a failure and still take the money later. If a retry was paid too, you get
  `subscription_charge.duplicate_payment`: refund the payment in `duplicate_payment_id`.

## Change, pause, cancel

- **Change** (`PATCH /v1/subscriptions/{id}`): a new plan applies from the next billing date. It needs the
  same currency and frequency, and a price the mandate allows.
- **Pause** and **resume** (`POST .../pause`, `POST .../resume`): periods that start while you paused are not
  billed later. If the customer paused in their UPI app, only they can resume; the running period is
  then billed.
- **Cancel** (`POST .../cancel`): now, or with `{"at_period_end": true}` on the next billing date. Nothing
  is refunded. A mandate made for the subscription is revoked; one you gave as `mandate_id` is not.
- The subscription also ends when its mandate is revoked or expires, and when the customer is deleted.

## Not possible yet

- Daily plans, partial periods (proration), coupons, taxes and invoices.
- Changing the frequency or the mandate: cancel, and create a new subscription with `start_at`.
- Taking the first payment together with the approval.
- A UPI retry late in a month can use up the next month's debit. To avoid this, use an `as_presented`
  mandate with `mandate_id`.

## Test it

With a sandbox connection in test mode, open `checkout_url` and approve. Then
`POST /v1/subscriptions/{id}/bill_now` bills the next period, or the next retry, without waiting. It works in
test mode only.
