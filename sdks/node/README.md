# @paymesh/node

Official TypeScript / Node.js server SDK for the [PayMesh](../../docs/PayMesh_Specification.md) payment
orchestration API.

- Runtimes: **Node 20+, Bun, Deno** (uses the platform `fetch`; webhook verification uses `node:crypto`).
- Zero runtime dependencies. Ships ESM + CommonJS builds with type declarations.
- Pins `PayMesh-Version: 2026-12-01` by default (SDK semver is independent of the API version).
- No telemetry: the SDK only sends `User-Agent: paymesh-node/<version>` and `PayMesh-Client: node/<version>`.

Do not use this package in browsers: it needs a secret key. Use checkout.js (`/checkout/v1/checkout.js`)
with a checkout session `client_secret` on the frontend.

## Install

```bash
# not on npm yet: build it from a checkout of this repository
(cd /path/to/paymesh/sdks/node && npm install && npm run build)
npm install /path/to/paymesh/sdks/node
```

## Quick start (≈ 10 minutes)

Prerequisites: a PayMesh server in sandbox mode (`docker compose up` or `paymesh sandbox start`) and a test
secret key (`sk_test_...`) from `paymesh init` or the dashboard.

```bash
export PAYMESH_SECRET_KEY=sk_test_...
export PAYMESH_WEBHOOK_SECRET=whsec_...   # from step 3
```

### 1. Create a payment

```ts
import PayMesh from "@paymesh/node";

const paymesh = new PayMesh(process.env.PAYMESH_SECRET_KEY!, {
  baseUrl: "http://localhost:8080", // self-hosted
});

const payment = await paymesh.payments.create({
  amount: 250000, // ₹2,500.00 in paise (integer minor units)
  currency: "INR",
  order_id: `order_${Date.now()}`, // your own id, new for every payment
  payment_method: { type: "upi", upi: { flow: "intent" } },
  customer: { name: "Customer", email: "customer@example.com" },
  return_url: "https://merchant.example/payment-result",
});
```

A decline is **not** an exception: it is a payment with `status: "failed"` and a `failure_code`.

### 2. Handle `next_action` / `checkout_url`

```ts
switch (payment.status) {
  case "requires_customer_action":
    // Simplest: redirect the customer to the PayMesh-hosted page, which handles every next_action.
    return redirect(payment.checkout_url!);
    // Or handle it yourself:
    // payment.next_action?.type === "upi_intent" -> open payment.next_action.upi_intent!.intent_url
    // payment.next_action?.type === "upi_qr"     -> render payment.next_action.upi_qr!.qr_payload as a QR
    // payment.next_action?.type === "redirect"   -> send the browser to payment.next_action.redirect!.url
  case "succeeded":
    return fulfil(payment.order_id);
  case "processing":
    // Outcome pending (payment.outcome_uncertain may be true). Wait for the webhook.
    return showPending();
  case "failed":
    return showFailure(payment.failure_code);
  default:
    // New statuses may be added; treat unknown ones as pending and rely on webhooks.
    return showPending();
}
```

Prefer a checkout session if you want PayMesh to render method selection too:

```ts
const session = await paymesh.checkout.sessions.create({
  amount: 250000,
  currency: "INR",
  order_id: `order_${Date.now()}`,
  allowed_methods: ["upi", "card", "netbanking", "wallet"],
  return_url: "https://merchant.example/payment-result",
});
// Hosted: redirect to session.url. Embedded: pass session.client_secret to checkout.js.
```

### 3. Verify webhooks

Create an endpoint once (the secret is returned only in this response):

```ts
const endpoint = await paymesh.admin.webhookEndpoints.create({
  url: "https://merchant.example/webhooks/paymesh",
  events: ["payment.*", "refund.*"],
});
console.log(endpoint.secret); // whsec_... -> PAYMESH_WEBHOOK_SECRET
```

Then verify every delivery against the **raw** body:

