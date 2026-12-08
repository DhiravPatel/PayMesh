# Recurring payments

A **mandate** is the customer's permission to be debited again without being there. The customer
approves it once. After that you start every debit yourself. To let PayMesh bill on a schedule, use
[subscriptions](subscriptions.md).

A mandate stays with the provider connection it was made with and never fails over.

## What each provider can do

| | Razorpay | Cashfree | Stripe |
|---|---|---|---|
| Methods | UPI AutoPay, card | UPI AutoPay, card | Card, SEPA direct debit |
| Currency | INR | INR | Card: all but INR. SEPA: EUR |
| Frequency | UPI: all. Card: `weekly`, `monthly`, `yearly`, `as_presented` | All, but the customer's bank sees "on demand" | All |
| Customer needs | E-mail and phone | E-mail and phone | Nothing |
| Cost of approving | INR 1, which you keep | INR 1, sent back by Cashfree | Nothing |
| When the money moves | About a day later | The next day; the day after if you ask after 20:55 India time | Card: at once. SEPA: about 5 working days |
| `debit_at` | No | Up to 13 days ahead | No |
| First payment with the approval | No | No | No |

PayU, PhonePe and Adyen mandates are not supported yet. The sandbox supports everything above.

These adapters were written from the providers' documentation and have **not been tested with real
accounts yet**. Run `sh scripts/test-providers.sh` with your test keys first.

## Set up your provider

- **Razorpay:** ask support to enable recurring payments and `save_vpa`. Add the events
  `token.confirmed`, `token.rejected`, `token.paused` and `token.cancelled` to the webhook. The setting
  `mandate_debit_limit` (default 15000 rupees) is the highest debit without an OTP; check the current
  RBI rule for your business. **[Legal review]**
- **Cashfree:** enable Subscriptions, and add the PayMesh webhook URL for the subscription events too.
- **Stripe:** add the event `setup_intent.succeeded`. For SEPA, turn on SEPA Direct Debit in the Dashboard.

## 1. Create the mandate

In the dashboard: **Customers**, choose the customer, **Set up recurring payments**. Or with the API:

```http
POST /v1/mandates
Idempotency-Key: ...
{
  "customer_id": "cus_01JD...",
  "method": { "type": "upi" },
  "amount_rule": "max",
  "max_amount": 49900,
  "currency": "INR",
  "frequency": "monthly",
  "end_at": "2027-12-01T00:00:00Z",
  "return_url": "https://merchant.example/subscribed"
}
```

- `method`: `upi`, `card`, or `{"type": "international_apm", "apm": {"type": "sepa_debit"}}`.
- `amount_rule`: `max` allows any debit up to `max_amount`, `fixed` only exactly that amount.
- `connection_id` chooses the provider. Without it, the first connection that can do it is used.

## 2. Let the customer approve

Send the customer to the mandate's `checkout_url`. The page shows the terms and opens the provider's
approval page. Razorpay and Stripe wait 24 hours for the approval.

Afterwards the customer returns to `return_url` with `mandate_id` and `status`. These are only hints:
wait for `mandate.active`, or read the mandate from your server.

## 3. Debit

```http
POST /v1/mandates/{id}/executions
Idempotency-Key: ...
{ "amount": 49900, "order_id": "sub-42-december", "description": "December" }
```

The answer is a payment, usually `processing`. Ship after `payment.succeeded`. Refunds and disputes
work as for any payment. A failed debit is not repeated: create a new one with a new `order_id`.

A debit is refused with [`mandate_not_active`](../reference/errors/mandate_not_active.md) outside
`start_at` and `end_at`, and with
[`mandate_amount_exceeds_limit`](../reference/errors/mandate_amount_exceeds_limit.md) above the limit.
A card issuer that wants the customer to authenticate declines it with `authentication_required`: ask
the customer to pay another way.

## Pause, resume, revoke

- **Pause** (`POST /v1/mandates/{id}/pause`) stops debits in PayMesh. The provider is not told.
- **Resume** ends your own pause. If the customer paused the mandate in their UPI app, only they can
  resume it.
- **Revoke** cancels the mandate at the provider for good. Razorpay confirms UPI
  revocations later: until then `revoke_requested_at` is set and debits are refused.
- A customer can cancel in their bank or UPI app. PayMesh hears it by webhook, and asks once a day in
  case the webhook was lost.
- Revoke a customer's mandates before you delete the customer. Deleting does not cancel them at the
  provider.

## Test it

In test mode with a sandbox connection, open `checkout_url` and approve on the simulator page. See
[sandbox](sandbox.md).
