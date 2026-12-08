# Payouts

A captured payment is not yet money in your bank: the provider collects payments and sends them
later, in one payout (also called a settlement), minus fees and refunds. **Payouts** in the dashboard
shows what was sent, what is on the way, and which payments are in no payout yet. PayMesh only reads
this. It never moves the money.

## Where the data comes from

| Provider | How |
|---|---|
| Razorpay, Cashfree, PayU | Automatic |
| Stripe | Automatic. Stripe names the payments only for automatic payouts, not for manual ones |
| Adyen | Upload its settlement details report |
| PhonePe | Upload its report as a CSV file in the [layout below](#csv-layout) |
| Sandbox | Simulated: one payout per day and currency, on the way until the day (UTC) ends |

Automatic means every morning for the day before, with the daily reconciliation run (06:00 in your
time zone; tenant setting `reconciliation_local_time`). Each run also looks 7 days back for payouts
that have changed. To read payouts now, start a run under **Reconciliation**.

None of this has been tested with a real provider account yet. Compare the first payouts with the
provider's dashboard.

## Check your bank account

PayMesh cannot see your bank account. Open a payout, look for its amount and bank reference (UTR) in
your bank statement, then choose **Mark as received** or **Mark as missing**. Owners, admins and
finance users can do this. Over the API:

```bash
curl https://pay.example.com/v1/admin/settlements/stl_.../bank_check \
  -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" \
  -H "Content-Type: application/json" \
  -d '{"status": "received", "note": "Statement of 8 December"}'
```

`GET /v1/admin/settlements?bank_status=unconfirmed&state=paid` lists what is still to check.

## When something is wrong

- **A payout failed:** the [alert](alerts.md) `payout_failed` is sent. Check your bank details at the
  provider. A payout can still fail after it was shown as paid.
- **Payments are late:** they are in no payout after 7 days. Set the number of days your provider
  needs with `settlement_days` (1 to 364) in the connection's settings:

  ```bash
  curl -X PATCH https://pay.example.com/v1/admin/connections/conn_... \
    -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" \
    -H "Content-Type: application/json" \
    -d '{"settings": {"settlement_days": 3}}'
  ```

- **The amounts differ:** the reconciliation run shows which payment, refund or fee does not match.
  Small fee differences can be allowed with `recon_fee_tolerance` (minor units) and
  `recon_fee_tolerance_bps` (hundredths of a percent).

## Upload a report

Open **Reconciliation**, start a run, choose the connection and the file source, and select a file of
at most 1 MiB. The file must be text (CSV), not Excel.

**Adyen:** upload the settlement details report as it is. In the Customer Area, include the
connection's merchant account in the report. Rows of other accounts are refused.

### CSV layout

The first row names the columns. Order, upper case, spaces and `_` do not matter.

| Column | Content |
|---|---|
| `amount`, `currency` | Required. `2500.00` is rupees, `250000` is paise |
| `kind` | `payment` (default), `refund`, `chargeback`, `chargeback_reversal`, `fee`, `tax`, `adjustment` or `payout` |
| `reference` | The reference PayMesh sent to the provider (for PhonePe the merchant order ID) |
| `payment_id`, `refund_id` | The provider's IDs |
| `fee`, `tax`, `net` | In the same form as `amount` |
| `status` | The provider's word, such as `succeeded` |
| `settlement_id`, `utr`, `settled_at` | The payout the row belongs to |
| `occurred_at` | `2026-12-07` or `2026-12-07 14:30:00` (UTC) |

```csv
kind,reference,amount,currency,fee,tax,status,settlement_id,utr,settled_at
payment,att_01JDA6S4W5Y7Q8Z9X0V1B2N3M4,100.00,INR,2.00,0.36,succeeded,ST1,UTR123,2026-12-07
```

Without `payout` rows PayMesh adds up the rows of each `settlement_id`, so put all rows of a payout
into one file.
