# Invoices

PayMesh can issue a tax invoice for every payment and a credit note for every refund. Customers
open them on a page they can print or save as PDF. The rules follow Indian GST: CGST and SGST
within your state, IGST to other states and abroad. Elsewhere, invoices show one tax, such as VAT.

**[Legal review]** You are responsible for your tax rates, codes and filings. PayMesh does not
generate e-invoices (IRN), which are required above INR 5 crore turnover, and does not file returns.

## 1. Set it up

Under **Settings → Invoices**, or with the account setting `invoicing`:

```http
PATCH /v1/admin/tenant
{ "settings": { "invoicing": {
    "automatic": true,
    "legal_name": "Asha Traders Pvt Ltd",
    "address": { "line1": "1 MG Road", "city": "Bengaluru", "state": "Karnataka", "postal_code": "560001", "country": "IN" },
    "tax_id": "29AAGCB7383J1Z4",
    "tax_rate": 1800,
    "code": "998314"
} } }
```

| Field | Meaning |
|---|---|
| `automatic` | Issue an invoice for every payment that succeeds. Without it, you issue them one by one. |
| `tax_id` | Your GSTIN (India) or tax number. Without one, invoices carry no tax and `tax_rate` must be 0. |
| `tax_rate` | In basis points: 1800 is 18%. **Prices include tax**: an 1,180.00 payment is 1,000.00 plus 180.00 tax. |
| `foreign_tax_rate` | For buyers in other countries. India: 0 for exports under a letter of undertaking. Default: `tax_rate`. |
| `code` | HSN or SAC code (India: required with a GSTIN). |
| `tax_name` | Outside India, what the tax is called, such as VAT. |
| `prefix`, `credit_prefix` | Up to 3 letters or digits. Default `INV` and `CN`. |
| `assume_home_state` | India: use your own state when the customer's is not known. See [drafts](#drafts). |
| `email` | E-mail live invoices and credit notes to customers. |
| `note` | Printed on every invoice. |

## 2. Numbers

Numbers are consecutive and never reused: `INV-2627-00001` is the first invoice of the financial
year 2026–27 (April to March). Outside India the year is the calendar year: `INV-2026-00001`. Test
and live mode count separately. Numbers are at most 16 characters until a year has a million documents.

An issued invoice never changes. A mistake is corrected with a credit note and a new invoice.

## 3. Who it is for

PayMesh takes the buyer from the customer (`name`, `tax_id`, `address`), else from the payment
(customer name and billing address). For India it then decides the place of supply:

1. The state in the buyer's GSTIN.
2. Goods (an HSN code that does not start with 99): the state of the shipping address.
3. The state of the billing or customer address. Another country: outside India (96).

Within your state the tax is CGST and SGST (UTGST in union territories without a legislature),
otherwise IGST.

## Drafts

Indian invoices for online services must show the customer's state. If it is not known, and
`assume_home_state` is off, the invoice waits as a **draft** (`draft_reason: buyer_state_unknown`).
Drafts have no number. Complete them in one of these ways:

- The customer opens the invoice link (`url`) and chooses their state. With `email`, they get the
  link by e-mail. They only fill in what PayMesh does not know. A customer who says they are outside
  India is taxed as at home: only you can make a sale an export. The GSTIN a customer enters is not
  verified: check it before you rely on it.
- You issue it in the dashboard, or with `POST /v1/payments/{id}/invoice` and `buyer.address.state`
  or `place_of_supply`.
- Avoid drafts: send `billing.state` with payments, or set customers' `address`.

From INR 50,000 an invoice to a buyer without a GSTIN also needs their name and address
(`buyer_details_required`). A draft of a payment that is refunded in full is deleted.

Invoicing cannot be removed once set up, because its numbers and credit notes go on. To stop new
invoices, set `automatic` to false.

## 4. One invoice at a time

```http
POST /v1/payments/{id}/invoice
Idempotency-Key: ...
{
  "buyer": { "name": "Ravi Kumar", "tax_id": "27AAPFU0939F1ZV", "address": { "line1": "4 Hill Rd", "state": "MH", "country": "IN" } },
  "lines": [
    { "description": "Book", "code": "4901", "amount": 10500, "tax_rate": 500 },
    { "description": "Course", "amount": 11800 }
  ],
  "note": "PO 1234"
}
```

All fields are optional. `lines` must add up to the amount captured; without them there is one line
with the payment's description. A line without `tax_rate` uses yours. The answer is `invoice_details_missing`
when the place of supply is still unknown (`param` says what is missing).

## 5. Credit notes

Every refund that goes through gets a credit note automatically, on the invoice's lines in proportion.
Together they never credit more than the payment's refunded amount. Money you returned outside PayMesh:

```http
POST /v1/invoices/{id}/credit_notes
{ "amount": 5000, "reason": "Goodwill" }
```

## 6. Read and file them

- `GET /v1/invoices?payment_id=…`, `GET /v1/invoices/{id}`. Buyer details are masked unless you send
  `expand[]=customer_pii` with the scope `customers:read_pii`. Only then is `url`, the customer's page, included:
  anyone with it sees the buyer's details. Events never carry it.
- Webhooks: `invoice.issued`, `credit_note.issued`.
- **Exports** of `invoices` list every issued document of the period, by when it was issued, with its
  taxes and place of supply, for your returns. Drafts are left out.
- The receipt page of a payment does not link to its invoice: receipt links go to every key that may read
  payments, to webhooks and to the customer portal, and the invoice shows the buyer's details. Send the invoice
  page from `GET /v1/invoices/{id}` with `expand[]=customer_pii`, or through portal links made by a key with
  `customers:read_pii`.

## Not possible yet

- E-invoices (IRN and QR code), e-way bills, cess, reverse charge, and supplies to SEZ units.
- Invoices in INR for payments in other currencies.
- Debit notes, and invoices for payments made before invoicing was turned on (issue those one by one).
- Taxes that do not split into one rate per line, such as US sales tax.
- A delivery address on goods invoices when it differs from the place of supply. **[Legal review]**
- A credit note of a refund that the provider reverses later stays: there are no debit notes.
