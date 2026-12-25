# Changelog

All notable changes to `github.com/paymesh/paymesh-go` are documented here. The SDK follows
semantic versioning independently of the PayMesh API version.

## Unreleased

- `Subscriptions.RefundCredit` (`SubscriptionCreditRefundParams`, `SubscriptionCreditRefund`): refund the credit an
  ended subscription had left; `Subscription.RefundableCredit` shows it.
- `Subscriptions.ChangeMandate` (`SubscriptionMandateChangeParams`) and `Subscriptions.CancelMandateChange`:
  move a subscription to another mandate; `Subscription.PendingMandate` shows a move waiting for approval.
- A base URL with plain `http://` for a host other than localhost, 127.0.0.1 or ::1 is refused: every
  call returns the error and `Client.Err` reports it. `WithInsecureHTTP()` allows it on a trusted network.
- An ID of `""`, `"."` or `".."` in a path is refused before anything is sent.
- `Admin.GoLive.Get`: the go-live report (`GoLiveReport`): what the live environment and the server
  still need before real payments, item by item. Needs a live secret key.
- `Admin.Connections.EnableSkippingCheck`, and `SkipCheck`/`SkipCheckReason` on `ConnectionCreateParams`:
  a live connection is enabled only after its connection check, or with a reason.
- `PaymentPages` and `PaymentPageOrders`: public pages with items, stock and your own questions,
  and the orders made on them.
- `Batches`: create many payment links or refunds in one request.
- `Event.Data.PaymentPageOrder()` and `.Batch()` for the `payment_page_order.paid` and
  `batch.completed` events; `CheckoutSession.PaymentPageID` and `.PaymentLinkID`.
- Discount codes on payment pages: `Coupon.AppliesTo` (`CouponAppliesToSubscriptions`,
  `CouponAppliesToPaymentPages`; also on `CouponCreateParams` and `CouponUpdateParams`),
  `PaymentPage.AllowCoupons` (on `PaymentPageCreateParams`, and `*bool` on
  `PaymentPageUpdateParams` so `Bool(false)` is sent) and `PaymentPageOrder.Discount`
  (`PaymentPageOrderDiscount`: `CouponID`, `Code`, `Amount`), also in `payment_page_order.paid` events.
- `Admin.ReportSchedules`: a summary of the business or an export of the records e-mailed to members
  of the account every day, week or month (`Create`, `List`/`Iter`, `Retrieve`, `Update` with
  `Status: ReportSchedulePaused` to pause, `Delete` returning a `DeletedObject`, `Send` to send one
  now, `ListRuns`/`IterRuns`, `ListRecipients` for the members who may receive a kind of report);
  types `ReportSchedule`, `ReportRun`, `ReportRecipient` and the `ReportScheduleKind`,
  `ReportScheduleFrequency`, `ReportScheduleStatus` and `ReportRunStatus` constants. `Hour` is an
  `*int` on the params so `Int(0)` (midnight) is sent, and `ReportScheduleUpdateParams.Currency` a
  `*string` so `String("")` (back to the account's currency) is sent.
- `QRCodes`: UPI QR codes customers scan to pay (`Create`, `Retrieve`, `List`/`Iter` with `Status`,
  `Usage` and `Reference` filters, `Close`, `TestPayment` to pay a sandbox code in test mode); types
  `QRCode` (`Amount` is `*int64`, nil when the customer types the amount), `QRCodeCreateParams`,
  `QRCodeListParams`, `QRCodeTestPaymentParams` and the `QRCodeStatus`, `QRCodeUsage` and
  `QRCodeCloseReason` constants. `Payment.QRCodeID`, `PaymentListParams.QRCodeID`, and
  `Event.Data.QRCode()` for the `qr_code.created` and `qr_code.closed` events.
- `VirtualAccounts`: bank account numbers (with IFSC) and UPI IDs customers pay into (`Create`,
  `Retrieve`, `List`/`Iter` with `Status`, `CustomerID` and `Reference` filters, `Close`, `TestTransfer`
  to credit a sandbox account in test mode); types `VirtualAccount` (with `BankAccount`, a
  `*VirtualBankAccount`), `VirtualAccountCreateParams`, `VirtualAccountListParams`,
  `VirtualAccountTestTransferParams` and the `VirtualAccountStatus`, `VirtualAccountReceiver`,
  `VirtualAccountCloseReason` and `BankTransferMode` constants. `Payment.VirtualAccountID`,
  `PaymentListParams.VirtualAccountID`, and `Event.Data.VirtualAccount()` for the
  `virtual_account.created` and `virtual_account.closed` events. A credit's bank transfer details are in
  `PaymentMethod.Details["bank_transfer"]` (`mode`, `payer_account_last4`, `payer_ifsc`).
- Transfers (split payments): `TransferRecipients`, the accounts at the provider (Razorpay Route linked
  accounts) payments can be transferred to (`Create`, `Retrieve`, `Update` to rename, change metadata or
  disable and enable again, `List`/`Iter` with `Status` and `Reference` filters), and `Transfers`
  (`Create(ctx, paymentID, params)` sends parts of a captured payment to up to 10 recipients and returns
  a `*List[Transfer]`, `Retrieve`, `List`/`Iter` with `PaymentID`, `RecipientID` and `Status` filters,
  `Reverse`, `ListReversals`, `Hold`, `Release`); types `TransferRecipient`, `Transfer` (`HoldUntil`
  and `ProcessedAt` are `*time.Time`), `TransferReversal`, `TransferRecipientCreateParams`,
  `TransferRecipientUpdateParams` (an empty, non-nil `Metadata` clears it), `TransferRecipientListParams`,
  `TransferCreateParams` with `TransferCreateItem`, `TransferListParams`, `TransferReversalParams`,
  `TransferHoldParams` and the `TransferRecipientStatus`, `TransferStatus` and `TransferReversalStatus`
  constants. `Event.Data.Transfer()` for the `transfer.processed`, `transfer.failed` and
  `transfer.reversed` events.
- Split plans: `Transfers []TransferPlanItem` (`RecipientID`, `Amount` or `Percent` as a `float64`,
  `OnHold`, `HoldDays`, `Description`) on `PaymentCreateParams`, `CheckoutSessionCreateParams` and
  `PaymentLinkCreateParams`, and on `CheckoutSession` and `PaymentLink`; PayMesh makes the transfers once
  the payment is captured. `Transfers.RetrievePlan(ctx, paymentID)` returns the payment's `TransferPlan`
  (`Status` with the `TransferPlanStatus` constants, `TransferIDs`, `FailureMessage`);
  `Event.Data.TransferPlan()` for the `transfer_plan.failed` event.
- Refunds that take transfers back: `RefundCreateParams.ReverseTransfers` reverses the payment's transfers
  in proportion to the refund once it has succeeded. `Refunds.TransferReversal(ctx, refundID)` returns the
  refund's `RefundTransferReversal` (`Status` with the `RefundTransferReversalStatus` constants,
  `ReversalIDs`, `FailureMessage`); `TransferReversal.RefundID`; `Event.Data.RefundTransferReversal()` for
  the `refund_transfer_reversal.failed` event.