```ts
import express from "express";

const app = express();
app.post("/webhooks/paymesh", express.raw({ type: "application/json" }), (req, res) => {
  let event;
  try {
    event = paymesh.webhooks.constructEvent(
      req.body, // raw Buffer, not parsed JSON
      req.header("PayMesh-Signature")!,
      req.header("PayMesh-Timestamp")!,
      process.env.PAYMESH_WEBHOOK_SECRET!,
    );
  } catch {
    return res.sendStatus(400);
  }
  if (alreadyProcessed(event.id)) return res.sendStatus(200); // at-least-once delivery: dedupe on event.id
  switch (event.type) {
    case "payment.succeeded":
      fulfil(event.data.object.order_id); // also fires with late_success: true after failed/expired
      break;
    case "payment.failed":
      markFailed(event.data.object.order_id);
      break;
  }
  res.sendStatus(200);
});
```

`constructEvent` collects every `v1=` value in `PayMesh-Signature` (several during secret rotation), rejects
timestamps more than 300 s from now (pass a fifth argument to change the tolerance), compares
HMAC-SHA256(secret, `timestamp + "." + body`) in constant time and returns the parsed event. Any failure
throws `SignatureVerificationError`. No client is needed: `PayMesh.webhooks.constructEvent(...)` or
`import { webhooks } from "@paymesh/node"` work too.

For tests, generate valid headers:

```ts
const headers = paymesh.webhooks.generateTestHeaders({ payload: JSON.stringify(event), secret: "whsec_test" });
```

A message endpoint receives customer messages signed the same way, with its own secret:
`paymesh.webhooks.constructCustomerMessage(rawBody, signature, timestamp, secret)` verifies one and returns a
`CustomerMessagePayload` (`text` for SMS; `template` and `variables` for WhatsApp; dedupe on `id`).

Locally, `paymesh listen --forward-to http://localhost:3000/webhooks/paymesh` forwards events without a tunnel.

### 4. Refund

```ts
const refund = await paymesh.refunds.create({
  payment_id: payment.id,
  amount: 50000, // omit for the full remaining amount
  reason: "requested_by_customer",
});
// refund.status: "pending" | "processing" | "succeeded" | "failed" | ... -> final state arrives via refund.* webhooks
```

## Resources

