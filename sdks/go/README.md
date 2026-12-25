# paymesh-go

The official Go SDK for the [PayMesh](../../docs/PayMesh_Specification.md) payment
orchestration API.

- Module: `github.com/paymesh/paymesh-go`
- Go 1.22 or newer, standard library only
- Default API version: `PayMesh-Version: 2026-12-01`
- No telemetry: the SDK sends only `User-Agent: paymesh-go/0.1.0` and `PayMesh-Client: go/0.1.0`

## Install

```bash
# not published yet: use a checkout of this repository
go mod edit -require=github.com/paymesh/paymesh-go@v0.0.0 \
  -replace=github.com/paymesh/paymesh-go=/path/to/paymesh/sdks/go
```

## Quick start (about 10 minutes against the sandbox)

You need a running PayMesh (for example `paymesh sandbox start` or `docker compose up`), a
test secret key (`sk_test_...`) and, for webhooks, an endpoint secret (`whsec_...`).

```bash
export PAYMESH_SECRET_KEY=sk_test_...
export PAYMESH_WEBHOOK_SECRET=whsec_...
```

### 1. Create a payment

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	paymesh "github.com/paymesh/paymesh-go"
)

func main() {
	ctx := context.Background()
	orderID := fmt.Sprintf("order_%d", time.Now().Unix()) // your own id, new for every payment
	client := paymesh.NewClient(os.Getenv("PAYMESH_SECRET_KEY"),
		paymesh.WithBaseURL("http://localhost:8080")) // self-hosted

	p, err := client.Payments.Create(ctx, &paymesh.PaymentCreateParams{
		Amount:   250000, // ₹2,500.00 in paise
		Currency: "INR",
		OrderID:  orderID,
		PaymentMethod: &paymesh.PaymentMethod{
			Type: paymesh.MethodUPI,
			UPI:  &paymesh.UPIOptions{Flow: paymesh.UPIIntent},
		},
		Customer:  &paymesh.CustomerInput{Name: "Customer", Email: "customer@example.com"},
		ReturnURL: "https://merchant.example/payment-result",
	}, paymesh.WithIdempotencyKey(orderID+"-attempt-1"))
	if err != nil {
		var apiErr *paymesh.Error
		if errors.As(err, &apiErr) && apiErr.Code == "routing_no_eligible_provider" {
			log.Fatalf("no eligible provider: %s (request %s)", apiErr.Message, apiErr.RequestID)
		}
		log.Fatal(err)
	}
	fmt.Println(p.ID, p.Status)
}
```

A decline is **not** an error: the call succeeds and `p.Status` is `failed` with
`p.FailureCode` set.

### 2. Handle `next_action` / `checkout_url`

```go
switch p.Status {
case paymesh.PaymentStatusRequiresCustomerAction:
	// Simplest: redirect the customer to the PayMesh-hosted page that handles every next action.
	redirectTo(p.CheckoutURL)

	// Or drive it yourself:
	if na := p.NextAction; na != nil {
		switch na.Type {
		case paymesh.NextActionUPIIntent:
			openDeepLink(na.UPIIntent.IntentURL)
		case paymesh.NextActionUPIQR:
			renderQR(na.UPIQR.QRPayload)
		case paymesh.NextActionRedirect:
			redirectTo(na.Redirect.URL)
		default:
			redirectTo(p.CheckoutURL) // unknown/new action types: fall back to hosted checkout
		}
	}
case paymesh.PaymentStatusSucceeded:
	fulfil(p.OrderID)
case paymesh.PaymentStatusProcessing:
	// outcome may be uncertain (p.OutcomeUncertain); wait for the webhook
}
```

The browser-side status is only a hint: confirm through the webhook or `Payments.Retrieve`.

### 3. Verify webhooks

```go
import "github.com/paymesh/paymesh-go/webhook"

