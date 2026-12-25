# PayMesh Python SDK

Official Python server SDK for the [PayMesh](../../docs/PayMesh_Specification.md) payment
orchestration API.

- Python **3.9+**, one runtime dependency (`httpx`)
- Sync `paymesh.Client` and async `paymesh.AsyncClient` with the same surface
- Fully typed (`py.typed`): typed keyword arguments and typed response models
- Automatic idempotency keys and safe network retries
- Webhook signature verification
- No telemetry

## Install

```bash
# not on PyPI yet: install it from a checkout of this repository
pip install /path/to/paymesh/sdks/python
```

## Quick start (sandbox, under 10 minutes)

Start a PayMesh sandbox (`paymesh sandbox start` or `docker compose up`), create a test secret
key in the dashboard (`sk_test_...`), then:

```bash
export PAYMESH_SECRET_KEY=sk_test_...
export PAYMESH_WEBHOOK_SECRET=whsec_...
```

### 1. Create a payment

```python
import os
import time
import paymesh

client = paymesh.Client(api_key=os.environ["PAYMESH_SECRET_KEY"], base_url="http://localhost:8080")

payment = client.payments.create(
    amount=250000,                      # ₹2,500.00 in paise (minor units)
    currency="INR",
    order_id=f"order_{int(time.time())}", # your own id, new for every payment
    payment_method={"type": "upi", "upi": {"flow": "intent"}},
    customer={"name": "Customer", "email": "customer@example.com"},
    return_url="https://merchant.example/payment-result",
)
print(payment.id, payment.status)
```

A decline is **not** an exception: it is a payment with `status == "failed"` and a
`failure_code`. Exceptions are reserved for API errors (see below).

### 2. Hand the next action to the customer

```python
if payment.status == paymesh.PaymentStatus.REQUIRES_CUSTOMER_ACTION:
    # Simplest integration: redirect to the PayMesh-hosted page, which handles every next_action.
    redirect_to = payment.checkout_url

    # Or handle the action yourself:
    action = payment.next_action
    if action.type == paymesh.NextActionType.UPI_INTENT:
        deep_link = action.upi_intent.intent_url          # upi://pay?...
    elif action.type == paymesh.NextActionType.UPI_QR:
        qr_payload = action.upi_qr.qr_payload
    elif action.type == paymesh.NextActionType.REDIRECT:
        redirect_to = action.redirect.url
    else:
        redirect_to = payment.checkout_url                # unknown/new action types: fall back
elif payment.status == paymesh.PaymentStatus.SUCCEEDED:
    fulfil(payment.order_id)
```

Prefer checkout sessions for browser flows:

```python
session = client.checkout.sessions.create(
    amount=250000, currency="INR", order_id=f"order_{int(time.time())}",
    allowed_methods=["upi", "card", "netbanking"],
    return_url="https://merchant.example/payment-result",
)
redirect_to = session.url            # hosted page; session.client_secret is for checkout.js
```

### 3. Verify webhooks (Flask)

The result of a payment is authoritative only from the API or a verified webhook, never from the
browser redirect.

```python
from flask import Flask, request

app = Flask(__name__)

@app.post("/webhooks/paymesh")
def webhook():
    try:
        event = paymesh.Webhook.construct_event(
            request.get_data(),                         # raw bytes, not parsed JSON
            request.headers["PayMesh-Signature"],
            request.headers["PayMesh-Timestamp"],
            os.environ["PAYMESH_WEBHOOK_SECRET"],
        )
    except (paymesh.SignatureVerificationError, KeyError):
        return "", 400

    if already_processed(event.id):                     # events are at-least-once
        return "", 200
    if event.type == paymesh.EventType.PAYMENT_SUCCEEDED:
        fulfil(event.data.object.order_id)              # data.object is a paymesh.Payment
    elif event.type == paymesh.EventType.PAYMENT_FAILED:
        mark_failed(event.data.object.order_id)
    return "", 200
```

`construct_event` checks every `v1=` signature in `PayMesh-Signature` (several are sent while a
secret rotates), rejects timestamps more than `tolerance` seconds (default 300) away from now,
compares in constant time and returns a typed `paymesh.Event`. Handle `payment.succeeded`
events with `late_success: true` too (a provider may confirm after PayMesh marked the payment
failed or expired).

