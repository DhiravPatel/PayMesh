# Virtual accounts

A virtual account is a bank account number with its IFSC, or a UPI ID, that PayMesh opens for you at your provider,
usually one per customer or per invoice. Your customer pays into it from their own bank, by NEFT, RTGS or IMPS, or by
UPI. You never ask "which customer sent this transfer?": each credit arrives as a payment of that account, with
`virtual_account_id` and the account's customer.

This suits large or regular payments that customers make from their bank rather than at a checkout: business
customers paying invoices, rent, school fees, wholesale orders.

In the dashboard, open **Virtual accounts**.

## Which providers open them

| Provider | Receivers | Notes |
|---|---|---|
| Razorpay | bank account, UPI ID, INR | Smart Collect, which Razorpay calls Customer Identifiers. Razorpay turns it on for an account on request; until then accounts fail with Razorpay's error. An expiry must be at least 15 minutes ahead. Razorpay closes an account unused for 90 days. |
| Sandbox (test mode) | bank account, UPI ID, INR | Credit an account with **Simulate a transfer**, or `POST /v1/virtual_accounts/{id}/test_transfer`. |

A [plugin](../reference/plugin-protocol.md) cannot open virtual accounts yet.

## Open an account

```http
POST /v1/virtual_accounts
Idempotency-Key: ...
{
  "receivers": ["bank_account", "vpa"],
  "customer_id": "cus_01J...",
  "name": "Acme Traders",
  "reference": "ACME-2026"
}
```

| Field | Meaning |
|---|---|
| `receivers` | `bank_account` (the default): an account number with IFSC; `vpa`: a UPI ID; or both. |
| `customer_id` | The customer the account is for; its credits belong to them. |
| `name` | Up to 40 characters, your label. |
| `description` | Your note, copied to each credit. |
| `reference` | Your reference, unique in the account and mode. Each credit's `order_id` is `<reference>/<provider payment id>`. |
| `connection_id` | The connection to open it at. By default the first active one, in routing order, whose provider opens accounts. |
| `expires_at` | When the account closes. Without it the account stays open until you close it (or the provider closes it unused). |
| `metadata` | Your key-value pairs. |

The answer has what you give your customer:

```json
"bank_account": {
  "account_number": "1112220061746877",
  "ifsc": "RATN0VAAPIS",
  "bank_name": "RBL Bank",
  "beneficiary_name": "Acme Traders"
},
"vpa": "rpy.payto00000468657501@icici"
```

These are not secret: put them on the invoice. `status` is `active` once the provider opened the account. When the
provider did not answer in time it is `creating` for a minute or two: PayMesh then looks the account up at the
provider before asking again, so it is never opened twice. `failed` means the provider refused it.

## Credits

Each credit is a payment with `virtual_account_id`:

- a bank transfer has `payment_method.type` `bank_transfer` and `payment_method.details.bank_transfer` with the
  `mode` (`NEFT`, `RTGS` or `IMPS`), and, when the payer's bank sent them, the last four digits of the payer's account
  (`payer_account_last4`) and its IFSC (`payer_ifsc`); the transfer's UTR is on the attempt;
- a payment to the UPI ID is a `upi` payment with the payer's masked UPI ID.

Payments, events and the API never carry the payer's name or full account number. (The provider's webhook as received
is kept encrypted for a while, like every provider webhook, until inbound-payload retention (`PAYMESH_INBOUND_PAYLOAD_RETENTION`, see [configuration](../reference/configuration.md)) removes it.) Credits go through `payment.created` and
`payment.succeeded` like any payment, and you refund, reconcile and analyse them the same way.

```http
GET /v1/payments?virtual_account_id=vacc_01J...
```

On the account, `payments_count` and `amount_received` add them up (before refunds). Customers may pay any amount,
in parts or in one go: match the credits to what they owe on your side.

PayMesh records each credit once, whether it hears of it by the provider's webhook or by listing the account's
credits, which it does every 15 minutes for accounts that are new or received money in the last day, and every 6
hours for the others. A credit whose webhook was lost therefore appears within those times.

## Close an account

```http
POST /v1/virtual_accounts/{id}/close
```

The account takes no more money; the provider returns later transfers to the payer. Accounts also close at
`expires_at` (`close_reason: expired`), and when the provider closes them unused (`close_reason: idle`), which PayMesh
notices when it next lists the account. PayMesh keeps listing a closed account's credits for 30 more minutes.

## Events

| Event | When |
|---|---|
| `virtual_account.created` | The provider opened the account; it takes money. |
| `virtual_account.closed` | You closed it, it expired, or the provider closed it unused. |

Credits send the usual payment events.

## Permissions

Like payment links: opening and closing accounts needs `payments:write` or `payment_links:write`; reading them
`payments:read` or `payment_links:read`. Each account opened and closed is in the audit log.

## Test mode

Open an account in test mode on the sandbox connection, then send it money:

```http
POST /v1/virtual_accounts/{id}/test_transfer
{ "amount": 2500000, "mode": "RTGS" }
```

`mode` is `NEFT` (the default), `RTGS`, `IMPS`, or `UPI` for an account with a UPI ID. The sandbox sends its signed
webhook through the same pipeline as a provider. Sandbox account numbers do not exist at any bank.