func paymeshWebhook(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20)) // raw body, not re-encoded JSON
	ev, err := webhook.ConstructEvent(body,
		r.Header.Get("PayMesh-Signature"), r.Header.Get("PayMesh-Timestamp"),
		os.Getenv("PAYMESH_WEBHOOK_SECRET"))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if alreadyProcessed(ev.ID) { // events are at-least-once: dedupe on ev.ID
		w.WriteHeader(http.StatusOK)
		return
	}
	switch ev.Type {
	case "payment.succeeded":
		p, _ := ev.Data.Payment()
		fulfil(p.OrderID) // p.LateSuccess may be true: fulfil or refund
	case "payment.failed":
		p, _ := ev.Data.Payment()
		markFailed(p.OrderID)
	}
	w.WriteHeader(http.StatusOK)
}
```

`ConstructEvent` accepts every `v1=` value in the header (several during secret rotation),
rejects timestamps more than 300 s from now (`webhook.WithTolerance` to change), compares
in constant time and returns `*webhook.SignatureVerificationError` on failure
(`errors.Is(err, webhook.ErrTimestampOutside)`, `ErrSignatureMismatch`, ...).
For tests, `webhook.GenerateTestHeaders(payload, time.Now(), secret)` signs a payload.

A message endpoint receives customer messages signed the same way, with its own secret:
`webhook.ConstructCustomerMessage(body, sig, ts, secret)` verifies one and returns a
`*paymesh.CustomerMessagePayload` (`Text` for SMS; `Template` and `Variables` for WhatsApp; dedupe on `ID`).

### 4. Refund

```go
r, err := client.Refunds.Create(ctx, &paymesh.RefundCreateParams{
	PaymentID: p.ID,
	Amount:    paymesh.Int64(50000), // omit for the full remaining amount
	Reason:    "requested_by_customer",
})
// r.Status: pending | processing | succeeded | failed | unknown; refund.* webhooks follow.
```

## Resources

| Field | Methods |
|---|---|
| `Payments` | `Create`, `Retrieve`, `List`, `Iter`, `Confirm`, `Capture`, `Cancel`, `Sync`, `Review`, `Timeline` |
| `Checkout.Sessions` | `Create`, `Retrieve`, `Expire` |
| `Refunds` | `Create`, `Retrieve`, `List`, `Iter`, `Sync`, `Cancel` |
| `Customers` | `Create`, `Retrieve`, `Update`, `Delete`, `List`, `Iter`, `ListPaymentMethods`, `IterPaymentMethods`, `DeletePaymentMethod`, `ExportData` |
| `CustomerPortal.Sessions` | `Create`, `Expire` |
| `PaymentLinks` | `Create`, `Retrieve`, `Update`, `List`, `Iter`, `Activate`, `Deactivate`, `Send` |
| `PaymentPages` | `Create`, `Retrieve`, `Update`, `List`, `Iter`, `Activate`, `Deactivate` |
| `PaymentPageOrders` | `Retrieve`, `List`, `Iter` |
| `Batches` (many payment links or refunds at once) | `Create`, `Retrieve`, `List`, `Iter`, `ListRows`, `IterRows`, `Cancel` |
| `QRCodes` (UPI QR codes customers scan to pay) | `Create`, `Retrieve`, `List`, `Iter`, `Close`, `TestPayment` |
| `VirtualAccounts` (bank account numbers and UPI IDs customers pay into) | `Create`, `Retrieve`, `List`, `Iter`, `Close`, `TestTransfer` |
| `TransferRecipients` (accounts payments are transferred to) | `Create`, `Retrieve`, `Update`, `List`, `Iter` |
| `Transfers` (split payments) | `Create` (for a payment), `Retrieve`, `List`, `Iter`, `Reverse`, `ListReversals`, `Hold`, `Release`, `RetrievePlan` (for a payment) |
| `Mandates` | `Create`, `Retrieve`, `List`, `Iter`, `CreateExecution`, `Pause`, `Resume`, `Revoke` |
| `Invoices` | `Create` (for a payment), `Retrieve`, `List`, `Iter`, `CreateCreditNote` |
| `Disputes` | `List`, `Iter`, `Retrieve`, `SubmitEvidence`, `ListDefenseReasons`, `Accept`, `RecordAccepted` |
| `Events` | `List`, `Iter`, `Retrieve` |
| `Admin.Adapters` | `List` |
| `Admin.Connections` | `Create`, `Retrieve`, `List`, `Iter`, `Update`, `Validate`, `RotateCredentials`, `Disable`, `Enable`, `Health`, `OverrideHealth`, `Capabilities` |
| `Admin.RoutingPolicies` | `Create`, `Retrieve`, `List`, `Iter`, `Update`, `Validate`, `Activate`, `Rollback`, `Versions`, `Simulate` |
| `Admin.RoutingDecisions` | `List`, `Retrieve`, `Replay` |
| `Admin.WebhookEndpoints` | `Create`, `Retrieve`, `List`, `Iter`, `Update`, `Delete`, `RotateSecret`, `Test`, `Pause`, `Resume`, `Deliveries`, `IterDeliveries` |
| `Admin.MessageEndpoints` (SMS/WhatsApp to customers through your provider; `Secret` only from `Create`) | `Create`, `List`, `Update`, `Delete`, `Test` |
| `Admin.CustomerMessages` | `List`, `Iter` |
| `Admin.ReportSchedules` (a summary or an export e-mailed to members every day, week or month) | `Create`, `List`, `Iter`, `Retrieve`, `Update`, `Delete`, `Send`, `ListRuns`, `IterRuns`, `ListRecipients` (members who may receive a kind) |
| `Admin.Events` | `Redeliver` |
| `Admin.APIKeys` | `Create`, `List`, `Iter`, `Roll`, `Delete` |
| `Admin.Reconciliation` | `CreateRun`, `RetrieveRun`, `ListRuns`, `IterRuns`, `ListItems`, `IterItems`, `ResolveItem`, `FeeAudit` |
| `Admin.Analytics` | `Overview`, `Summary`, `Timeseries`, `SubscriptionMetrics` (MRR, ARR, churn per period), `ListMRRMovements`, `IterMRRMovements`, `Revenue` (volume, refunds, disputes, fees vs the period before), `Breakdown` (by method, provider, card network, failure code, hour, ...), `Customers`, `Funnel` |

Every params struct embeds `paymesh.Params`; `Params.Extra` adds top-level body fields the
SDK does not model yet. Enum types (`PaymentStatus`, `NextActionType`, ...) are plain
strings: new server values decode fine, so always keep a `default` branch.

### Payment pages

```go
page, err := client.PaymentPages.Create(ctx, &paymesh.PaymentPageCreateParams{
	Title: "Winter fair", Currency: "INR",
	Items: []paymesh.PaymentPageItemInput{
		{Name: "Ticket", Amount: 50000, MaxQuantity: 5, Stock: paymesh.Int64(200)},
	},
	Fields: []paymesh.PaymentPageField{{Key: "company", Label: "Company"}},
})
// share page.URL

