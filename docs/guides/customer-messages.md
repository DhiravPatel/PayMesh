# SMS and WhatsApp messages

PayMesh can send your customers their payment links, link reminders, subscription notices and receipts by
SMS or WhatsApp. It does not contract an SMS or WhatsApp provider itself: you run a small **message endpoint**
that receives each message from PayMesh and sends it with the provider you already use (Gupshup, MSG91,
Twilio, Meta's WhatsApp Business API, …) under your own sender ID and templates.

```
PayMesh ──signed JSON──▶ your message endpoint ──▶ your SMS / WhatsApp provider ──▶ customer
```

## 1. Add an endpoint

```http
POST /v1/admin/message_endpoints
{ "url": "https://shop.example/paymesh/sms", "channel": "sms",
  "kinds": ["payment_link", "payment_link_reminder", "subscription_payment_failed", "receipt"] }
```

The answer has a `secret` (`whsec_…`), shown only now: keep it with your endpoint. An environment has at most one
endpoint per channel (`sms`, `whatsapp`); with both, each message goes to both. In the dashboard: **Settings →
Customer messages**. Endpoints receive customers' phone numbers and their subscription pages, so adding,
changing or removing one needs `webhooks:write`, `customers:read_pii` and `mandates:write`, and in live a recent
password confirmation in the dashboard. Sending a test message needs `webhooks:write` only.

| Kind | Sent when | To |
|---|---|---|
| `payment_link` | a [payment link](payment-links.md) is created or sent again | `customer_notify.phone` |
| `payment_link_reminder` | a reminder of a link is due | `customer_notify.phone` |
| `subscription_approval` | a subscription asks the customer to approve its payments | the customer's phone |
| `subscription_started` | the subscription is active | the customer's phone |
| `subscription_payment_failed` | a payment failed (with the link to pay it) | the customer's phone |
| `subscription_cancelled` | the customer cancelled | the customer's phone |
| `subscription_continues` | you took a cancellation back | the customer's phone |
| `subscription_price_change` | the plan's price changes | the customer's phone |
| `receipt` | a payment succeeded | the phone number given with the payment |

Subscription notices need `notify_customer: true`, as for e-mail. Phone numbers must be in international format
(`+91…`); others are skipped. Messages are sent in test mode too, to the test environment's endpoint, so you can
try your endpoint before going live.

## 2. Receive a message

PayMesh posts JSON to your URL:

```json
{
  "id": "msg_01JD...", "object": "customer_message", "kind": "payment_link", "channel": "sms",
  "to": "+919800000000",
  "text": "Shop asks you to pay INR 1500.00 for Rent. Pay securely: https://pay.example.com/pay/9fK...",
  "template": "payment_link",
  "variables": { "merchant": "Shop", "amount": "INR 1500.00", "description": "Rent", "url": "https://pay.example.com/pay/9fK..." },
  "object_type": "payment_link", "object_id": "plink_01JD...", "livemode": true, "created_at": "2027-01-11T10:00:00Z"
}
```

- **Check the signature** before sending anything: the headers `PayMesh-Signature`, `PayMesh-Timestamp` and
  `PayMesh-Event-Id` work exactly as for [webhooks](webhooks.md#signature-scheme), with your endpoint's
  secret. The server SDKs verify them for you.
- **SMS:** send `text`. It is plain text of at most 640 characters. In India, SMS needs a DLT-registered template:
  register one per kind with these words, or build your own text from `variables`.
- **WhatsApp:** business-initiated messages need an approved template. Name yours after `template` (the kind) and
  fill it from `variables`.
- Answer **2xx** once your provider accepted the message. Other answers are tried again for about a day; `4xx`
  answers other than `408` and `429` are final. Dedupe on `id`: a message can arrive twice if your answer is lost.

## 3. See what was sent

`GET /v1/admin/customer_messages` lists the messages, newest first: kind, channel, the number masked, status
(`queued`, `sent`, `failed`) and the last error. Filter with `status` and `object_id`. The text and the full
number are kept only until the message is delivered or given up; the records are deleted after 90 days.
`POST /v1/admin/message_endpoints/{id}/test` sends a test message to a number of your choice at once.

## Limits

- At most 1,000 messages an hour per environment, and 20 test messages; over that, messages are skipped and logged.
- Unlike e-mail, messages are sent in test mode too: a leaked test secret key could send up to 1,000 messages an hour
  to any number through your provider. Point your test endpoint at your provider's sandbox, or pause it.
- Messages queued for an endpoint that you pause or delete, or for a customer you erase, are given up.
- Payment link reminders go to live links only.
- Consent and the rules for transactional messages (TRAI, WhatsApp policy) are yours to follow: PayMesh only sends
  what is listed above, to the number you gave.
- See [known limitations](../operations/known-limitations.md#operations).
