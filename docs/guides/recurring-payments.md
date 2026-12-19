# Recurring payments

A **mandate** is the customer's permission to be debited again without being there. The customer
approves it once. After that you start every debit yourself. To let PayMesh bill on a schedule, use
[subscriptions](subscriptions.md).

A mandate stays with the provider connection it was made with and never fails over.

## What each provider can do

| | Razorpay | Cashfree | PhonePe | Stripe | Adyen |
|---|---|---|---|---|---|
| Methods | UPI AutoPay, card | UPI AutoPay, card | UPI AutoPay | Card, SEPA direct debit | Card |
| Currency | INR | INR | INR, up to 15000 rupees | Card: all but INR. SEPA: EUR | All but INR |
| Frequency | UPI: all. Card: `weekly`, `monthly`, `yearly`, `as_presented` | All, but the customer's bank sees "on demand" | All, but the customer's bank sees "on demand" | All | All |
| Customer needs | E-mail and phone | E-mail and phone | Nothing | Nothing | Nothing |
| Cost of approving | INR 1, which you keep | INR 1, sent back by Cashfree | INR 2, sent back by PhonePe | Nothing | Nothing |
| When the money moves | About a day later | The next day; the day after if you ask after 20:55 India time | A day later; PhonePe tries again for up to 3 more days | Card: at once. SEPA: about 5 working days | At once |
| `debit_at` | No | Up to 13 days ahead | No | No | No |

No provider takes a first payment together with the approval. The sandbox supports UPI and cards.

**PayU** is not supported. Its documentation does not say what happens to a debit that is sent twice after a
timeout, one command has two meanings, and its pages disagree on the notice period. A customer
could be charged twice. A PayU test account could settle these points.

These adapters were written from the providers' documentation and have **not been tested with real
accounts yet**. Run `sh scripts/test-providers.sh` with your test keys first.

## Set up your provider

- **Razorpay:** ask support to enable recurring payments and `save_vpa`. Add the events
  `token.confirmed`, `token.rejected`, `token.paused` and `token.cancelled` to the webhook. The setting
  `mandate_debit_limit` (default 15000 rupees) is the highest debit without an OTP; check the current
  RBI rule for your business. **[Legal review]**
- **Cashfree:** enable Subscriptions, and add the PayMesh webhook URL for the subscription events too.
- **PhonePe:** ask PhonePe to enable AutoPay, and add the
  [AutoPay events](../../adapters/phonepe/README.md#mandates) to the webhook.
- **Stripe:** add the event `setup_intent.succeeded`. For SEPA, turn on SEPA Direct Debit in the Dashboard.
- **Adyen:** give the API user the role **API tokenise payment details**; without it, approvals never
  arrive in PayMesh. Your account must capture automatically. If Adyen's Auto Rescue is on, a refused debit
  that Adyen tries again stays `processing`, and expires after 3 days if no result arrives.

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
approval page. The link works until `approve_by`, 7 days by default and at most 30.

Provider pages end sooner: after an hour at PhonePe, after a day at Razorpay, Stripe and Adyen. If that happens,
or the customer declines by mistake, they open the same link and start again. Meanwhile the mandate stays
`requires_customer_action`, and `failure_code` tells why the last try failed. You get
`mandate.expired` if nobody approves in time. `mandate.failed` still follows when the provider refuses the
mandate right away, or the bank rejects it after the approval.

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

`transfers` splits the debit between [recipients](transfers.md#payment-pages-and-subscriptions) of the mandate's
connection once it is captured.

A debit is refused with [`mandate_not_active`](../reference/errors/mandate_not_active.md) outside
`start_at` and `end_at`, and with
[`mandate_amount_exceeds_limit`](../reference/errors/mandate_amount_exceeds_limit.md) above the limit.
A card issuer that wants the customer to authenticate declines it with `authentication_required`: ask
the customer to pay another way.

## Pause, resume, revoke

- **Pause** (`POST /v1/mandates/{id}/pause`) stops debits in PayMesh. The provider is not told.
- **Resume** ends your own pause. If the customer paused the mandate in their UPI app, only they can
  resume it.
- **Revoke** before the approval withdraws it: the link stops working. If the customer still approves on a
  provider page they have open, the mandate is revoked at once.
- **Revoke** later cancels the mandate at the provider for good. Razorpay confirms UPI
  revocations later: until then `revoke_requested_at` is set and debits are refused. If the provider does not
  answer or refuses, PayMesh tries again until the mandate is cancelled.
- A customer can cancel in their bank or UPI app. PayMesh hears it by webhook, and asks once a day in
  case the webhook was lost.
- Revoke a customer's mandates before you delete the customer. Deleting does not cancel them at the
  provider.

## Test it

In test mode with a sandbox connection, open `checkout_url` and approve on the simulator page. See
[sandbox](sandbox.md).