// Items and Fields replace the whole list; send an item with its ID to keep its sales.
ticket := page.Items[0].Input()
ticket.Stock = nil // no limit
page, err = client.PaymentPages.Update(ctx, page.ID, &paymesh.PaymentPageUpdateParams{
	Items:          []paymesh.PaymentPageItemInput{ticket, {Name: "Poster", Amount: 20000}},
	Fields:         []paymesh.PaymentPageField{}, // empty, not nil: no questions
	ButtonText:     paymesh.String(""),           // the default text
	ClearExpiresAt: true,
})

orders := client.PaymentPageOrders.Iter(ctx, &paymesh.PaymentPageOrderListParams{
	PaymentPageID: page.ID, Status: paymesh.PaymentPageOrderPaid,
	Expand: []string{"customer_pii"}, // the customer and their answers; needs customers:read_pii
})
```

With `AllowCoupons` a page asks for a discount code: one of the account's coupons whose
`AppliesTo` lists `payment_pages` (such a coupon needs a `Code`). An order's `Discount` says what
it took off; `Amount` is after it:

```go
_, err = client.Coupons.Create(ctx, &paymesh.CouponCreateParams{Code: "FAIR10", Name: "Fair",
	PercentOff: 1000, Duration: paymesh.CouponOnce,
	AppliesTo: []string{paymesh.CouponAppliesToPaymentPages}, // nil: subscriptions only
})
page, err = client.PaymentPages.Update(ctx, page.ID, &paymesh.PaymentPageUpdateParams{
	AllowCoupons: paymesh.Bool(true), // Bool(false) stops asking
})
order, err := client.PaymentPageOrders.Retrieve(ctx, "ppo_...", nil)
if err == nil && order.Discount != nil {
	fmt.Println(order.Discount.Code, order.Discount.Amount, order.Amount)
}
```

### Batches

```go
batch, err := client.Batches.Create(ctx, &paymesh.BatchCreateParams{
	Type: paymesh.BatchRefunds,
	Rows: []any{ // up to 1,000 and 256 KiB; PaymentLinkCreateParams for type payment_links
		paymesh.BatchRefundRow{OrderID: "order_12345", RefundReference: "R-1"},
		paymesh.BatchRefundRow{PaymentID: "pay_...", Amount: paymesh.Int64(5000), RefundReference: "R-2"},
	},
})
// A mistake in any row creates nothing: see (*paymesh.Error).Details["rows"]. Otherwise wait for
// the batch.completed webhook, then read what failed:
rows := client.Batches.IterRows(ctx, batch.ID, &paymesh.BatchRowListParams{Status: paymesh.BatchRowFailed})
```

### UPI QR codes

A code takes payments from any UPI app; each payment is a payment with `QRCodeID`. A multiple-use code
without `Amount` lets the customer type the amount (`QRCode.Amount` is then nil); a single-use code needs
one. Lists leave out `SVG`, so retrieve a code for its image:

```go
qr, err := client.QRCodes.Create(ctx, &paymesh.QRCodeCreateParams{
	Usage: paymesh.QRCodeMultipleUse, Currency: "INR", Name: "Counter 1", Reference: "COUNTER-1",
})
fmt.Println(qr.Status, qr.SVG, qr.ImageURL) // active, the image to print
// Test mode: pay a sandbox code as a customer would.
_, err = client.QRCodes.TestPayment(ctx, qr.ID, &paymesh.QRCodeTestPaymentParams{Amount: 25000})
payments := client.Payments.Iter(ctx, &paymesh.PaymentListParams{QRCodeID: qr.ID})
_, err = client.QRCodes.Close(ctx, qr.ID) // qr_code.closed follows; ev.Data.QRCode() decodes it
```

### Virtual accounts

A virtual account is a bank account number with IFSC, or a UPI ID, that customers pay into from their own
bank (NEFT, RTGS, IMPS or UPI). Each credit is a payment with `VirtualAccountID`; a bank transfer has
`PaymentMethod.Details["bank_transfer"]` (`mode`, `payer_account_last4`, `payer_ifsc`):

```go
va, err := client.VirtualAccounts.Create(ctx, &paymesh.VirtualAccountCreateParams{
	Receivers:  []paymesh.VirtualAccountReceiver{paymesh.ReceiverBankAccount, paymesh.ReceiverVPA},
	CustomerID: "cus_01J...", Name: "Acme Traders", Reference: "ACME-2026",
})
fmt.Println(va.Status, va.BankAccount.AccountNumber, va.BankAccount.IFSC, va.VPA) // give these to your customer
// Test mode: credit a sandbox account as the customer's bank would.
_, err = client.VirtualAccounts.TestTransfer(ctx, va.ID, &paymesh.VirtualAccountTestTransferParams{Amount: 2500000, Mode: paymesh.TransferRTGS})
credits := client.Payments.Iter(ctx, &paymesh.PaymentListParams{VirtualAccountID: va.ID})
_, err = client.VirtualAccounts.Close(ctx, va.ID) // virtual_account.closed follows; ev.Data.VirtualAccount() decodes it
```

### Transfers (split payments)

A transfer sends part of a captured payment on to a recipient account at the same provider (Razorpay Route
linked accounts), for a marketplace's sellers; what is not transferred stays with you. Add each recipient once,
then split a payment that has `succeeded`, up to 10 transfers at once:

```go
seller, err := client.TransferRecipients.Create(ctx, &paymesh.TransferRecipientCreateParams{
	ProviderAccountID: "acc_GRWKk7qQsLnDjX", Name: "Seller A", Reference: "seller-a",
})
until := time.Now().Add(7 * 24 * time.Hour)
transfers, err := client.Transfers.Create(ctx, "pay_01J...", &paymesh.TransferCreateParams{
	Transfers: []paymesh.TransferCreateItem{
		{RecipientID: seller.ID, Amount: 60000, Description: "Order 1042"},
		{RecipientID: "trcp_01K...", Amount: 30000, OnHold: true, HoldUntil: &until}, // held until delivery
	},
})
for _, t := range transfers.Data {
	fmt.Println(t.ID, t.Status) // pending or processed; failed (FailureCode); creating when the provider did not answer
}
_, err = client.Transfers.Release(ctx, transfers.Data[1].ID)
rev, err := client.Transfers.Reverse(ctx, transfers.Data[0].ID, &paymesh.TransferReversalParams{Amount: 20000}) // nil: all that is left
// transfer.processed, transfer.failed and transfer.reversed follow; ev.Data.Transfer() decodes them
```

Or give a split plan when the payment is made (`Transfers` on `PaymentCreateParams`,
`CheckoutSessionCreateParams` and `PaymentLinkCreateParams`; a link passes it to every payment made with it).
PayMesh makes the transfers once the payment is captured. Each item has an `Amount` or a `Percent` of the
captured amount (a `float64`, at most two decimals); links whose amount varies take percentages only:

```go
link, err := client.PaymentLinks.Create(ctx, &paymesh.PaymentLinkCreateParams{
	Amount: 50000, Currency: "INR", Description: "Handmade lamp",
	Transfers: []paymesh.TransferPlanItem{
		{RecipientID: seller.ID, Percent: 87.5},
		{RecipientID: "trcp_01K...", Amount: 2000, OnHold: true, HoldDays: 7}, // released 7 days after it is made
	},
})
plan, err := client.Transfers.RetrievePlan(ctx, "pay_01J...") // a payment made with the link
fmt.Println(plan.Status, plan.TransferIDs, plan.FailureMessage) // pending, done, failed or skipped
// transfer_plan.failed follows a plan that could not be carried out; ev.Data.TransferPlan() decodes it
```

Subscriptions and payment pages carry a plan too (`Percent` only), which splits every payment. An update of either, or
of a payment link, replaces the plan, and `RemoveTransfers` ends it. An item of a page can have `Transfers` of its own,
which split what is paid for that item in place of the page's. `MandateExecutionParams.Transfers` splits a single debit:

```go
sub, err := client.Subscriptions.Update(ctx, "sub_01J...", &paymesh.SubscriptionUpdateParams{
	Transfers: []paymesh.TransferPlanItem{{RecipientID: seller.ID, Percent: 80}}, // payments that start from now on
})
sub, err = client.Subscriptions.Update(ctx, sub.ID, &paymesh.SubscriptionUpdateParams{RemoveTransfers: true})
```

A refund with `ReverseTransfers` takes the payment's transfers back in proportion to it once it has succeeded
(all that is left of them when it completes the payment's refunds and every one asked for it):

```go
refund, err := client.Refunds.Create(ctx, &paymesh.RefundCreateParams{PaymentID: "pay_01J...", Amount: paymesh.Int64(25000), ReverseTransfers: true})
rev, err := client.Refunds.TransferReversal(ctx, refund.ID)
fmt.Println(rev.Status, rev.ReversalIDs, rev.FailureMessage) // pending, reversing, done, failed or skipped
// refund_transfer_reversal.failed follows reversals that could not be made; ev.Data.RefundTransferReversal() decodes it
```

What each recipient received in a period (`IterEntries` gives the lines of one recipient's statement):

```go
totals, err := client.Transfers.IterTotals(ctx, &paymesh.TransferTotalListParams{From: &from, To: &to}).All() // To is not included
for _, t := range totals {
	fmt.Println(t.RecipientName, t.Currency, t.Net)
}
```

## Pagination

```go
page, err := client.Payments.List(ctx, &paymesh.PaymentListParams{
	ListParams: paymesh.ListParams{Limit: 50},
	Created:    &paymesh.TimeRange{Gte: &since},
})
// page.Data, page.HasMore, page.NextCursor