A message endpoint receives customer messages signed the same way, with its own secret:
`paymesh.Webhook.construct_customer_message(raw_body, signature, timestamp, secret)` verifies one and
returns a `paymesh.CustomerMessagePayload` (`text` for SMS; `template` and `variables` for WhatsApp;
dedupe on `id`).

For tests, generate valid headers:

```python
headers = paymesh.Webhook.generate_test_headers(raw_body, "whsec_test")
# {"PayMesh-Signature": "v1=...", "PayMesh-Timestamp": "1764399600"}
```

### 4. Refund

```python
refund = client.refunds.create(payment_id=payment.id, amount=50000, reason="requested_by_customer")
print(refund.status)       # pending | processing | succeeded | failed | unknown | cancelled
```

## Usage

### Resources

| Namespace | Methods |
|---|---|
| `client.payments` | `create`, `retrieve(id, expand=[...])`, `list`, `confirm`, `capture`, `cancel`, `sync`, `review`, `timeline` |
| `client.checkout.sessions` | `create`, `retrieve`, `expire` |
| `client.refunds` | `create`, `retrieve`, `list`, `sync`, `cancel` |
| `client.customers` | `create`, `retrieve`, `update`, `delete`, `list`, `list_payment_methods`, `delete_payment_method`, `export_data` |
| `client.customer_portal.sessions` | `create`, `expire` |
| `client.payment_links` | `create`, `retrieve`, `list`, `update`, `deactivate`, `activate`, `send` |
| `client.payment_pages` | `create`, `retrieve(id, expand=["qr_code"])`, `list`, `update`, `activate`, `deactivate` |
| `client.payment_page_orders` | `retrieve(id, expand=["customer_pii"])`, `list` |
| `client.batches` (many payment links or refunds at once) | `create`, `retrieve`, `list`, `list_rows`, `cancel` |
| `client.qr_codes` (UPI QR codes customers scan to pay) | `create`, `retrieve`, `list`, `close`, `test_payment` |
| `client.virtual_accounts` (bank account numbers and UPI IDs customers pay into) | `create`, `retrieve`, `list`, `close`, `test_transfer` |
| `client.transfer_recipients` (provider accounts payments are transferred to) | `create`, `retrieve`, `list`, `update` |
| `client.transfers` (parts of captured payments sent to recipients) | `create`, `retrieve`, `list`, `reverse`, `list_reversals`, `hold`, `release`, `retrieve_plan` |
| `client.mandates` | `create`, `retrieve`, `list`, `create_execution`, `pause`, `resume`, `revoke` |
| `client.invoices` | `create(payment_id, ...)`, `retrieve`, `list`, `create_credit_note` |
| `client.disputes` | `list`, `retrieve`, `submit_evidence`, `list_defense_reasons`, `accept` |
| `client.events` | `list`, `retrieve` |
| `client.admin.adapters` | `list` |
| `client.admin.connections` | `create`, `retrieve`, `list`, `update`, `validate`, `rotate_credentials`, `disable`, `enable`, `health`, `override_health`, `capabilities` |
| `client.admin.routing_policies` | `create`, `retrieve`, `list`, `update`, `validate`, `activate`, `rollback`, `versions`, `simulate` |
| `client.admin.routing_decisions` | `list`, `retrieve`, `replay` |
| `client.admin.webhook_endpoints` | `create`, `retrieve`, `list`, `update`, `delete`, `rotate_secret`, `test`, `pause`, `resume`, `deliveries` |
| `client.admin.message_endpoints` (SMS/WhatsApp to customers through your provider; `secret` only from `create`) | `create`, `list`, `update`, `delete`, `test` |
| `client.admin.customer_messages` | `list` (`auto_paging_iter()`) |
| `client.admin.report_schedules` (a summary or an export e-mailed to members every day, week or month) | `create`, `list`, `retrieve`, `update`, `delete`, `send`, `list_runs` (`auto_paging_iter()`), `list_recipients(kind=...)` (members who may receive it) |
| `client.admin.events` | `redeliver` |
| `client.admin.api_keys` | `create`, `list`, `roll`, `delete` |
| `client.admin.reconciliation` | `create_run`, `list_runs`, `retrieve_run`, `list_items`, `resolve_item`, `fee_audit` |
| `client.admin.analytics` | `overview`, `summary`, `timeseries`, `subscription_metrics`, `list_mrr_movements`, `revenue`, `breakdown`, `customers`, `funnel` |

