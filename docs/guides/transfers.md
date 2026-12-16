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
| Sandbox (test mode) | Any account id. An id starting with `acc_fail` fails its transfers, `acc_slow` stays pending for a minute, `acc_poor` refuses reversals, to try each path. |

A [plugin](../reference/plugin-protocol.md) cannot make transfers yet.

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
- A payment with a refund cannot be transferred (providers refuse it). Transfer first, refund later if you must, and
  reverse the transfers you want back.

A good moment to transfer is when you receive `payment.succeeded`, or when the order is delivered.

## Statuses

| Status | Meaning |
|---|---|
| `creating` | The provider did not answer in time. PayMesh looks for the transfer at the provider by its id and **never sends it again**; if the provider never shows it within a day, it becomes `failed` (`failure_code: provider_unconfirmed`): check your provider's dashboard before transferring again. |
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

Refunding a payment with transfers takes the money from your own balance; the recipients keep theirs. Reverse the
transfers first if they should pay for the refund.

## Events

| Event | When |
|---|---|
| `transfer.processed` | A transfer reached its recipient. |
| `transfer.failed` | A transfer failed, or the provider never confirmed it. |
| `transfer.reversed` | Money was taken back from a transfer (all or part). |

## Permissions

| Action | Scope |
|---|---|
| Add, enable a recipient | `connections:write` (and the password again for dashboard users in live mode) |
| Disable or rename a recipient | `connections:write` |
| Transfer, reverse, hold, release | `payments:write` |
| Read recipients and transfers | `payments:read` |

Every recipient added or changed, transfer, reversal, hold and release is in the audit log.