it := client.Payments.Iter(ctx, &paymesh.PaymentListParams{Status: paymesh.PaymentStatusSucceeded})
for it.Next() {
	p := it.Current()
	_ = p
}
if err := it.Err(); err != nil { /* ... */ }
```

`Iter` fetches pages lazily with `starting_after=<next_cursor>`.

## Errors

Non-2xx responses return `*paymesh.Error` (`Kind`, `Type`, `Code`, `Message`, `Param`,
`RequestID`, `Retryable`, `HTTPStatus`, `DocURL`, `Provider`, `Details`, `Raw`, `Header`).
Network failures return `*paymesh.ConnectionError`.

| Spec error class | Go check | When |
|---|---|---|
| `IdempotencyError` | `errors.Is(err, paymesh.ErrIdempotency)` | `idempotency_key_reused`, `idempotency_request_in_progress`, `idempotency_key_required` |
| `AuthenticationError` | `paymesh.ErrAuthentication` | 401 |
| `PermissionError` | `paymesh.ErrPermission` | 403 |
| `RateLimitError` | `paymesh.ErrRateLimit` | 429 |
| `PaymentError` (extra) | `paymesh.ErrPayment` | 402 (`risk_blocked`, `decline_as_error`) |
| `InvalidRequestError` | `paymesh.ErrInvalidRequest` | 400/404/409/413/422 |
| `APIError` | `paymesh.ErrAPI` | 5xx, provider errors, unparseable responses |
| `ConnectionError` | `paymesh.ErrConnection` / `*paymesh.ConnectionError` | DNS, refused, reset, timeout |

## Idempotency, retries and timeouts

- Every `POST`/`PUT`/`PATCH`/`DELETE` carries an `Idempotency-Key`. Pass your own with
  `paymesh.WithIdempotencyKey(...)` (recommended: derived from your order and attempt), or
  the SDK generates a UUID v4 per call.
- The SDK retries up to 2 times (`WithMaxRetries`) **with the same key** and only on
  connection errors/timeouts, `409 idempotency_request_in_progress`, `429` and `5xx`.
  Validation errors are never retried. Backoff is exponential with full jitter (base 500 ms,
  cap 8 s, `WithRetryBackoff`); a `Retry-After` header of up to 60 s is honoured.
- Timeouts per attempt: 30 s for mutating calls (`WithWriteTimeout`), 10 s for reads
  (`WithReadTimeout`); per call with `WithTimeout`. The `context.Context` you pass bounds the
  whole call including retries.

## Options

| Option | Client (`NewClient`) | Per request |
|---|---|---|
| `WithBaseURL(url)` | yes | |
| `WithInsecureHTTP()`: allow `http://` for a host other than localhost (refused otherwise: `Client.Err()` and every call report it) | yes | |
| `WithHTTPClient(*http.Client)` | yes | |
| `WithReadTimeout(d)`, `WithWriteTimeout(d)`, `WithRetryBackoff(base, max)` | yes | |
| `WithIdempotencyKey(key)` | | yes |
| `WithTimeout(d)` | | yes |
| `WithAPIVersion(v)` (`PayMesh-Version`) | yes | yes |
| `WithTenant(id)` (`PayMesh-Tenant`, platform act-as) | yes | yes |
| `WithHeader(k, v)` | yes | yes |
| `WithMaxRetries(n)` | yes | yes |

## Supported versions

Go 1.22 and newer (tested with the latest release). SDK versions follow semver independently
of the API version; each release pins a default `PayMesh-Version`.

## Development

```bash
cd sdks/go
go vet ./...
go test ./...
```