| Namespace | Methods |
|---|---|
| `payments` | `create`, `retrieve(id, { expand })`, `list`, `confirm`, `capture`, `cancel`, `sync`, `review`, `timeline` |
| `checkout.sessions` | `create`, `retrieve`, `expire` |
| `refunds` | `create`, `retrieve`, `list`, `sync`, `cancel` |
| `customers` | `create`, `retrieve`, `update`, `delete`, `list`, `listPaymentMethods`, `deletePaymentMethod`, `exportData` |
| `customerPortal.sessions` | `create`, `expire` |
| `paymentLinks` | `create`, `retrieve`, `list`, `update`, `deactivate`, `activate`, `send` |
| `paymentPages` | `create`, `retrieve(id, { expand })`, `list`, `update`, `activate`, `deactivate` |
| `paymentPageOrders` | `retrieve(id, { expand })`, `list` |
| `batches` (many payment links or refunds at once) | `create`, `retrieve`, `list`, `listRows`, `cancel` |
| `qrCodes` (UPI QR codes customers scan to pay) | `create`, `retrieve`, `list`, `close`, `testPayment` |
| `virtualAccounts` (bank account numbers and UPI IDs customers pay into) | `create`, `retrieve`, `list`, `close`, `testTransfer` |
| `transferRecipients` (accounts payments can be transferred to) | `create`, `retrieve`, `update`, `list` |
| `transfers` (split payments) | `create(paymentId, ...)`, `retrieve`, `list`, `reverse`, `listReversals`, `hold`, `release`, `retrievePlan(paymentId)` |
| `mandates` | `create`, `retrieve`, `list`, `createExecution`, `pause`, `resume`, `revoke` |
| `invoices` | `create(paymentId, ...)`, `retrieve`, `list`, `createCreditNote` |
| `disputes` | `list`, `retrieve`, `submitEvidence`, `listDefenseReasons`, `accept`, `recordAccepted` |
| `events` | `list`, `retrieve` |
| `admin.adapters` | `list` |
| `admin.connections` | `create`, `retrieve`, `list`, `update`, `validate`, `rotateCredentials`, `disable`, `enable`, `health`, `overrideHealth`, `capabilities` |
| `admin.routingPolicies` | `create`, `retrieve`, `list`, `update`, `validate`, `activate`, `rollback`, `versions`, `simulate` |
| `admin.routingDecisions` | `list`, `retrieve`, `replay` |
| `admin.webhookEndpoints` | `create`, `retrieve`, `list`, `update`, `delete`, `rotateSecret`, `test`, `pause`, `resume`, `deliveries` |
| `admin.messageEndpoints` (SMS/WhatsApp to customers through your provider; `secret` only from `create`) | `create`, `list`, `update`, `delete`, `test` |
| `admin.customerMessages` | `list` (auto-pages) |
| `admin.reportSchedules` (a summary or an export e-mailed to members every day, week or month) | `create`, `list`, `retrieve`, `update`, `delete`, `send`, `listRuns`, `listRecipients({ kind })` (members who may receive it) |
| `admin.events` | `redeliver` |
| `admin.apiKeys` | `create`, `list`, `roll`, `delete` |
| `admin.reconciliation` | `createRun`, `listRuns`, `retrieveRun`, `listItems`, `resolveItem`, `feeAudit` |
| `admin.analytics` | `overview`, `summary`, `timeseries`, `subscriptionMetrics` (MRR, ARR, churn per period), `listMrrMovements`, `revenue` (volume, refunds, disputes, fees vs the period before), `breakdown` (by method, provider, card network, failure code, hour, ...), `customers`, `funnel` |
| `webhooks` | `constructEvent`, `constructCustomerMessage`, `verifySignature`, `generateSignature`, `generateTestHeaders` |

Anything not wrapped is reachable through the same transport:
`await paymesh.request({ method: "GET", path: "/v1/admin/license" })`.

In `update` calls, an absent field is kept and `null` clears it, for example a payment link's expiry
and reminders:

```ts
const link = await paymesh.paymentLinks.create({
  amount: 500000, currency: "INR", reference: "INV-1042",
  accept_partial: true, min_partial_amount: 100000, // the customer pays in parts, at least ₹1,000 each
  customer_notify: { email: "customer@example.com" },
  reminder_days: [3, 7], // e-mailed again 3 and 7 days after creation while unpaid (live links only)
});
await paymesh.paymentLinks.update(link.id, { expires_at: null, reminder_days: null });
for await (const l of paymesh.paymentLinks.list({ status: "active", accept_partial: true })) {
  console.log(l.reference, l.amount_paid, l.amount_due);
}
// The customer chooses the amount (donations, tips): `amount` is the suggestion, within the bounds.
const tip = await paymesh.paymentLinks.create({
  amount: 50000, currency: "INR", amount_type: "customer_choice",
  min_amount: 10000, max_amount: 500000, presets: [25000, 50000, 100000],
});
await paymesh.paymentLinks.update(tip.id, { max_amount: null, presets: null });
```

A payment page sells several things at one public address. `items` and `fields` replace the whole list:

```ts
const page = await paymesh.paymentPages.create({
  title: "Winter fair", currency: "INR",
  items: [{ name: "Ticket", amount: 50000, max_quantity: 5, stock: 200 }],
  fields: [{ key: "company", label: "Company" }],
});
await paymesh.paymentPages.update(page.id, {
  // An item sent with its id keeps its sales; `stock: null` is no limit.
  items: [{ id: page.items[0].id, name: "Ticket", amount: 60000, stock: null }, { name: "Poster", amount: 20000 }],
  fields: [], expires_at: null, button_text: "",
});
for await (const order of paymesh.paymentPageOrders.list({ payment_page_id: page.id, status: "paid", expand: ["customer_pii"] })) {
  console.log(order.customer?.email, order.lines, order.answers);
}
```

