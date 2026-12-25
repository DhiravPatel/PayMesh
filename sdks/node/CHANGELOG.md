# Changelog

All notable changes to `@paymesh/node` are documented here. The SDK follows semver independently of
the PayMesh API version.

## Unreleased

- `subscriptions.refundCredit` (`SubscriptionCreditRefundParams`, `SubscriptionCreditRefund`): refund the credit an
  ended subscription had left; `Subscription.refundable_credit` shows it.
- `subscriptions.changeMandate` (`SubscriptionMandateChangeParams`) and `subscriptions.cancelMandateChange`:
  move a subscription to another mandate; `Subscription.pending_mandate` shows a move waiting for approval.
- The constructor throws for a plain `http://` `baseUrl` with a host other than localhost, 127.0.0.1 or
  ::1; `allowInsecureHttp: true` allows it on a trusted network.
- An id of `"."` or `".."` throws a `TypeError` (fetch would resolve it to another endpoint).
- `admin.goLive.get()`: the go-live report (`GoLiveReport`): what the live environment and the server
  still need before real payments, item by item. Needs a live secret key.
- `admin.connections.enableSkippingCheck`, and `skip_check`/`skip_check_reason` on
  `ConnectionCreateParams`: a live connection is enabled only after its connection check, or with a reason.
- `paymentPages` and `paymentPageOrders`: public pages with items, stock and your own questions, and
  the orders made on them.
- `batches`: create many payment links or refunds in one request.
- Event types `payment_page_order.paid` and `batch.completed`; `CheckoutSession.payment_page_id` and
  `payment_link_id`.
- Discount codes on payment pages: `Coupon.applies_to` (`subscriptions`, `payment_pages`; on `coupons.create`
  and `coupons.update`), `PaymentPage.allow_coupons` (on `paymentPages.create` and `update`) and
  `PaymentPageOrder.discount` (`coupon_id`, `code`, `amount`), also in `payment_page_order.paid` events.
- `admin.reportSchedules`: a summary of the business or an export of the records e-mailed to members of
  the account every day, week or month (`create`, `list`, `retrieve`, `update` with `status: "paused"` to
  pause and `currency: ""` to go back to the account's currency, `delete`, `send` to send one now,
  `listRuns`, `listRecipients({ kind })` for the members who may receive a kind of report); types
  `ReportSchedule`, `ReportRun` and `ReportRecipient`.
- `qrCodes`: UPI QR codes customers scan to pay (`create`, `retrieve`, `list` with `status`, `usage` and
  `reference` filters, `close`, `testPayment` to pay a sandbox code in test mode); types `QRCode`,
  `QRCodeCreateParams`, `QRCodeListParams` and `QRCodeTestPaymentParams`. `Payment.qr_code_id`, the
  `qr_code_id` filter of `payments.list`, and event types `qr_code.created` and `qr_code.closed`.
- `virtualAccounts`: bank account numbers (with IFSC) and UPI IDs customers pay into (`create`, `retrieve`,
  `list` with `status`, `customer_id` and `reference` filters, `close`, `testTransfer` to credit a sandbox account
  in test mode); types `VirtualAccount`, `VirtualBankAccount`, `VirtualAccountCreateParams`,
  `VirtualAccountListParams` and `VirtualAccountTestTransferParams`. `Payment.virtual_account_id`, the
  `virtual_account_id` filter of `payments.list`, event types `virtual_account.created` and
  `virtual_account.closed`, and `PaymentMethod.details` typed as `PaymentMethodReportedDetails` with the
  `bank_transfer` details of a credit (`mode`, `payer_account_last4`, `payer_ifsc`) and their flat copies.
- `transferRecipients` and `transfers`: split payments, parts of a captured payment sent on to recipient
  accounts at the provider (Razorpay Route linked accounts, or any id on the sandbox). `transferRecipients`:
  `create`, `retrieve`, `update` (rename, metadata, `status: "disabled"` / `"active"`), `list` with `status` and
  `reference` filters. `transfers`: `create(paymentId, { transfers })` (up to 10, returns a `TransferList`),
  `retrieve`, `list` with `payment_id`, `recipient_id` and `status` filters, `reverse`, `listReversals`, `hold`,
  `release`. Types `TransferRecipient`, `Transfer`, `TransferReversal`, `TransferList`, `TransferCreateItem` and
  their params; event types `transfer.processed`, `transfer.failed` and `transfer.reversed`.
- Split plans: `transfers` (a list of `TransferPlanItem`, each with `amount` or `percent`, `on_hold`, `hold_days`
  and `description`) on `payments.create`, `checkout.sessions.create` and `paymentLinks.create`, and on the
  `CheckoutSession` and `PaymentLink` objects; PayMesh makes the transfers once the payment is captured.
  `transfers.retrievePlan(paymentId)` returns the payment's `TransferPlan` (`status` `pending`, `done`, `failed` or
  `skipped`, `transfer_ids`, `failure_message`); event type `transfer_plan.failed`.
- Refunds that take transfers back: `reverse_transfers` on `refunds.create` reverses the payment's transfers in
  proportion to the refund once it has succeeded. `refunds.transferReversal(id)` returns the refund's
  `RefundTransferReversal` (`status` `pending`, `reversing`, `done`, `failed` or `skipped`, `reversal_ids`,
  `failure_message`); `TransferReversal.refund_id`; event type `refund_transfer_reversal.failed`.
- Statements of recipients: `transfers.listEntries` (`TransferEntry`, what reached recipients and what was taken back)
  and `transfers.listTotals` (`TransferTotal`, what each received in a period); export objects `transfers` and
  `transfer_entries`.
- Split plans of recurring payments and payment pages: `transfers` on `subscriptions.create` and `update`,
  `paymentPages.create` and `update` (`null` ends the plan) and `mandates.createExecution`, and on the `Subscription`
  and `PaymentPage` objects.
- Split plans in more places: `transfers` on `paymentLinks.update` (`null` ends the plan) and on the items of a
  payment page (an item's own plan), and `reverse_transfers` on the rows of a `refunds` batch.

## 0.1.0 (2026-12-04)

Initial release.

- `PayMesh` client (default export) for Node 20+, Bun and Deno; fetch-based, zero runtime dependencies,
  ESM + CommonJS builds with type declarations.
- Default `PayMesh-Version: 2026-12-01`, overridable per client (`apiVersion`) and per request.
- Resources: payments, checkout sessions, refunds, customers (+ saved payment methods), payment links,
  mandates, disputes, events, and the `admin` namespace (adapters, connections, routing policies and
  simulation, routing decisions, webhook endpoints, event redelivery, API keys, reconciliation, analytics).
- Automatic UUID v4 `Idempotency-Key` on every mutating call, reused across SDK retries.
- Retries (max 2) on connection errors/timeouts, `409 idempotency_request_in_progress`, `429` and `5xx`,
  with exponential backoff, full jitter and `Retry-After` support.
- Timeouts: 10 s reads, 30 s writes (configurable).
- Typed errors: `InvalidRequestError`, `AuthenticationError`, `PermissionError`, `RateLimitError`,
  `IdempotencyError`, `PaymentError`, `APIError`, `ConnectionError`, `SignatureVerificationError`.
- Auto-paging lists (`for await`), `Page.nextPage()`, `PagePromise.toArray()`.
- Webhook helpers: `constructEvent`, `verifySignature`, `generateSignature`, `generateTestHeaders`.
- Request options: `idempotencyKey`, `apiVersion`, `timeout`, `tenant` (`PayMesh-Tenant`), `headers`,
  `maxRetries`, `signal`.
