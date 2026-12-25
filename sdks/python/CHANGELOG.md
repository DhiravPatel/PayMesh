# Changelog

All notable changes to the `paymesh` Python SDK. The SDK follows semantic versioning,
independently of the PayMesh API version.

## Unreleased

### Added

- `subscriptions.refund_credit()`: refund the credit an ended subscription had left;
  `Subscription.refundable_credit` shows it.
- `subscriptions.change_mandate()` and `subscriptions.cancel_mandate_change()`: move a subscription to
  another mandate; `Subscription.pending_mandate` shows a move waiting for approval.
- `Client`/`AsyncClient` raise `ValueError` for a plain `http://` `base_url` with a host other than
  localhost, 127.0.0.1 or ::1; `allow_insecure_http=True` allows it on a trusted network.
- A path ID of `"."` or `".."` raises `ValueError`.
- `admin.go_live.get()`: the go-live report: what the live environment and the server still need
  before real payments, item by item. Needs a live secret key.
- `admin.connections.enable(id, skip_check=True, skip_check_reason=...)`, and the same two fields on
  `admin.connections.create`: a live connection is enabled only after its connection check, or with a reason.
- `client.payment_pages` and `client.payment_page_orders`: public pages with items, stock and your
  own questions, and the orders made on them.
- `client.batches`: create many payment links or refunds in one request.
- Events `payment_page_order.paid` and `batch.completed`; `CheckoutSession.payment_page_id` and
  `payment_link_id`.
- Discount codes on payment pages: `Coupon.applies_to` (`CouponAppliesTo`; on `coupons.create` and
  `coupons.update`), `PaymentPage.allow_coupons` (on `payment_pages.create` and `update`) and
  `PaymentPageOrder.discount` (`PaymentPageOrderDiscount`: `coupon_id`, `code`, `amount`), also in
  `payment_page_order.paid` events.
- `client.admin.report_schedules`: a summary of the business or an export of the records e-mailed to
  members of the account every day, week or month (`create`, `list`, `retrieve`, `update` with
  `status="paused"` to pause and `currency=""` to go back to the account's currency, `delete`
  returning a `DeletedObject`, `send` to send one now, `list_runs`, `list_recipients(kind=...)` for
  the members who may receive a kind of report); models `ReportSchedule`, `ReportRun` and
  `ReportRecipient`, constants `ReportScheduleKind`,
  `ReportScheduleFrequency`, `ReportScheduleStatus` and `ReportRunStatus`.
- `client.qr_codes`: UPI QR codes customers scan to pay (`create`, `retrieve`, `list` with `status`,
  `usage` and `reference` filters, `close`, `test_payment` to pay a sandbox code in test mode); model
  `QRCode`, constants `QRCodeStatus`, `QRCodeUsage` and `QRCodeCloseReason`. `Payment.qr_code_id`,
  the `qr_code_id` filter of `payments.list`, and events `qr_code.created` and `qr_code.closed`.
- `client.virtual_accounts`: bank account numbers (with IFSC) and UPI IDs customers pay into (`create`,
  `retrieve`, `list` with `status`, `customer_id` and `reference` filters, `close`, `test_transfer` to
  credit a sandbox account in test mode); models `VirtualAccount` and `VirtualBankAccount`, constants
  `VirtualAccountStatus`, `VirtualAccountReceiver`, `VirtualAccountCloseReason` and `BankTransferMode`.
  `Payment.virtual_account_id`, the `virtual_account_id` filter of `payments.list`, events
  `virtual_account.created` and `virtual_account.closed`, and `payment_method.details` as a
  `ReportedMethodDetails` with the `bank_transfer` details of a credit (`BankTransferDetails`: `mode`,
  `payer_account_last4`, `payer_ifsc`) and their flat copies.