- Statements of recipients: `Transfers.ListEntries`/`IterEntries` (`TransferEntry`, what reached recipients and what
  was taken back) and `Transfers.ListTotals`/`IterTotals` (`TransferTotal`, what each received in a period);
  `ExportTransfers`, `ExportTransferEntries` and `ExportFilters.RecipientID`.
- Split plans of recurring payments and payment pages: `Transfers` on `SubscriptionCreateParams`,
  `SubscriptionUpdateParams` (`RemoveTransfers` ends the plan), `MandateExecutionParams`,
  `PaymentPageCreateParams` and `PaymentPageUpdateParams` (`RemoveTransfers`), and on `Subscription` and
  `PaymentPage`.
- Split plans in more places: `Transfers` and `RemoveTransfers` on `PaymentLinkUpdateParams`; `Transfers` on
  `PaymentPageItemInput` (`RemoveTransfers` ends it) and `PaymentPageItem` (an item's own plan); and
  `BatchRefundRow.ReverseTransfers`.

## 0.1.0 — 2026-12-04

Initial release. Default `PayMesh-Version: 2026-12-01`.

- `paymesh.NewClient(key, opts...)` with resources `Payments`, `Checkout.Sessions`, `Refunds`,
  `Customers` (+ saved payment methods), `PaymentLinks`, `Mandates`, `Disputes`, `Events` and
  `Admin` (adapters, connections, routing policies + simulate, routing decisions, webhook
  endpoints, event redelivery, API keys, reconciliation, analytics).
- Typed models for every documented object; enums tolerate unknown values.
- Automatic UUID v4 `Idempotency-Key` on mutating calls, reused across SDK retries.
- Retries (max 2) only on connection errors, `409 idempotency_request_in_progress`, `429` and
  `5xx`, exponential backoff with full jitter, `Retry-After` honoured.
- Timeouts: 30 s for mutating calls, 10 s for reads (configurable, per-request override).
- `*paymesh.Error` with `Kind` and `errors.Is` sentinels for `InvalidRequestError`,
  `AuthenticationError`, `PermissionError`, `RateLimitError`, `IdempotencyError`,
  `PaymentError`, `APIError`; `*paymesh.ConnectionError` for network failures.
- Auto-paging iterators (`Iter`) over cursor pagination.
- Package `webhook`: `ConstructEvent`, `VerifySignature`, `GenerateSignature`,
  `GenerateTestHeaders`, rotation-aware (multiple `v1=` values), 300 s tolerance.
- Request options: idempotency key, API version, timeout, `PayMesh-Tenant`, extra headers,
  max retries.