With `allow_coupons: true` a page asks for a discount code: one of the account's coupons whose `applies_to`
lists `payment_pages` (such a coupon needs a `code`). The order's `discount` says what it took off; `amount` is after it:

```ts
await paymesh.coupons.create({ code: "FAIR10", name: "Fair", percent_off: 1000, duration: "once", applies_to: ["payment_pages"] });
await paymesh.paymentPages.update(page.id, { allow_coupons: true }); // `false` stops asking
const order = await paymesh.paymentPageOrders.retrieve("ppo_...");
if (order.discount) console.log(order.discount.code, order.discount.amount, order.amount);
```

A batch makes up to 1,000 payment links or refunds (256 KiB a request). If any row has a mistake nothing is made and the
error's `details.rows` lists the mistakes; otherwise wait for the `batch.completed` webhook:

```ts
const batch = await paymesh.batches.create({
  type: "refunds", // or "payment_links", with what `paymentLinks.create` takes
  rows: [{ order_id: "order_12345", refund_reference: "R-1" }, { payment_id: "pay_...", amount: 5000, refund_reference: "R-2" }],
});
for await (const row of paymesh.batches.listRows(batch.id, { status: "failed" })) console.log(row.row_number, row.error?.message);
```

A UPI QR code takes payments from any UPI app; each payment is a payment with `qr_code_id`. A `multiple_use` code
without `amount` lets the customer type the amount (`amount` is then `null`); a `single_use` code needs one. Lists leave
out `svg`, so retrieve a code for its image:

```ts
const qr = await paymesh.qrCodes.create({ usage: "multiple_use", currency: "INR", name: "Counter 1", reference: "COUNTER-1" });
console.log(qr.status, qr.svg ?? qr.image_url); // "active", the image to print
await paymesh.qrCodes.testPayment(qr.id, { amount: 25000 }); // test mode: pay a sandbox code
for await (const p of paymesh.payments.list({ qr_code_id: qr.id })) console.log(p.amount, p.status);
await paymesh.qrCodes.close(qr.id); // `qr_code.closed` follows
```

A virtual account is a bank account number with IFSC, or a UPI ID, that customers pay into from their own bank
(NEFT, RTGS, IMPS or UPI). Each credit is a payment with `virtual_account_id`; a bank transfer has
`payment_method.details.bank_transfer` (`mode`, `payer_account_last4`, `payer_ifsc`):

```ts
const va = await paymesh.virtualAccounts.create({ receivers: ["bank_account", "vpa"], customer_id: "cus_01J...", name: "Acme Traders", reference: "ACME-2026" });
console.log(va.status, va.bank_account?.account_number, va.bank_account?.ifsc, va.vpa); // give these to your customer
await paymesh.virtualAccounts.testTransfer(va.id, { amount: 2500000, mode: "RTGS" }); // test mode: credit a sandbox account
for await (const p of paymesh.payments.list({ virtual_account_id: va.id })) console.log(p.amount, p.payment_method?.details?.bank_transfer?.mode);
await paymesh.virtualAccounts.close(va.id); // `virtual_account.closed` follows
```

Transfers split a captured payment between recipients (Razorpay Route linked accounts you opened and verified at
Razorpay, or any id on the sandbox) and keep the rest with you. See [the transfers guide](../../docs/guides/transfers.md):