- Transfers (split payments): `client.transfer_recipients` for the provider accounts payments are sent
  to (`create`, `retrieve`, `list` with `status` and `reference` filters, `update` to rename, change
  metadata, disable or enable) and `client.transfers` (`create(payment_id, transfers=[...])` returning
  the transfers made as a complete `Page`, `retrieve`, `list` with `payment_id`, `recipient_id` and
  `status` filters, `reverse`, `list_reversals`, `hold`, `release`); models `TransferRecipient`,
  `Transfer` and `TransferReversal`, constants `TransferRecipientStatus`, `TransferStatus` and
  `TransferReversalStatus`, and events `transfer.processed`, `transfer.failed` and `transfer.reversed`.
- Split plans: `transfers=[...]` (each item with `recipient_id`, `amount` or `percent` as a `float`,
  `on_hold`, `hold_days`, `description`) on `payments.create`, `checkout.sessions.create` and
  `payment_links.create`, and `transfers` on `CheckoutSession` and `PaymentLink` (a list of
  `TransferPlanItem`); PayMesh makes the transfers once the payment is captured.
  `client.transfers.retrieve_plan(payment_id)` returns the `TransferPlan` (`status`, `transfer_ids`,
  `failure_message`); constants `TransferPlanStatus`, event `transfer_plan.failed` (`EventType.TRANSFER_PLAN_FAILED`)
  decoded to a `TransferPlan`.
- Refunds that take transfers back: `reverse_transfers=True` on `refunds.create` reverses the payment's
  transfers in proportion to the refund once it has succeeded. `client.refunds.transfer_reversal(refund_id)`
  returns the `RefundTransferReversal` (`status`, `reversal_ids`, `failure_message`); constants
  `RefundTransferReversalStatus`, `TransferReversal.refund_id`, event `refund_transfer_reversal.failed`
  (`EventType.REFUND_TRANSFER_REVERSAL_FAILED`) decoded to a `RefundTransferReversal`.
- Statements of recipients: `client.transfers.list_entries` (`TransferEntry`, what reached recipients and what was
  taken back) and `client.transfers.list_totals` (`TransferTotal`, what each received in a period);
  `ExportObject.TRANSFERS` and `TRANSFER_ENTRIES`.
- Split plans of recurring payments and payment pages: `transfers=[...]` on `subscriptions.create` and
  `update`, `payment_pages.create` and `update` (`None` ends the plan) and `mandates.create_execution`, and on
  `Subscription` and `PaymentPage`.
- Split plans in more places: `transfers` on `payment_links.update` (`None` ends the plan) and on the items of a
  payment page (an item's own plan; `PaymentPageItem.transfers`), and `reverse_transfers` on the rows of a
  `refunds` batch.

## 0.1.0 — 2026-12-04

Initial release. Pins `PayMesh-Version: 2026-12-01`.

### Added

- `paymesh.Client` (sync) and `paymesh.AsyncClient` (async) on `httpx`, Python 3.9+.
- Resources: payments, checkout sessions, refunds, customers (+ saved payment methods), payment
  links, mandates (+ executions), disputes, events, and the `admin` namespace (adapters,
  connections, routing policies + simulation, routing decisions, webhook endpoints + deliveries,
  event redelivery, API keys, reconciliation, analytics).
- Typed response models (dict subclasses with attribute access, tolerant of unknown fields and
  enum values) and typed keyword arguments (`TypedDict` + `Unpack`); ships `py.typed`.
- Automatic UUID v4 `Idempotency-Key` on every mutating call, reused across retries.
- Network retries (max 2) on connection errors, `409 idempotency_request_in_progress`, `429` and
  `5xx` with exponential backoff, full jitter and `Retry-After` support.
- Default timeouts: 10 s for reads, 30 s for mutating calls; configurable per client and per call.
- Per-call request options: `idempotency_key`, `paymesh_version`, `timeout`, `tenant`,
  `extra_headers`, `max_retries`.
- Typed errors: `InvalidRequestError`, `IdempotencyError`, `AuthenticationError`,
  `PermissionError`, `RateLimitError`, `PaymentError`, `APIError`, `ConnectionError`,
  `SignatureVerificationError`.
- Cursor pagination with `Page.auto_paging_iter()` (sync and async).
- `paymesh.Webhook.construct_event` / `verify_signature` / `generate_signature` /
  `generate_test_headers` (multiple `v1=` signatures during secret rotation, 300 s tolerance).
