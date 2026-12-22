# Bulk payment links and refunds

A batch makes up to 1,000 payment links, or refunds up to 1,000 payments, from one request or one spreadsheet. PayMesh
checks every row first, then makes them one after the other in the background.

In the dashboard, use **Bulk create** on the payment links page or **Bulk refund** on the refunds page, and upload a
CSV file. You see every row, and any mistake in it, before anything is made.

## Create a batch

```http
POST /v1/batches
Idempotency-Key: ...
{
  "type": "refunds",
  "name": "Cancelled show, 12 June",
  "rows": [
    { "payment_id": "pay_01J...", "refund_reference": "show-12-06-001", "reason": "order_cancelled" },
    { "order_id": "ORD-1042", "amount": 50000, "refund_reference": "show-12-06-002" }
  ]
}
```

| `type` | Each row |
|---|---|
| `payment_links` | What `POST /v1/payment_links` takes: see [payment links](payment-links.md). |
| `refunds` | `payment_id`, or the `order_id` of the paid order; `amount` (without it, everything that can still be refunded); `currency`, to make the row fail if the payment is in another one; `reason`, `speed`, `refund_reference`, `metadata` and `reverse_transfers` as for [refunds](refunds.md). |

When a row has a mistake, nothing is created: the answer is `400`, and `error.details.rows` lists the first 50
mistakes with their row numbers. The same link `reference` or `refund_reference` in two rows is a mistake, and so is a
payment that one row refunds whole and another row also names.

The request may be at most 256 KiB. Split longer lists into several batches.

> **Put a `refund_reference` in every row of refunds.** It is unique among your refunds, so sending the same file
> again by mistake refunds nothing twice. Without one, a row that refunds a *part* of a payment would refund that part
> again.

## Follow it

`GET /v1/batches/{id}` shows how many rows are `pending`, `created`, `failed` and `skipped`, and
`GET /v1/batches/{id}/rows` what each row made (`object_id`, and the `url` of a payment link) or why it was not made
(`error`). A failed row does not stop the others.

| Status | Meaning |
|---|---|
| `pending`, `running` | Rows are being made. `wait_until` and `wait_reason` say when it waits for a limit. |
| `completed` | Every row was tried; the event `batch.completed` was sent. |
| `cancelled` | You cancelled it, or PayMesh stopped it (`error` says why). Rows not made yet were skipped; what was made stays. |

A `created` refund exists but may still fail at the provider: follow it like any refund. Its row shows the
amount, currency and payment refunded, also when you gave only an `order_id` or no currency.

Each row is made exactly once, also when a server stops in the middle or two of them work on the same batch.

## Whose permission it uses

A batch needs the scopes of what it makes: `payment_links:write` (or `payments:write`), or `refunds:write`. It runs
with the permission of the API key or member who created it, checked again while it runs:

- a key's daily refund limit, or a member's refund limit, applies to each refund; rows beyond it fail;
- if the key is revoked or expires, or the member leaves or loses the permission, the batch stops. A batch of a key
  rolled with an overlap (a routine rotation) carries on with the new key, also after the overlap, and its refunds
  count towards the new key's limit; revoking the new key stops it. Rolling with no overlap, which is how a leaked
  key is replaced, or revoking the old key, stops the old key's batches;
- rows with a [split plan](transfers.md#split-automatically-split-plans) (`transfers`) or `reverse_transfers` also need
  `payments:write`: the batch is refused without it, and such rows fail if the creator lost it meanwhile;
- when your account asks for the password again before large refunds in live mode, it always does so for a batch of
  refunds.

## Limits

- Links e-mailed to customers count towards the 500 an hour of your account. A batch that reaches it waits and goes
  on by itself, so 1,000 e-mailed links take about two hours.
- Four rows of a batch are made at once. A refund takes as long as your provider does, usually under a second, so
  1,000 refunds take a few minutes. Rows that refund the same payment, or name the same `order_id`, are made one
  after another in row order, so which of them still fits never depends on timing. A key's or member's daily refund
  limit counts every row, also those made at once.
- The creator's permission is checked again before each row. When the key is revoked, the member removed or the
  account suspended, no further row starts; the rows already being made (at most four) finish, as API requests already
  under way do.
- On each server, batches together make at most a quarter of `PAYMESH_DATABASE_MAX_CONNS` rows at once, so they never
  take the database connections payments need.
- Two batches of an account (and mode) run at once; further ones wait their turn, and do not keep other accounts'
  batches waiting.