```ts
const seller = await paymesh.transferRecipients.create({ provider_account_id: "acc_GRWKk7qQsLnDjX", name: "Seller A", reference: "seller-a" });
const { data: transfers } = await paymesh.transfers.create("pay_01J...", {
  transfers: [
    { recipient_id: seller.id, amount: 60000, description: "Order 1042" },
    { recipient_id: "trcp_01K...", amount: 30000, on_hold: true }, // held until released
  ],
});
await paymesh.transfers.release(transfers[1]!.id); // e.g. once the order is delivered
await paymesh.transfers.reverse(transfers[0]!.id, { amount: 20000 }); // take money back; all that is left without `amount`
for await (const t of paymesh.transfers.list({ payment_id: "pay_01J..." })) console.log(t.id, t.status, t.amount_reversed);
```

Or give a split plan when the payment is made (`transfers` on `payments.create`, `checkout.sessions.create` and
`paymentLinks.create`, which passes it to every payment made with the link): PayMesh makes the transfers once the
payment is captured. Each item has an `amount` or a `percent` of the captured amount (at most two decimals); links
whose amount varies take percentages only. A plan that cannot be carried out sends `transfer_plan.failed`:

```ts
const link = await paymesh.paymentLinks.create({
  amount: 50000, currency: "INR", description: "Handmade lamp",
  transfers: [
    { recipient_id: seller.id, percent: 87.5 },
    { recipient_id: "trcp_01K...", amount: 2000, on_hold: true, hold_days: 7 }, // released 7 days after it is made
  ],
});
const plan = await paymesh.transfers.retrievePlan("pay_01J..."); // a payment made with the link
console.log(plan.status, plan.transfer_ids, plan.failure_message); // pending | done | failed | skipped
```

Subscriptions and payment pages carry a plan too (`percent` only), which splits every payment. An update of either, or
of a payment link, replaces the plan, and `null` ends it. An item of a page can have `transfers` of its own, which split
what is paid for that item in place of the page's; in an update, an item
sent without keeps its plan and `null` ends it.
`transfers` on `mandates.createExecution` splits a single debit:

```ts
await paymesh.subscriptions.update("sub_01J...", { transfers: [{ recipient_id: seller.id, percent: 80 }] }); // payments that start from now on
await paymesh.subscriptions.update("sub_01J...", { transfers: null });
```

A refund with `reverse_transfers` takes the payment's transfers back in proportion to it once it has succeeded (all
that is left of them when it completes the payment's refunds and every one asked for it). Reversals that cannot be made send
`refund_transfer_reversal.failed`:

```ts
const refund = await paymesh.refunds.create({ payment_id: "pay_01J...", amount: 25000, reverse_transfers: true });
const rev = await paymesh.refunds.transferReversal(refund.id);
console.log(rev.status, rev.reversal_ids, rev.failure_message); // pending | reversing | done | failed | skipped
```

What each recipient received in a period, and the lines of one recipient's statement:

```ts
const period = { from: "2026-12-01T00:00:00+05:30", to: "2027-01-01T00:00:00+05:30" }; // `to` is not included
for await (const t of paymesh.transfers.listTotals(period)) console.log(t.recipient_name, t.currency, t.net);
for await (const e of paymesh.transfers.listEntries({ ...period, recipient_id: "trcp_01J..." })) console.log(e.type, e.order_id, e.amount);
```

Models use the wire field names (`snake_case`). Enum-typed fields accept unknown strings, and unknown
response fields are kept, so new server values never break your code.

## Pagination

`list()` returns a lazy `PagePromise`: `await` it for one page, or iterate it to walk every page
(`starting_after` = `next_cursor`).

```ts
const page = await paymesh.payments.list({ limit: 50, status: "succeeded" });
page.data; page.has_more; page.next_cursor; await page.nextPage();

for await (const p of paymesh.payments.list({ created: { gte: "2026-12-01T00:00:00Z" } })) {
  console.log(p.id);
}

const refunds = await paymesh.refunds.list({ payment_id: "pay_..." }).toArray({ limit: 500 });
```

## Errors

