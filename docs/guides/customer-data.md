# Customer data and privacy requests

PayMesh stores personal data about your customers so that payments, subscriptions and invoices work. You
decide why and for how long; PayMesh helps you answer your customers' requests about it, as India's Digital
Personal Data Protection Act and the GDPR give them the right to. **[Legal review]**: what you must answer, and
when, depends on your law and your contracts.

## What PayMesh stores

| Where | Personal data |
|---|---|
| Customer | name, e-mail, phone, your reference, tax number and address, metadata |
| Payments | the customer details sent with them, UPI ID, billing and shipping address, browser data, IP address |
| Checkout sessions, mandates | the customer details entered or sent |
| Invoices and credit notes | the buyer's name, tax number and address |
| Saved payment methods | card brand, last four digits and expiry; never card numbers |

Names, e-mail addresses, phone numbers, UPI IDs and addresses are encrypted in the database and masked in API
answers unless the caller asks with `expand[]=customer_pii` and has the `customers:read_pii` scope.

## A request to see their data

```http
POST /v1/customers/cus_01JD.../data_export
Idempotency-Key: ...
```

This queues an export (`objects` `["customer_data"]`, `format` `json`). When its `status` is `completed`,
`GET /v1/admin/exports/{id}/download` returns one JSON document with everything above, in clear: the customer,
their payments with the details given with them, refunds, disputes, checkout sessions (created for the customer
or paid by them), mandates with the UPI ID entered for them, subscriptions, invoices and credit notes, saved
payment methods (brand, last four digits, expiry; never the provider's token) and customer portal sessions.
Send the parts your law asks for to the customer.

Not in the document, though they may hold the customer's personal data: dispute evidence you submitted,
payment links' `customer_notify` contacts, the IP addresses in request logs, blocklist entries, webhook events
already sent to your endpoints, stored idempotent responses, provider webhooks received, and the audit log.
Look these up yourself where your law asks for them.

- You need both `exports:write` and `customers:read_pii`, to create the export and to download it. In the
  dashboard that is the owner, administrator and finance roles.
- The file expires with other exports (7 days). Creating and downloading it are audited
  (`customer.data_exported`, `export.downloaded`).
- Payment providers keep their own records of these payments; ask them for those. Payments made without the
  customer's id (with customer details inline, or on a [payment page](payment-pages.md)) are not found by it.

## A request to delete their data

`DELETE /v1/customers/{id}` erases the customer's personal data and keeps what accounting and disputes need. See
[deleting a customer](saved-methods.md#deleting-a-customer) for what is removed and what is not.

## Saved payment methods

Your system learns about saved methods through the events `payment_method.attached` (a method was saved for a
customer) and `payment_method.detached` (it was removed: by you, by the customer in the
[customer portal](customer-portal.md), or with the customer's erasure). Stop using a detached method's id; a
payment with it is refused. See [webhooks](webhooks.md).

## Retention

Personal data in payments and customers is kept until you erase it or the retention period of your
installation ends; see [self-hosting](self-hosting.md) and [known limitations](../operations/known-limitations.md#security-and-privacy).
