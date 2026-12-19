# PayMesh SDKs

Official client libraries for the PayMesh API. Server SDKs are thin, typed wrappers over the documented
HTTP API (spec 04). Anything an SDK does can also be done with plain HTTP (spec 13.3.6).

## SDK matrix (spec 13.2)

| SDK | Package | Runtime | Phase | Directory | Notes |
|---|---|---|---|---|---|
| JavaScript (browser) | `@paymesh/checkout` (checkout.js) | Modern browsers | 9 | [`web/checkout`](../web/checkout) | Publishable key + client secret only |
| TypeScript / Node.js | `@paymesh/node` | Node 20+, Bun, Deno (fetch-based) | 2 | [`node/`](./node) | First server SDK. One isomorphic server package; checkout.js covers browsers |
| Go | `github.com/paymesh/paymesh-go` | Go 1.22+ | 2 | [`go/`](./go) | Also used by the CLI |
| Python | `paymesh` | 3.9+ | 9 | [`python/`](./python) | Sync `Client` + async `AsyncClient` (httpx) |
| PHP | `paymesh/paymesh-php` | 8.1+ | 11 | [`php/`](./php) | PSR-18 client |
| Java | `io.paymesh:paymesh-java` | 11+ | 11 | [`java/`](./java) | Also usable from Kotlin |
| React Native / Flutter / Android / iOS | | | Later | | Wrap checkout + UPI intent handling |

## Install

The packages are not published to npm, PyPI, Packagist, Maven Central or the Go module proxy yet.
Do not install packages with these names from a public registry: they would not come from this
project. Install from a checkout of this repository instead, replacing `/path/to/paymesh` with
its location.

```bash
# Node: build the package once, then add it to your project
(cd /path/to/paymesh/sdks/node && npm install && npm run build)
npm install /path/to/paymesh/sdks/node

# Python, in your virtual environment
pip install /path/to/paymesh/sdks/python

# Go, in your module
go mod edit -require=github.com/paymesh/paymesh-go@v0.0.0 \
  -replace=github.com/paymesh/paymesh-go=/path/to/paymesh/sdks/go

# PHP, in your Composer project
composer config repositories.paymesh path /path/to/paymesh/sdks/php
composer require paymesh/paymesh-php:@dev

# Java: install into the local Maven repository, then depend on io.paymesh:paymesh-java
mvn -f /path/to/paymesh/sdks/java/pom.xml install
```

## Behaviour shared by every server SDK (spec 13.1)

| Topic | Behaviour |
|---|---|
| Models | Typed models for every API object. Field names follow the wire format. Unknown fields are kept, and enums accept values the SDK doesn't know yet |
| Idempotency | Every POST/PUT/PATCH/DELETE sends `Idempotency-Key`. If the caller passes none, the SDK generates a UUID v4 once per call and reuses it for every retry of that call |
| Retries | Max 2 retries (configurable), always with the same key. Only on connection errors and timeouts, `409 idempotency_request_in_progress`, `429` and `5xx`. Never on other 4xx. Backoff is exponential with full jitter (500 ms base, 8 s cap). `Retry-After` is honoured up to 60 s |
| Timeouts | 30 s for mutating calls and 10 s for reads. Configurable per client and per request |
| Errors | `InvalidRequestError`, `AuthenticationError`, `PermissionError`, `RateLimitError`, `IdempotencyError`, `PaymentError` (402), `APIError` and `ConnectionError`. Each exposes code, param, request ID (falling back to the `PayMesh-Request-Id` header), retryable, HTTP status and the raw body |
| Webhooks | `constructEvent(rawBody, signature, timestamp, secret, tolerance=300)` collects every `v1=` value in `PayMesh-Signature`. It rejects timestamps more than 300 s from now and checks HMAC-SHA256(secret, `ts + "." + body`) in constant time. Any failure raises `SignatureVerificationError`. Helpers to generate signatures for tests are included |
| Headers | `Authorization: Bearer`, `User-Agent: paymesh-<lang>/<version>`, `PayMesh-Client: <lang>/<version>` and `PayMesh-Version: 2026-12-01`. `PayMesh-Version` can be overridden per client or per request. `PayMesh-Tenant` is sent when set. There is no telemetry |
| Pagination | Auto-paging iterators follow `next_cursor` via `starting_after`: `for await` in TypeScript, `Iter` in Go, `auto_paging_iter()` in Python |
| Per-request options | Idempotency key, API version, timeout, tenant (platform act-as), extra headers and max retries |
| Base URL | Default `http://localhost:8080`, the self-hosted sandbox. The SDK adds `/v1/...`, and a trailing `/v1` on the configured URL is accepted |

## Method names across languages