All errors extend `PayMeshError` and expose `type`, `code`, `message`, `param`, `requestId`, `retryable`,
`statusCode`, `docUrl`, `provider`, `details`, `raw` (parsed body), `rawBody` (text) and `headers`.

| Class | When |
|---|---|
| `InvalidRequestError` | 400 / 404 / 409 / 413 / 422 `invalid_request_error` |
| `AuthenticationError` | 401 |
| `PermissionError` | 403 |
| `RateLimitError` | 429 (`retryAfter` in seconds) |
| `IdempotencyError` | `idempotency_key_reused`, `idempotency_request_in_progress`, `idempotency_key_required` |
| `PaymentError` | 402 `payment_error` (e.g. `risk_blocked`) |
| `APIError` | 5xx `api_error` / `provider_error`, unparseable responses |
| `ConnectionError` | no HTTP response (DNS, refused, reset, timeout: `timedOut === true`, abort) |
| `SignatureVerificationError` | webhook verification failed |

```ts
import { InvalidRequestError } from "@paymesh/node";

try {
  await paymesh.payments.create({ /* ... */ });
} catch (err) {
  if (err instanceof InvalidRequestError && err.code === "routing_no_eligible_provider") {
    console.log(err.details); // exclusions explaining why
  }
  throw err;
}
```

## Request options, idempotency, retries and timeouts

Every method takes a final `RequestOptions` argument:

```ts
await paymesh.payments.create(params, {
  idempotencyKey: "order_12345-attempt-1", // default: a fresh UUID v4 per call
  apiVersion: "2026-12-01",                // PayMesh-Version override
  tenant: "ten_...",                        // PayMesh-Tenant (platform act-as)
  timeout: 15_000,                          // ms, per attempt
  maxRetries: 1,
  headers: { "X-Request-Id": "my-trace-id" },
  signal: abortController.signal,
});
```

- **Idempotency.** Every POST/PUT/PATCH/DELETE sends an `Idempotency-Key`. If you do not pass one, the SDK
  generates a UUID v4 **once per call** and reuses it for that call's retries, so a retried create can never
  create two payments. Pass your own key (for example derived from your order ID) to make retries safe
  across process restarts too.
- **Retries.** Up to 2 retries (configurable with `maxRetries`), only on connection errors and timeouts,
  `409 idempotency_request_in_progress`, `429` and `5xx`. Never on other 4xx. Backoff is exponential with
  full jitter (base 500 ms, cap 8 s) and `Retry-After` is honoured when present (up to 60 s).
- **Timeouts.** 10 s for reads (GET) and 30 s for writes by default; change them with the
  `readTimeout` / `writeTimeout` client options or per call with `timeout`.
- Results carry non-enumerable `lastResponse` metadata: `requestId`, `idempotencyKey`,
  `idempotentReplayed`, `attempts`, `status`, `headers`.

## Client options

```ts
new PayMesh(apiKey, {
  baseUrl: "http://localhost:8080", // default; a trailing /v1 is accepted. http:// only for localhost
  allowInsecureHttp: false, // true allows http:// for other hosts (secret keys then travel in clear)
  apiVersion: "2026-12-01",
  maxRetries: 2,
  readTimeout: 10_000,
  writeTimeout: 30_000,
  tenant: undefined,
  headers: {},
  fetch: globalThis.fetch,
});
```

## CommonJS

```js
const PayMesh = require("@paymesh/node");          // also: require("@paymesh/node").PayMesh
const paymesh = new PayMesh(process.env.PAYMESH_SECRET_KEY);
```

## Development

```bash
npm install
npm run typecheck
npm run build   # dist/index.js (ESM), dist/index.cjs (CJS), dist/index.d.ts
npm test        # vitest
```

## Versioning

SDK versions follow semver independently of the API. Each SDK release pins a default `PayMesh-Version`
(currently `2026-12-01`). See [CHANGELOG.md](./CHANGELOG.md).
