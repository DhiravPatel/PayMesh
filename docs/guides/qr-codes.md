# UPI QR codes

A UPI QR code lets customers pay you by scanning it with any UPI app (Google Pay, PhonePe, Paytm, their bank's
app). Print it at the counter, put it on an invoice or a delivery slip, or show it on a screen. No checkout and no
code on your side: the customer starts the payment in their app, and each payment appears in PayMesh like any other,
with `qr_code_id`.

- A **multiple-use** code takes any number of payments until you close it: a counter, a donation box, a stall.
  The customer types the amount, or you fix it (a parking fee).
- A **single-use** code takes one payment of a fixed amount and then closes: one invoice, one delivery.

In the dashboard, open **QR codes**.

## Which providers make them

| Provider | Codes | Notes |
|---|---|---|
| Razorpay | single and multiple use, INR | Razorpay turns QR codes on for an account on request: ask their support. Until then codes fail with Razorpay's error. A single-use code stays open 15 minutes to 2 hours. |
| Sandbox (test mode) | single and multiple use, INR | Pay a code with **Simulate a payment**, or `POST /v1/qr_codes/{id}/test_payment`. |

The other providers' APIs make codes only for one payment of a checkout (the UPI QR method of a payment), not codes
you print. A [plugin](../reference/plugin-protocol.md) cannot make QR codes yet.

The connection needs UPI enabled. Without `connection_id` PayMesh takes the first active connection, in routing
order, whose provider makes codes.

## Make a code

```http
POST /v1/qr_codes
Idempotency-Key: ...
{
  "usage": "multiple_use",
  "currency": "INR",
  "name": "Counter 1",
  "reference": "COUNTER-1"
}
```

| Field | Meaning |
|---|---|
| `usage` | `multiple_use` (the default) or `single_use`. |
| `amount` | A fixed amount in paise. Needed for `single_use`; without it customers type the amount. |
| `name` | Up to 40 characters, shown on the code or in the customer's app where the provider supports it. |
| `description` | Your note, copied to each payment. |
| `reference` | Your reference, unique in the account and mode. Each payment's `order_id` is `<reference>/<provider payment id>`. |
| `customer_id` | The customer the code is for; its payments belong to them. |
| `connection_id` | The connection to make it at. |
| `expires_at` | When PayMesh closes the code. A `single_use` code closes after 24 hours by default, or sooner where the provider allows less (Razorpay: 2 hours). |
| `metadata` | Your key-value pairs. |

The answer is the code with its image:

- `svg`: an SVG image PayMesh draws from `upi_uri`, when the provider gives the code's text (the sandbox does);
- `image_url`: the provider's image of the code (Razorpay hosts one).

Print the image at least 3 cm wide. The dashboard shows and prints codes it can draw (`svg`); a Razorpay code's
image opens at Razorpay, where you print or save it. `status` is `active` once the provider made the code. When the provider did not
answer in time it is `creating` for a minute or two: PayMesh then looks the code up at the provider before asking
again, so it is never made twice. `failed` means the provider refused it; `failure_message` says what the provider
answered.

## Payments

Each payment made with a code is a payment with `qr_code_id`, `payment_method.type` `upi` and the payer's masked UPI
ID. It goes through `payment.created` and `payment.succeeded` like any payment, and you refund it, reconcile it and
see it in analytics the same way.

```http
GET /v1/payments?qr_code_id=qrc_01J...
```

On the code, `payments_count` and `amount_received` add them up (before refunds). PayMesh records each payment
once, whether it hears of it by the provider's webhook or by listing the code's payments, which it does every 15
minutes for codes that are new or were paid in the last day, and every 6 hours for the others. A payment whose
webhook was lost therefore appears within those times.

A single-use code closes with its payment (`close_reason: paid`).

## Close a code

```http
POST /v1/qr_codes/{id}/close
```

The code takes no more payments, also printed copies. Codes also close when `expires_at` passes
(`close_reason: expired`). PayMesh keeps listing a closed code's payments for 30 more minutes, so that a payment made
in its last moments is not lost.

## Events

| Event | When |
|---|---|
| `qr_code.created` | The provider made the code; it takes payments. |
| `qr_code.closed` | It was paid (single use), you closed it, or it expired. |

Payments of codes send the usual payment events.

## Permissions

Codes ask for payments like payment links: making and closing them needs `payments:write` or `payment_links:write`;
reading them `payments:read` or `payment_links:read`. Each code made and closed is in the audit log.

## Test mode

Make a code in test mode on the sandbox connection, then pay it:

```http
POST /v1/qr_codes/{id}/test_payment
{ "amount": 25000 }
```

`amount` is needed only for a code without a fixed amount. The sandbox sends its signed webhook through the same
pipeline as a provider, so you see the payment, its events and the code's totals as they will happen in live mode.
Scanning a sandbox code with a real UPI app does nothing: its payee does not exist.