API parameters are keyword arguments with the API's `snake_case` names. Nested filters use dicts
(`created={"gte": "2026-12-01T00:00:00Z"}` → `created[gte]=...`), lists become `key[]=`
(`expand=["attempts"]` → `expand[]=attempts`), and `datetime` values are sent as RFC 3339 UTC.
The Python keyword `from` is passed as `from_=` (for example
`client.admin.analytics.summary(from_="2026-11-01T00:00:00Z", to="2026-12-01T00:00:00Z", group_by="connection,method")`).

### Subscription revenue (MRR)

Needs the `analytics:read` scope. Amounts are integers in minor units, in one currency at a time
(the account's default when `currency` is omitted); `contraction` and `churn` are negative, and the
churn rates are fractions (`0.05` is 5 %) or `None` when a period started with nothing to lose.

```python
m = client.admin.analytics.subscription_metrics(interval="month", currency="INR")  # day | week | month
print(m.current.mrr, m.current.arr, m.current.subscriptions, m.current.arpu)
for p in m.periods:
    print(p.start, p.mrr_start, p.new, p.expansion, p.reactivation, p.contraction, p.churn, p.mrr_end,
          p.revenue_churn_rate)

for mv in client.admin.analytics.list_mrr_movements(kind=paymesh.MrrMovementKind.CHURN).auto_paging_iter():
    print(mv.occurred_at, mv.subscription_id, mv.mrr_delta)
```

### Revenue, breakdowns, customers and funnels

Needs the `analytics:read` scope. Computed from the payment records (not bank settlement); the
default range is the last 30 days, at most 366. Amounts are in one currency at a time.

```python
r = client.admin.analytics.revenue(interval="week", currency="INR")  # day | week | month
print(r.current.gross_volume, r.current.net_volume, r.change.gross_volume)  # change: fraction or None

b = client.admin.analytics.breakdown(dimension=paymesh.AnalyticsBreakdownDimension.CARD_NETWORK, limit=10)
for row in b.rows:
    print(row.key, row.label, row.payments, row.success_rate, row.volume_share)

c = client.admin.analytics.customers(limit=5)
print(c.paying_customers, c.new_customers, c.repeat_rate, [t.customer_id for t in c.top_customers])

f = client.admin.analytics.funnel()
print([(s.step, s.count, s.rate) for s in f.payments], f.recovered_by_retry)
```

### Payment links

```python
link = client.payment_links.create(
    amount=100000, currency="INR", reference="INV-42",
    accept_partial=True, min_partial_amount=10000,          # the customer pays in parts
    customer_notify={"email": "asha@example.com"},
    expires_at="2026-12-31T00:00:00.000Z",
    reminder_days=[3, 7], remind_before_expiry=True,        # reminders: live links only
)
print(link.amount_paid, link.amount_due, link.next_reminder_at)

page = client.payment_links.list(status="active", reference="INV-42", accept_partial=True)
client.payment_links.update(link.id, description="December rent", expires_at=None, reminder_days=None)
client.payment_links.deactivate(link.id)
client.payment_links.activate(link.id)

# The customer chooses the amount (donations, tips): amount is the suggestion, within the bounds.
tip = client.payment_links.create(
    amount=50000, currency="INR", amount_type=paymesh.PaymentLinkAmountType.CUSTOMER_CHOICE,
    min_amount=10000, max_amount=500000, presets=[25000, 50000, 100000],
)
client.payment_links.update(tip.id, max_amount=None, presets=None)
```

In `update`, absent arguments are kept and `None` clears `expires_at`, `max_uses`,
`customer_notify`, `reference`, `min_partial_amount`, `reminder_days`, `min_amount`,
`max_amount`, `presets` and the split plan, `transfers` (sent as JSON `null`).
The amount, currency, methods and `return_url` cannot change.

### Payment pages

```python
page = client.payment_pages.create(
    title="Winter fair", currency="INR",
    items=[{"name": "Ticket", "amount": 50000, "max_quantity": 5, "stock": 200}],
    fields=[{"key": "company", "label": "Company"}],
)
print(page.url)

# items and fields replace the whole list. An item sent with its id keeps its sales.
ticket = page["items"][0]  # models are dicts, so page.items is the dict method
client.payment_pages.update(
    page.id,
    items=[{"id": ticket.id, "name": "Ticket", "amount": 60000, "stock": None},  # no limit
           {"name": "Poster", "amount": 20000}],
    fields=[], expires_at=None, button_text="",
)

orders = client.payment_page_orders.list(payment_page_id=page.id, status="paid", expand=["customer_pii"])
for order in orders.auto_paging_iter():
    print(order.customer.email, [(line.name, line.quantity) for line in order.lines], order.answers)
```

With `allow_coupons=True` a page asks for a discount code: one of the account's coupons whose
`applies_to` lists `payment_pages` (such a coupon needs a `code`). The order's `discount` says what it
took off; `amount` is after it:

```python
client.coupons.create(code="FAIR10", name="Fair", percent_off=1000, duration="once",
                      applies_to=[paymesh.CouponAppliesTo.PAYMENT_PAGES])  # default ["subscriptions"]
client.payment_pages.update(page.id, allow_coupons=True)  # False stops asking
order = client.payment_page_orders.retrieve("ppo_...")
if order.discount:
    print(order.discount.code, order.discount.amount, order.amount)
```

### Batches

```python
batch = client.batches.create(
    type="refunds",  # or "payment_links", with what payment_links.create takes
    rows=[{"order_id": "order_12345", "refund_reference": "R-1"},
          {"payment_id": "pay_...", "amount": 5000, "refund_reference": "R-2"}],
)
```

Up to 1,000 rows and 256 KiB. If any row has a mistake nothing is made and the error's `details["rows"]` lists
the mistakes; otherwise wait for the `batch.completed` webhook, then read what failed:

```python
for row in client.batches.list_rows(batch.id, status="failed").auto_paging_iter():
    print(row.row_number, row.error.message)
```

### UPI QR codes

A code takes payments from any UPI app; each payment is a payment with `qr_code_id`. A `multiple_use` code
without `amount` lets the customer type the amount (`amount` is then `None`); a `single_use` code needs one.
Lists leave out `svg`, so retrieve a code for its image:

```python
qr = client.qr_codes.create(usage="multiple_use", currency="INR", name="Counter 1", reference="COUNTER-1")
print(qr.status, qr.svg or qr.image_url)  # "active", the image to print
client.qr_codes.test_payment(qr.id, amount=25000)  # test mode: pay a sandbox code
for p in client.payments.list(qr_code_id=qr.id).auto_paging_iter():
    print(p.amount, p.status)
client.qr_codes.close(qr.id)  # `qr_code.closed` follows
```

### Virtual accounts

A virtual account is a bank account number with IFSC, or a UPI ID, that customers pay into from their own
bank (NEFT, RTGS, IMPS or UPI). Each credit is a payment with `virtual_account_id`; a bank transfer has
`payment_method.details.bank_transfer` (`mode`, `payer_account_last4`, `payer_ifsc`):

```python
va = client.virtual_accounts.create(
    receivers=["bank_account", "vpa"], customer_id="cus_01J...", name="Acme Traders", reference="ACME-2026"
)
print(va.status, va.bank_account.account_number, va.bank_account.ifsc, va.vpa)  # give these to your customer
client.virtual_accounts.test_transfer(va.id, amount=2500000, mode="RTGS")  # test mode: credit a sandbox account
for p in client.payments.list(virtual_account_id=va.id).auto_paging_iter():
    print(p.amount, p.payment_method.type)  # bank_transfer, or upi for a payment to the UPI ID
client.virtual_accounts.close(va.id)  # `virtual_account.closed` follows
```

### Transfers (split payments)

Send parts of a captured payment on to recipient accounts at the same provider (Razorpay Route linked
accounts; any id on the sandbox), up to 10 at once, and keep the rest. See
[the transfers guide](../../docs/guides/transfers.md).

```python
seller = client.transfer_recipients.create(provider_account_id="acc_GRWKk7qQsLnDjX", name="Seller A", reference="seller-a")
made = client.transfers.create(
    "pay_01J...",
    transfers=[
        {"recipient_id": seller.id, "amount": 60000, "description": "Order 1042"},
        {"recipient_id": "trcp_01K...", "amount": 30000, "on_hold": True},  # held until released
    ],
)
for t in made:
    print(t.id, t.status)  # pending | processed | failed | creating (PayMesh looks for it, never sends it twice)
client.transfers.release(made[1].id)
reversal = client.transfers.reverse(made[0].id, amount=20000)  # without amount: all that is left
print(reversal.status)  # succeeded | failed | creating
for t in client.transfers.list(payment_id="pay_01J...").auto_paging_iter():
    print(t.amount, t.amount_reversed, t.settlement_status)
```

Or give a split plan when the payment is made: `transfers=[...]` on `payments.create`,
`checkout.sessions.create` and `payment_links.create` (a link passes it to every payment made with it).
PayMesh makes the transfers once the payment is captured. Each item has an `amount` or a `percent` of the
captured amount (a `float`, at most two decimals); links whose amount varies take percentages only.

```python
link = client.payment_links.create(
    amount=50000, currency="INR", description="Handmade lamp",
    transfers=[
        {"recipient_id": seller.id, "percent": 87.5},
        {"recipient_id": "trcp_01K...", "amount": 2000, "on_hold": True, "hold_days": 7},  # released 7 days later
    ],
)
plan = client.transfers.retrieve_plan("pay_01J...")  # a payment made with the link
print(plan.status, plan.transfer_ids, plan.failure_message)  # pending | done | failed | skipped
```

Subscriptions and payment pages carry a plan too (`percent` only), which splits every payment. An update of either, or
of a payment link, replaces the plan, and `None` ends it. An item of a page can have `transfers` of its own, which split
what is paid for that item in place of the page's; in an update, an item
sent without keeps its plan and `None` ends it.
`transfers` on `mandates.create_execution` splits a single debit:

```python
client.subscriptions.update("sub_01J...", transfers=[{"recipient_id": seller.id, "percent": 80}])  # payments that start from now on
client.subscriptions.update("sub_01J...", transfers=None)
```

A refund with `reverse_transfers=True` takes the payment's transfers back in proportion to it once it has
succeeded (all that is left of them when it completes the payment's refunds and every one asked for it):

```python
refund = client.refunds.create(payment_id="pay_01J...", amount=25000, reverse_transfers=True)
rev = client.refunds.transfer_reversal(refund.id)
print(rev.status, rev.reversal_ids, rev.failure_message)  # pending | reversing | done | failed | skipped
```

What each recipient received in a period, and the lines of one recipient's statement (`to` is not included):

```python
period = {"from_": "2026-12-01T00:00:00+05:30", "to": "2027-01-01T00:00:00+05:30"}
for t in client.transfers.list_totals(**period).auto_paging_iter():
    print(t.recipient_name, t.currency, t.net)
for e in client.transfers.list_entries(recipient_id="trcp_01J...", **period).auto_paging_iter():
    print(e.type, e.order_id, e.amount)
```

Events: `transfer.processed`, `transfer.failed` and `transfer.reversed`, each with the `Transfer`,
`transfer_plan.failed` with the `TransferPlan`, and `refund_transfer_reversal.failed` with the
`RefundTransferReversal`.

### Models

Responses are typed models (`paymesh.Payment`, `paymesh.Refund`, `paymesh.Event`, ...). Each is
a `dict` subclass with attribute access: `payment.status == payment["status"]`. Optional fields
omitted by the API read as `None`; fields added by newer API versions are preserved. Enum-like
fields are plain strings so **unknown values never raise**; the constant classes
(`paymesh.PaymentStatus`, `paymesh.RefundStatus`, `paymesh.NextActionType`, `paymesh.EventType`, ...)
list the values known to this SDK version.

### Pagination

```python
page = client.payments.list(limit=50, status="succeeded")
for payment in page:                          # this page only
    ...
for payment in client.payments.list(limit=100).auto_paging_iter():   # every page
    ...
```

`auto_paging_iter()` follows `next_cursor` with `starting_after=` and keeps your filters.

### Request options

Every method accepts these reserved keyword arguments in addition to API parameters:

| Option | Effect |
|---|---|
| `idempotency_key="..."` | `Idempotency-Key` header (mutating calls). Generated as UUID v4 when omitted |
| `paymesh_version="2026-12-01"` | `PayMesh-Version` for this call (overrides the client default) |
| `timeout=5.0` | Seconds for this call |
| `tenant="ten_..."` | `PayMesh-Tenant` (platform act-as, scope `platform:act_as`) |
| `extra_headers={"X-Request-Id": "..."}` | Additional headers |
| `max_retries=0` | Network retries for this call |

The option is called `paymesh_version` (not `api_version`) because `api_version` is a real body
field of webhook endpoints.

Client options:

```python
client = paymesh.Client(
    api_key="sk_test_...",               # default: $PAYMESH_SECRET_KEY
    base_url="https://paymesh.internal",   # default: http://localhost:8080 (a trailing /v1 is accepted; http:// only for localhost)
    allow_insecure_http=False,           # True allows http:// for other hosts
    api_version="2026-12-01",            # pinned PayMesh-Version
    max_retries=2,
    read_timeout=10.0,                   # GET
    write_timeout=30.0,                  # POST / PUT / PATCH / DELETE
    tenant=None,                         # default PayMesh-Tenant
    default_headers=None,
    http_client=None,                    # bring your own httpx.Client (proxies, mTLS, MockTransport)
)
```

Use `with paymesh.Client(...) as client:` or call `client.close()` to release connections.

### Idempotency and retries

- Every mutating call (`POST`, `PUT`, `PATCH`, `DELETE`) carries an `Idempotency-Key`. If you do
  not pass one, the SDK generates a UUID v4 **once per call** and reuses it for that call's
  retries, so a retried request can never create a second payment or refund.
- Pass your own key (for example `f"{order_id}-attempt-{n}"`) to make retries safe across process
  restarts too.
- The SDK retries at most `max_retries` (default 2) times, only on connection errors/timeouts,
  `409 idempotency_request_in_progress`, `429` and `5xx`, with exponential backoff and full jitter
  (0.5 s base, 8 s cap), honouring `Retry-After` (up to 60 s). It never retries other `4xx` errors.

### Errors

```python
try:
    client.payments.create(amount=250000, currency="INR", order_id="order_12345")
except paymesh.IdempotencyError as e:      # idempotency_key_reused / _in_progress / _required
    ...
except paymesh.InvalidRequestError as e:   # 400/404/409/413/422 (parent of IdempotencyError)
    if e.code == "routing_no_eligible_provider":
        print(e.details)
except paymesh.AuthenticationError: ...    # 401
except paymesh.PermissionError: ...        # 403
except paymesh.RateLimitError: ...         # 429 (after retries)
except paymesh.PaymentError: ...           # 402 (e.g. risk_blocked)
except paymesh.APIError: ...               # 5xx / provider_error (after retries)
except paymesh.ConnectionError: ...        # network failure or timeout (after retries)
```

All inherit from `paymesh.PayMeshError` and expose `code`, `message`, `param`, `request_id`
(falls back to the `PayMesh-Request-Id` header), `retryable`, `http_status`, `type`, `doc_url`,
`provider`, `details`, `http_body` (raw text), `json_body` (parsed) and `headers`.
`paymesh.PermissionError` and `paymesh.ConnectionError` are distinct from the Python builtins of
the same name.

### Async

```python
import asyncio
import paymesh

async def main() -> None:
    async with paymesh.AsyncClient(api_key="sk_test_...", base_url="http://localhost:8080") as client:
        payment = await client.payments.retrieve("pay_...", expand=["attempts"])
        page = await client.refunds.list(payment_id=payment.id)
        async for refund in page.auto_paging_iter():
            print(refund.id, refund.status)

asyncio.run(main())
```

## Supported versions

| SDK | Python | API version pinned |
|---|---|---|
| 0.1.x | 3.9 – 3.13 | `2026-12-01` |

The SDK follows semver independently of the API version.

## Development

```bash
python3 -m venv .venv
.venv/bin/pip install -e '.[dev]'
.venv/bin/python -m pytest
.venv/bin/python -m mypy                  # strict
.venv/bin/python scripts/generate_async.py   # after editing src/paymesh/_resources.py
```

`src/paymesh/_async_resources.py` is generated from `src/paymesh/_resources.py`; a test fails if
it is stale.