| Resource | TypeScript | Go | Python |
|---|---|---|---|
| Create payment | `paymesh.payments.create({...})` | `client.Payments.Create(ctx, &paymesh.PaymentCreateParams{...})` | `client.payments.create(amount=..., ...)` |
| Checkout session | `paymesh.checkout.sessions.create` | `client.Checkout.Sessions.Create` | `client.checkout.sessions.create` |
| Customer portal link (`url` only in the create response; `expire` revokes it) | `paymesh.customerPortal.sessions.create` | `client.CustomerPortal.Sessions.Create` | `client.customer_portal.sessions.create` |
| Payment page (`items` and `fields` replace the whole list on update) | `paymesh.paymentPages.create` / `update` | `client.PaymentPages.Create` / `Update` | `client.payment_pages.create` / `update` |
| Orders of payment pages (`expand` `customer_pii` for the customer and answers) | `paymesh.paymentPageOrders.list` | `client.PaymentPageOrders.List` / `Iter` | `client.payment_page_orders.list` |
| Discount codes on payment pages (a coupon whose `applies_to` lists `payment_pages` needs a `code`; the page needs `allow_coupons`; the order's `discount` has `coupon_id`, `code` and `amount`, and its `amount` is after it) | `paymesh.coupons.create({ applies_to })`, `paymentPages.update(id, { allow_coupons })` | `CouponCreateParams.AppliesTo`, `PaymentPageUpdateParams.AllowCoupons` | `client.coupons.create(applies_to=...)`, `client.payment_pages.update(id, allow_coupons=...)` |
| Many payment links or refunds at once | `paymesh.batches.create` / `listRows` | `client.Batches.Create` / `ListRows` | `client.batches.create` / `list_rows` |
| UPI QR codes (customers scan to pay; each payment has `qr_code_id`, also a `payments` list filter; `amount` is null when the customer types it; lists leave out `svg`; also `retrieve`, `list`, `close`; `testPayment` pays a sandbox code; Java `qrCodes()`, PHP `$client->qrCodes`) | `paymesh.qrCodes.create` / `testPayment` | `client.QRCodes.Create` / `TestPayment` | `client.qr_codes.create` / `test_payment` |
| Virtual accounts (a bank account number with IFSC, or a UPI ID, customers pay into by NEFT, RTGS, IMPS or UPI; each credit is a payment with `virtual_account_id`, also a `payments` list filter, and a bank transfer has `payment_method.details.bank_transfer` with `mode`, `payer_account_last4` and `payer_ifsc`; list filters `status`, `customer_id`, `reference`; also `retrieve`, `list`, `close`; `testTransfer` credits a sandbox account; events `virtual_account.created` and `virtual_account.closed`; Java `virtualAccounts()`, PHP `$client->virtualAccounts`) | `paymesh.virtualAccounts.create` / `testTransfer` | `client.VirtualAccounts.Create` / `TestTransfer` | `client.virtual_accounts.create` / `test_transfer` |
| Transfers (split payments: parts of a captured payment sent on to recipient accounts at the provider, a Razorpay Route linked account or any id on the sandbox, up to 10 per call, returned as a list; `transferRecipients` also `retrieve`, `update` (`status` `disabled` / `active`), `list` with filters `status`, `reference`; `transfers` also `retrieve`, `list` with filters `payment_id`, `recipient_id`, `status`, `reverse` (all that is left without `amount`), `listReversals`, `hold` (optional `hold_until`), `release`; events `transfer.processed`, `transfer.failed` and `transfer.reversed`; Java `transferRecipients()` / `transfers()`, PHP `$client->transferRecipients` / `$client->transfers`) | `paymesh.transferRecipients.create`, `paymesh.transfers.create(paymentId, { transfers })` / `reverse` / `hold` / `release` | `client.TransferRecipients.Create`, `client.Transfers.Create(ctx, paymentID, ...)` / `Reverse` / `Hold` / `Release` | `client.transfer_recipients.create`, `client.transfers.create(payment_id, transfers=[...])` / `reverse` / `hold` / `release` |
| Split plans (transfers PayMesh makes once the payment is captured: `transfers` on payment, checkout session, payment link, payment page, subscription and mandate execution create, each item with `recipient_id`, `amount` or `percent` (a JSON number, at most two decimals; percentages only for subscriptions, payment pages and links whose amount varies), `on_hold`, `hold_days`, `description`; sessions, links, pages and subscriptions carry their plan; on link, page and subscription update `transfers` replaces it and null ends it (Go `RemoveTransfers: true`); an item of a page can have `transfers` of its own, used for what is paid for it in place of the page's; the plan's `status` is `pending`, `done` (`transfer_ids`), `failed` (`failure_message`) or `skipped`; event `transfer_plan.failed`; Java `transfers().retrievePlan(paymentId)` with `TransferPlanItem.ofAmount` / `ofPercent`, PHP `$client->transfers->retrievePlan($paymentId)`) | `paymesh.transfers.retrievePlan(paymentId)` | `client.Transfers.RetrievePlan(ctx, paymentID)` | `client.transfers.retrieve_plan(payment_id)` |
| Refunds that take transfers back (`reverse_transfers` on refund create, and on a row of a `refunds` batch, takes the payment's transfers back in proportion to the refund once it has succeeded, all that is left of them when it completes the payment's refunds and every one asked for it; needs `payments:write` as well as `refunds:write`; the refund's transfer reversal has `status` `pending`, `reversing`, `done` (`reversal_ids`), `failed` (`failure_message`) or `skipped`, and 404 for a refund without `reverse_transfers`; each reversal it made has `refund_id`; event `refund_transfer_reversal.failed`; Java `RefundCreateParams.builder().reverseTransfers(true)` and `refunds().transferReversal(refundId)`, PHP `'reverse_transfers' => true` and `$client->refunds->transferReversal($refundId)`) | `paymesh.refunds.create({ reverse_transfers: true })`, `paymesh.refunds.transferReversal(refundId)` | `RefundCreateParams.ReverseTransfers`, `client.Refunds.TransferReversal(ctx, refundID)` | `client.refunds.create(reverse_transfers=True)`, `client.refunds.transfer_reversal(refund_id)` |
| Statements of recipients (`transfer_entries`: what reached each recipient, and with a negative `amount` what was taken back; filters `from`, `to` (not included), `recipient_id`, `transfer_id`, `currency`; `transfer_totals`: what each received in a period of at most 366 days, or with `group_by` `currency` what all of them did; Java `transfers().listEntries(params)` / `listTotals(params)`, PHP `$client->transfers->listEntries([...])` / `listTotals([...])`) | `paymesh.transfers.listEntries` / `listTotals` | `client.Transfers.ListEntries` / `ListTotals` | `client.transfers.list_entries` / `list_totals` |
| Customer data export (access request: queues an export of all the customer's personal data, in clear; scopes `exports:write` and `customers:read_pii`; download it with `GET /v1/admin/exports/{id}/download` once `completed`) | `paymesh.customers.exportData` | `client.Customers.ExportData` | `client.customers.export_data` |
| Mandate debit | `paymesh.mandates.createExecution` | `client.Mandates.CreateExecution` | `client.mandates.create_execution` |
| Dispute evidence (send `submit: true` to submit it to the provider; otherwise it is saved as a draft) | `paymesh.disputes.submitEvidence` | `client.Disputes.SubmitEvidence` | `client.disputes.submit_evidence` |
| Dispute defence reasons (Adyen: send one as `defense_reason`, with `document_types` for the files) | `paymesh.disputes.listDefenseReasons` | `client.Disputes.ListDefenseReasons` | `client.disputes.list_defense_reasons` |
| Admin | `paymesh.admin.connections.list()` | `client.Admin.Connections.List` | `client.admin.connections.list()` |
| Message endpoints (SMS/WhatsApp to customers: PayMesh posts each message to your https endpoint, which sends it with your own provider; `secret` only in the create response; also `update`, `delete`, `test`) | `paymesh.admin.messageEndpoints.create` | `client.Admin.MessageEndpoints.Create` | `client.admin.message_endpoints.create` |
| Customer messages sent (masked number, no text; filter by `status`, `object_id`) | `paymesh.admin.customerMessages.list` | `client.Admin.CustomerMessages.List` / `Iter` | `client.admin.customer_messages.list` |
| Report schedules (a summary or an export e-mailed to members every day, week or month; also `list`, `retrieve`, `update` (`status` `paused` pauses it, `currency` `""` goes back to the account's), `delete`, `send` now and the runs; `listRecipients` gives who may receive a kind; Java `admin().reportSchedules()`, PHP `$client->admin->reportSchedules`) | `paymesh.admin.reportSchedules.create` / `listRuns` / `listRecipients` | `client.Admin.ReportSchedules.Create` / `IterRuns` / `ListRecipients` | `client.admin.report_schedules.create` / `list_runs` / `list_recipients` |
| Webhook | `paymesh.webhooks.constructEvent` | `webhook.ConstructEvent` | `paymesh.Webhook.construct_event` |
| Customer message received by your message endpoint (signed like a webhook with the endpoint's secret; Java `Webhook.constructCustomerMessage`, PHP `Webhook::constructCustomerMessage`) | `paymesh.webhooks.constructCustomerMessage` | `webhook.ConstructCustomerMessage` | `paymesh.Webhook.construct_customer_message` |

## Quick starts

- [Node / TypeScript](./node/README.md)
- [Go](./go/README.md)
- [Python](./python/README.md)

## Testing the SDKs

```bash
cd sdks/node   && npm install && npm run build && npm test
cd sdks/go     && go vet ./... && go test ./...
cd sdks/python && python3 -m venv .venv && .venv/bin/pip install -e '.[dev]' && .venv/bin/pytest
cd sdks/php    && composer install && vendor/bin/phpunit
cd sdks/java   && mvn -B verify
```

`make sdk-test` runs all five and skips PHP or Java when `composer` or `mvn` is not installed.
The PHP suite fails on any deprecation or notice. The Java build compiles with `--release 11`,
so code that needs a newer JDK does not build.
