# Analytics

PayMesh answers two kinds of question from your records.

- **How is my business doing?** Revenue, refunds, disputes, customers, payment methods and where payments are
  lost. These analytics read your payments, refunds, disputes, checkout sessions and payment links directly, so
  their figures are exact.
- **How are my providers doing?** Success rate, latency and estimated fees per connection and method. These come
  from rollups of payment attempts: `summary` and `timeseries`, and the [routing guide](routing-rules.md) explains
  how to use them. Subscription revenue (MRR and its movements) is in the [subscriptions guide](subscriptions.md).

Every endpoint needs the `analytics:read` scope. All roles have it, so the dashboard's **Analytics** page shows the
same figures to everyone on the team.

All of these figures are PayMesh records, not bank settlement. They match your bank only once a reconciliation has
run ([payouts](payouts.md)).

## Ranges, days and currencies

The rules below apply to all four endpoints:

- **Range.** `from` and `to` are RFC 3339 timestamps or unix seconds. The default is the last 30 days, and a range
  covers at most 366 days.
- **When things count.** Payments count by when they were created, refunds by when they were made, and disputes by
  when they were opened. Days, weeks and hours are in your account's time zone (set in Settings). Weeks start on
  Monday.
- **Currency.** Amounts are in minor units and in one currency at a time. The default is your account's currency;
  choose another with `currency`. Amounts in different currencies are never added up. The funnel is the exception:
  it counts payments of every currency.

## Revenue

`GET /v1/admin/analytics/revenue?interval=day|week|month`

The response holds the totals of the range (`current`), the totals of the period of the same length just before it
(`previous`), how they changed (`change`), and one entry per day, week or month (`periods`, at most 400).

| Figure | What it is |
|---|---|
| `gross_volume` | The captured amount of succeeded payments. |
| `average_order_value` | `gross_volume / succeeded`, rounded down. |
| `success_rate` | Succeeded payments out of those that reached a provider and ended. Payments blocked for review or rejected before routing do not count. |
| `refunded_amount`, `refund_rate` | Refunds that succeeded, and their share of the gross volume. Pending refunds are not included until they succeed. |
| `disputes`, `dispute_rate` | Disputes opened (not warnings), as a share of succeeded payments. |
| `disputes_lost_amount` | The amount of those disputes that were lost or accepted. |
| `net_volume` | `gross_volume − refunded_amount − disputes_lost_amount`. |
| `fees_reported` | Fees and taxes your providers reported on the successes. Not every provider reports them. |
| `estimated_fees` | Fees computed from your connections' fee schedules, counted by the whole days on which attempts ended. |
| `customers` | Distinct customers with a succeeded payment. |

The `change` object gives fractions for amounts and counts: 0.12 means 12 % more than the period before, and the
value is `null` when the period before had none. For rates it gives the difference, so 0.02 means two percentage
points higher.

```sh
curl -s "https://pay.example.com/v1/admin/analytics/revenue?interval=week&from=2026-11-01T00:00:00%2B05:30&to=2026-12-01T00:00:00%2B05:30" \
  -H "Authorization: Bearer $PAYMESH_SECRET_KEY"
```

## Breakdowns

`GET /v1/admin/analytics/breakdown?dimension=…&limit=20`

This endpoint splits the range's payments by one dimension. Each row has the payments, succeeded and failed
counts, success rate, gross volume, failed amount, average order value, and its share of all payments and of the
gross volume.

| Dimension | Splits by |
|---|---|
| `method` | UPI, card, netbanking, wallet, EMI and so on. |
| `provider`, `connection` | The connection that took the payment. Connection rows carry its name and provider. |
| `source` | How the payment was made: `subscription` (a subscription's charge), `mandate` (another mandate execution), `payment_link`, `payment_page`, `checkout` (a checkout session), `saved_method` or `api`. |
| `channel` | `web`, `app`, `pos`, `api` or `recurring`, as you set it on the payment. |
| `card_network`, `card_type`, `card_country` | What the provider reported about the card. |
| `upi_app`, `bank`, `wallet` | What the provider reported about the UPI app, bank or wallet. |
| `failure_code`, `failure_category` | Failed payments only: your top failure reasons. |
| `hour_of_day`, `day_of_week`, `weekday_hour` | Local time. Hours are 0–23 and weekdays run from 1 (Monday) to 7 (Sunday). `weekday_hour` keys look like `5-19` (Friday, 19:00) and suit a heatmap. Every key is returned, in order. |

For the other dimensions, rows are sorted by payments. Everything past `limit` is summed into `other`. An empty key
means the provider reported nothing for that dimension, for example no card network on a UPI payment.

## Customers

`GET /v1/admin/analytics/customers?limit=10`

This endpoint describes who paid in the range:

- **Paying customers** had a succeeded payment in the range. Of these:
  - **new** customers paid for the first time;
  - **returning** customers had paid before;
  - **repeat** customers paid more than once in the range (`repeat_rate` is repeat / paying).
- **Per-customer figures** are `revenue_per_customer`, `payments_per_customer` and `average_lifetime_value`.
  Lifetime value counts everything a customer has paid to date in the currency.
- **Guest payments** are payments made without a customer. Their totals are separate from those of customers.
- **Top customers** are sorted by what they paid in the range, with their lifetime value and first and last payment.
  Names are encrypted and are not included; open the customer to see them.

## Funnel

`GET /v1/admin/analytics/funnel`

The funnel shows where payments are lost. Each step has a count and a rate relative to the first step.

- **Checkout sessions:** created → payment started → completed. `checkout_closed` counts the sessions that expired
  or were cancelled before any payment started.
- **Payments:** created → reached a provider → succeeded. Payments that reached a provider but did not succeed are
  counted as `failed`, `abandoned` (expired or cancelled) or `pending` (not ended yet).
- **Saved by retries.** `recovered_by_retry` counts succeeded payments that needed more than one attempt (a failover
  or a reattempt). That is money a single provider would have lost.
- **Payment links:** created → paid (in part or whole) → completed.

## In the SDKs

| SDK | Calls |
|---|---|
| Node | `client.admin.analytics.revenue()`, `.breakdown()`, `.customers()`, `.funnel()` |
| Python | `client.admin.analytics.revenue(...)`, and the others likewise |
| Go, Java and PHP | The same four calls on the admin analytics service |

## Performance

These figures read the range's payments when you ask for them. They use the indexes PayMesh keeps on account and
creation time, and each request may run for at most 60 seconds. For a year of a large account, prefer `month`
intervals and cache the result on your side.

To receive these figures by e-mail every day, week or month, schedule a [report](reports.md).
