package paymesh

import (
	"encoding/json"
	"time"
)

// Enumerations are plain string types. The API may add new values at any time
// (04 §4.1): unknown values decode without error and should be handled with a
// default branch.

// PaymentStatus is the payment state (03 §3.6).
type PaymentStatus string

// Payment statuses.
const (
	PaymentStatusCreated                PaymentStatus = "created"
	PaymentStatusRequiresReview         PaymentStatus = "requires_review"
	PaymentStatusRequiresCustomerAction PaymentStatus = "requires_customer_action"
	PaymentStatusProcessing             PaymentStatus = "processing"
	PaymentStatusAuthorized             PaymentStatus = "authorized"
	PaymentStatusSucceeded              PaymentStatus = "succeeded"
	PaymentStatusFailed                 PaymentStatus = "failed"
	PaymentStatusCancelled              PaymentStatus = "cancelled"
	PaymentStatusExpired                PaymentStatus = "expired"
)

// IsTerminal reports whether the status is terminal (late success may still move
// failed/expired/cancelled payments to succeeded).
func (s PaymentStatus) IsTerminal() bool {
	switch s {
	case PaymentStatusSucceeded, PaymentStatusFailed, PaymentStatusCancelled, PaymentStatusExpired:
		return true
	}
	return false
}

// AttemptStatus is a payment attempt state (03 §3.7).
type AttemptStatus string

// Attempt statuses.
const (
	AttemptStatusInitialized    AttemptStatus = "initialized"
	AttemptStatusRequestSent    AttemptStatus = "request_sent"
	AttemptStatusRequiresAction AttemptStatus = "requires_action"
	AttemptStatusProcessing     AttemptStatus = "processing"
	AttemptStatusAuthorized     AttemptStatus = "authorized"
	AttemptStatusSucceeded      AttemptStatus = "succeeded"
	AttemptStatusFailed         AttemptStatus = "failed"
	AttemptStatusCancelled      AttemptStatus = "cancelled"
	AttemptStatusExpired        AttemptStatus = "expired"
	AttemptStatusUnknown        AttemptStatus = "unknown"
)

// PaymentMethodType is the payment method family.
type PaymentMethodType string

// Payment method types.
const (
	MethodUPI              PaymentMethodType = "upi"
	MethodCard             PaymentMethodType = "card"
	MethodNetbanking       PaymentMethodType = "netbanking"
	MethodWallet           PaymentMethodType = "wallet"
	MethodEMI              PaymentMethodType = "emi"
	MethodBNPL             PaymentMethodType = "bnpl"
	MethodBankTransfer     PaymentMethodType = "bank_transfer"
	MethodPaylater         PaymentMethodType = "paylater"
	MethodInternationalAPM PaymentMethodType = "international_apm"
)

// UPIFlow is the UPI flow.
type UPIFlow string

// UPI flows.
const (
	UPIIntent  UPIFlow = "intent"
	UPIQR      UPIFlow = "qr"
	UPICollect UPIFlow = "collect"
)

// CaptureMethod controls automatic or manual capture.
type CaptureMethod string

// Capture methods.
const (
	CaptureAutomatic CaptureMethod = "automatic"
	CaptureManual    CaptureMethod = "manual"
)

// RefundStatusSummary is the payment-level refund_status.
type RefundStatusSummary string

// Payment refund_status values.
const (
	RefundStatusNone    RefundStatusSummary = "none"
	RefundStatusPartial RefundStatusSummary = "partial"
	RefundStatusFull    RefundStatusSummary = "full"
)

// NextActionType is the kind of client action required (03 §3.8).
type NextActionType string

// Next action types.
const (
	NextActionRedirect            NextActionType = "redirect"
	NextActionUPIIntent           NextActionType = "upi_intent"
	NextActionUPIQR               NextActionType = "upi_qr"
	NextActionUPICollectPending   NextActionType = "upi_collect_pending"
	NextActionSDKHandoff          NextActionType = "sdk_handoff"
	NextActionDisplayBankTransfer NextActionType = "display_bank_transfer"
	NextActionAwaitOTP            NextActionType = "await_otp"
)

// RefundStatus is a refund state (03 §3.11).
type RefundStatus string

// Refund statuses.
const (
	RefundPending    RefundStatus = "pending"
	RefundProcessing RefundStatus = "processing"
	RefundSucceeded  RefundStatus = "succeeded"
	RefundFailed     RefundStatus = "failed"
	RefundUnknown    RefundStatus = "unknown"
	RefundCancelled  RefundStatus = "cancelled"
)

// MandateStatus is a mandate state (03 §3.12).
type MandateStatus string

// Mandate statuses.
const (
	MandateCreated                MandateStatus = "created"
	MandateRequiresCustomerAction MandateStatus = "requires_customer_action"
	MandatePendingConfirmation    MandateStatus = "pending_confirmation"
	MandateActive                 MandateStatus = "active"
	MandatePaused                 MandateStatus = "paused"
	MandateRevoked                MandateStatus = "revoked"
	MandateExpired                MandateStatus = "expired"
	MandateFailed                 MandateStatus = "failed"
)

// DisputeStatus is a dispute state (03 §3.13).
type DisputeStatus string

// Dispute statuses.
const (
	DisputeNeedsResponse        DisputeStatus = "needs_response"
	DisputeUnderReview          DisputeStatus = "under_review"
	DisputeWon                  DisputeStatus = "won"
	DisputeLost                 DisputeStatus = "lost"
	DisputeAccepted             DisputeStatus = "accepted"
	DisputeWarningNeedsResponse DisputeStatus = "warning_needs_response"
	DisputeWarningClosed        DisputeStatus = "warning_closed"
)

// CheckoutSessionStatus is a checkout session state.
type CheckoutSessionStatus string

// Checkout session statuses.
const (
	CheckoutSessionOpen      CheckoutSessionStatus = "open"
	CheckoutSessionComplete  CheckoutSessionStatus = "complete"
	CheckoutSessionExpired   CheckoutSessionStatus = "expired"
	CheckoutSessionCancelled CheckoutSessionStatus = "cancelled"
)

// PaymentLinkAmountType says who sets the amount of a payment link.
type PaymentLinkAmountType string

// Payment link amount types.
const (
	// LinkAmountFixed links take Amount.
	LinkAmountFixed PaymentLinkAmountType = "fixed"
	// LinkAmountCustomerChoice links let the customer choose the amount; Amount is the suggestion.
	LinkAmountCustomerChoice PaymentLinkAmountType = "customer_choice"
)

// ---- payment method ----

// PaymentMethod is the payment method object (04 §4.3.2). In responses it mirrors
// the request (UPI VPA masked as payer_vpa_masked) and adds Details.
type PaymentMethod struct {
	Type         PaymentMethodType    `json:"type"`
	UPI          *UPIOptions          `json:"upi,omitempty"`
	Card         *CardOptions         `json:"card,omitempty"`
	Netbanking   *NetbankingOptions   `json:"netbanking,omitempty"`
	Wallet       *WalletOptions       `json:"wallet,omitempty"`
	EMI          *EMIOptions          `json:"emi,omitempty"`
	BNPL         *BNPLOptions         `json:"bnpl,omitempty"`
	BankTransfer *BankTransferOptions `json:"bank_transfer,omitempty"`
	// Details holds provider-reported masked method details (responses only).
	Details map[string]any `json:"details,omitempty"`
}

// UnmarshalJSON accepts both the object form and the string shorthand ("upi").
func (m *PaymentMethod) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*m = PaymentMethod{Type: PaymentMethodType(s)}
		return nil
	}
	type alias PaymentMethod
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*m = PaymentMethod(a)
	return nil
}

// UPIOptions are UPI method options.
type UPIOptions struct {
	Flow           UPIFlow `json:"flow,omitempty"`
	VPA            string  `json:"vpa,omitempty"`
	PayerVPAMasked string  `json:"payer_vpa_masked,omitempty"`
}

// CardOptions are card method options.
type CardOptions struct {
	Token             string `json:"token,omitempty"`
	NetworkPreference string `json:"network_preference,omitempty"`
	Installments      *int   `json:"installments,omitempty"`
	ProviderHosted    bool   `json:"provider_hosted,omitempty"`
}

// NetbankingOptions are net banking options.
type NetbankingOptions struct {
	BankCode string `json:"bank_code,omitempty"`
}

// WalletOptions are wallet options.
type WalletOptions struct {
	Provider string `json:"provider,omitempty"`
}

// EMIOptions are EMI options.
type EMIOptions struct {
	Kind         string `json:"kind,omitempty"`
	TenureMonths int    `json:"tenure_months,omitempty"`
	BankCode     string `json:"bank_code,omitempty"`
}

// BNPLOptions are buy-now-pay-later options.
type BNPLOptions struct {
	Provider string `json:"provider,omitempty"`
}

// BankTransferOptions are bank transfer options.
type BankTransferOptions struct {
	Kind string `json:"kind,omitempty"`
}

// ---- next action ----

// NextAction describes what the client must do (03 §3.8). Exactly one of the
// type-specific fields is set, matching Type. checkout_url on the payment handles
// every next action if you prefer a redirect.
type NextAction struct {
	Type                NextActionType             `json:"type"`
	Redirect            *RedirectAction            `json:"redirect,omitempty"`
	UPIIntent           *UPIIntentAction           `json:"upi_intent,omitempty"`
	UPIQR               *UPIQRAction               `json:"upi_qr,omitempty"`
	UPICollectPending   *UPICollectPendingAction   `json:"upi_collect_pending,omitempty"`
	SDKHandoff          *SDKHandoffAction          `json:"sdk_handoff,omitempty"`
	DisplayBankTransfer *DisplayBankTransferAction `json:"display_bank_transfer,omitempty"`
	AwaitOTP            *AwaitOTPAction            `json:"await_otp,omitempty"`
}

// RedirectAction: redirect the customer.
type RedirectAction struct {
	URL        string            `json:"url"`
	Method     string            `json:"method,omitempty"`
	FormFields map[string]string `json:"form_fields,omitempty"`
}

// UPIIntentAction: open the UPI deep link on mobile.
type UPIIntentAction struct {
	IntentURL       string            `json:"intent_url"`
	AppSpecificURLs map[string]string `json:"app_specific_urls,omitempty"`
}

// UPIQRAction: render a UPI QR code.
type UPIQRAction struct {
	QRPayload  string     `json:"qr_payload"`
	QRImageURL string     `json:"qr_image_url,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// UPICollectPendingAction: customer must approve a collect request.
type UPICollectPendingAction struct {
	VPAMasked string     `json:"vpa_masked,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// SDKHandoffAction: a provider client SDK must complete the payment.
type SDKHandoffAction struct {
	Provider      string          `json:"provider"`
	ClientPayload json.RawMessage `json:"client_payload,omitempty"`
	SDKMinVersion string          `json:"sdk_min_version,omitempty"`
}

// DisplayBankTransferAction: show bank transfer instructions.
type DisplayBankTransferAction struct {
	AccountNumber string     `json:"account_number,omitempty"`
	IFSC          string     `json:"ifsc,omitempty"`
	Routing       string     `json:"routing,omitempty"`
	Reference     string     `json:"reference,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

// AwaitOTPAction: collect an OTP from the customer.
type AwaitOTPAction struct {
	OTPLength   int `json:"otp_length,omitempty"`
	ResendAfter int `json:"resend_after,omitempty"`
}

// ---- payment ----

// Payment is a payment object (04 §4.3.1).
type Payment struct {
	ID                  string              `json:"id"`
	Object              string              `json:"object"`
	OrderID             string              `json:"order_id"`
	Amount              int64               `json:"amount"`
	Currency            string              `json:"currency"`
	Status              PaymentStatus       `json:"status"`
	OutcomeUncertain    bool                `json:"outcome_uncertain"`
	PaymentMethod       *PaymentMethod      `json:"payment_method,omitempty"`
	CaptureMethod       CaptureMethod       `json:"capture_method,omitempty"`
	Provider            string              `json:"provider,omitempty"`
	ConnectionID        string              `json:"connection_id,omitempty"`
	NextAction          *NextAction         `json:"next_action,omitempty"`
	CheckoutURL         string              `json:"checkout_url,omitempty"`
	ReceiptURL          string              `json:"receipt_url,omitempty"` // the customer's receipt page, once succeeded
	AmountCapturable    int64               `json:"amount_capturable"`
	AmountCaptured      int64               `json:"amount_captured"`
	AmountRefunded      int64               `json:"amount_refunded"`
	AmountRefundPending int64               `json:"amount_refund_pending"`
	RefundStatus        RefundStatusSummary `json:"refund_status,omitempty"`
	LateSuccess         bool                `json:"late_success"`
	// CaptureFailed: the provider took back a capture, so the money did not arrive.
	CaptureFailed     bool              `json:"capture_failed,omitempty"`
	DuplicateDetected bool              `json:"duplicate_detected,omitempty"`
	FailureCode       string            `json:"failure_code,omitempty"`
	FailureMessage    string            `json:"failure_message,omitempty"`
	CustomerID        string            `json:"customer_id,omitempty"`
	MandateID         string            `json:"mandate_id,omitempty"`
	CheckoutSessionID string            `json:"checkout_session_id,omitempty"`
	QRCodeID          string            `json:"qr_code_id,omitempty"`         // the UPI QR code the customer paid with
	VirtualAccountID  string            `json:"virtual_account_id,omitempty"` // the virtual account the customer paid into
	Description       string            `json:"description,omitempty"`
	ReturnURL         string            `json:"return_url,omitempty"`
	Simulated         bool              `json:"simulated,omitempty"`
	ExpiresAt         *time.Time        `json:"expires_at,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	Livemode          bool              `json:"livemode"`
	Metadata          map[string]string `json:"metadata,omitempty"`
	// Attempts is populated with expand[]=attempts.
	Attempts []PaymentAttempt `json:"attempts,omitempty"`
	// Refunds is populated with expand[]=refunds.
	Refunds []Refund `json:"refunds,omitempty"`
}

// PaymentAttempt is one provider attempt of a payment.
type PaymentAttempt struct {
	ID              string        `json:"id"`
	Object          string        `json:"object"`
	Sequence        int           `json:"sequence"`
	Provider        string        `json:"provider"`
	ConnectionID    string        `json:"connection_id"`
	Status          AttemptStatus `json:"status"`
	ReachedProvider string        `json:"reached_provider,omitempty"`
	ReachedCustomer string        `json:"reached_customer,omitempty"`
	FailureCode     string        `json:"failure_code,omitempty"`
	FailureCategory string        `json:"failure_category,omitempty"`
	FailoverReason  string        `json:"failover_reason,omitempty"`
	// ThreeDSRequested: PayMesh asked the provider to run 3-D Secure on this attempt.
	ThreeDSRequested bool `json:"three_ds_requested,omitempty"`
	// ReattemptReason is set on a same-connection re-attempt that is not a failover
	// (authentication_required: re-attempted with 3-D Secure).
	ReattemptReason   string `json:"reattempt_reason,omitempty"`
	ProviderPaymentID string `json:"provider_payment_id,omitempty"`
	ProviderOrderID   string `json:"provider_order_id,omitempty"`
	// DuplicateProviderPaymentIDs are further charges of the same provider order.
	DuplicateProviderPaymentIDs []string   `json:"duplicate_provider_payment_ids,omitempty"`
	DuplicateCapture            bool       `json:"duplicate_capture,omitempty"`
	ProviderReference           string     `json:"provider_reference,omitempty"`
	RRN                         string     `json:"rrn,omitempty"`
	UTR                         string     `json:"utr,omitempty"`
	ARN                         string     `json:"arn,omitempty"`
	CreatedAt                   time.Time  `json:"created_at"`
	RequestSentAt               *time.Time `json:"request_sent_at,omitempty"`
	CompletedAt                 *time.Time `json:"completed_at,omitempty"`
}

// Timeline is the payment timeline (14 §14.2).
type Timeline struct {
	PaymentID string          `json:"payment_id"`
	Entries   []TimelineEntry `json:"entries"`
}

// TimelineEntry is one timeline row. Kind is one of routing, attempt,
// observation, failover, inquiry, event, webhook_delivery, inbound_webhook, refund.
type TimelineEntry struct {
	At        time.Time      `json:"at"`
	Kind      string         `json:"kind"`
	AttemptID string         `json:"attempt_id,omitempty"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
}

// ---- refund ----

// Refund is a refund object (04 §4.5.1).
// SubscriptionCreditRefund is the answer of SubscriptionsService.RefundCredit.
type SubscriptionCreditRefund struct {
	Object           string    `json:"object"`
	SubscriptionID   string    `json:"subscription_id"`
	Amount           int64     `json:"amount"` // what Refunds pay back
	Currency         string    `json:"currency"`
	Refunds          []*Refund `json:"refunds"`
	RefundableCredit int64     `json:"refundable_credit"` // still left to refund
}

type Refund struct {
	ID               string       `json:"id"`
	Object           string       `json:"object"`
	PaymentID        string       `json:"payment_id"`
	Amount           int64        `json:"amount"`
	Currency         string       `json:"currency"`
	Status           RefundStatus `json:"status"`
	Provider         string       `json:"provider,omitempty"`
	ProviderRefundID string       `json:"provider_refund_id,omitempty"`
	// ProviderPaymentID is set when the refund returns a duplicate charge.
	ProviderPaymentID string            `json:"provider_payment_id,omitempty"`
	SpeedRequested    string            `json:"speed_requested,omitempty"`
	SpeedProcessed    string            `json:"speed_processed,omitempty"`
	ARN               string            `json:"arn,omitempty"`
	UTR               string            `json:"utr,omitempty"`
	RRN               string            `json:"rrn,omitempty"`
	Reason            string            `json:"reason,omitempty"`
	RefundReference   string            `json:"refund_reference,omitempty"`
	FailureCode       string            `json:"failure_code,omitempty"`
	Origin            string            `json:"origin,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	Livemode          bool              `json:"livemode"`
}

// ---- checkout session ----

// CheckoutSessionUI configures the hosted/embedded checkout.
type CheckoutSessionUI struct {
	Mode   string            `json:"mode,omitempty"`
	Locale string            `json:"locale,omitempty"`
	Theme  map[string]string `json:"theme,omitempty"`
}

// CheckoutSession is a checkout session (cs_...).
type CheckoutSession struct {
	ID             string                `json:"id"`
	Object         string                `json:"object"`
	Status         CheckoutSessionStatus `json:"status"`
	Amount         int64                 `json:"amount"`
	Currency       string                `json:"currency"`
	OrderID        string                `json:"order_id"`
	AllowedMethods []PaymentMethodType   `json:"allowed_methods,omitempty"`
	MethodOrder    []PaymentMethodType   `json:"method_order,omitempty"`
	URL            string                `json:"url"`
	// ClientSecret is returned only by the create call.
	ClientSecret  string             `json:"client_secret,omitempty"`
	PaymentID     string             `json:"payment_id,omitempty"`
	PaymentLinkID string             `json:"payment_link_id,omitempty"` // the payment link that opened it
	PaymentPageID string             `json:"payment_page_id,omitempty"` // the payment page that opened it
	ReturnURL     string             `json:"return_url,omitempty"`
	UI            *CheckoutSessionUI `json:"ui,omitempty"`
	ExpiresAt     time.Time          `json:"expires_at"`
	CreatedAt     time.Time          `json:"created_at"`
	Livemode      bool               `json:"livemode"`
	Metadata      map[string]string  `json:"metadata,omitempty"`
	Transfers     []TransferPlanItem `json:"transfers,omitempty"` // the split plan, passed to its payment
}

// ---- customer ----

// Customer is a customer object. PII fields are masked unless expanded with
// expand[]=customer_pii and scope customers:read_pii.
type Customer struct {
	ID         string            `json:"id"`
	Object     string            `json:"object"`
	Reference  string            `json:"reference,omitempty"`
	Name       string            `json:"name,omitempty"`
	Email      string            `json:"email,omitempty"`
	Phone      string            `json:"phone,omitempty"`
	TaxID      string            `json:"tax_id,omitempty"`  // masked unless expanded with customer_pii
	Address    *Address          `json:"address,omitempty"` // only state and country unless expanded
	Metadata   map[string]string `json:"metadata,omitempty"`
	Anonymised bool              `json:"anonymised"`
	CreatedAt  time.Time         `json:"created_at"`
	Livemode   bool              `json:"livemode"`
}

// CustomerPortalSession is a link to one customer's portal (cps_...).
type CustomerPortalSession struct {
	ID         string `json:"id"`
	Object     string `json:"object"`
	CustomerID string `json:"customer_id"`
	// URL holds the link's secret; it is returned only by the create call.
	URL       string     `json:"url,omitempty"`
	ReturnURL string     `json:"return_url,omitempty"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	// Status is open while the link works, then expired or revoked.
	Status string `json:"status,omitempty"`
	// AllowDetailsUpdate: the customer can change their details on the page.
	AllowDetailsUpdate bool       `json:"allow_details_update"`
	LastUsedAt         *time.Time `json:"last_used_at,omitempty"`
	Livemode           bool       `json:"livemode"`
	CreatedAt          time.Time  `json:"created_at"`
}

// PaymentMethodToken is a saved payment method (pmt_..., 04 §4.6).
type PaymentMethodToken struct {
	ID                string            `json:"id"`
	Object            string            `json:"object,omitempty"`
	Type              PaymentMethodType `json:"type"`
	Card              *SavedCard        `json:"card,omitempty"`
	ConnectionID      string            `json:"connection_id,omitempty"`
	ProviderTokenKind string            `json:"provider_token_kind,omitempty"`
	Portable          bool              `json:"portable"`
	CustomerID        string            `json:"customer_id,omitempty"`
	// Status is active, or detached in the payment_method.detached event.
	Status    PaymentMethodTokenStatus `json:"status,omitempty"`
	Livemode  bool                     `json:"livemode"`
	CreatedAt *time.Time               `json:"created_at,omitempty"`
}

// PaymentMethodTokenStatus is the state of a saved payment method.
type PaymentMethodTokenStatus string

// Saved payment method statuses.
const (
	PaymentMethodTokenActive PaymentMethodTokenStatus = "active"
	// PaymentMethodTokenDetached is sent only in the payment_method.detached event: the method
	// can no longer be used.
	PaymentMethodTokenDetached PaymentMethodTokenStatus = "detached"
)

// SavedCard holds masked card details of a token.
type SavedCard struct {
	Brand         string `json:"brand,omitempty"`
	Last4         string `json:"last4,omitempty"`
	ExpMonth      int    `json:"exp_month,omitempty"`
	ExpYear       int    `json:"exp_year,omitempty"`
	IssuerCountry string `json:"issuer_country,omitempty"`
}

// ---- export ----

// ExportStatus is the state of a data export.
type ExportStatus string

// Export statuses.
const (
	ExportQueued    ExportStatus = "queued"
	ExportRunning   ExportStatus = "running"
	ExportCompleted ExportStatus = "completed"
	ExportFailed    ExportStatus = "failed"
)

// Export object names. ExportCustomerData is the only object of a customer data export
// (CustomersService.ExportData).
const (
	ExportPayments            = "payments"
	ExportRefunds             = "refunds"
	ExportAttempts            = "attempts"
	ExportEvents              = "events"
	ExportDisputes            = "disputes"
	ExportCustomers           = "customers"
	ExportReconciliationItems = "reconciliation_items"
	ExportInvoices            = "invoices"
	ExportTransfers           = "transfers"
	ExportTransferEntries     = "transfer_entries"
	ExportCustomerData        = "customer_data"
)

// Export formats. ExportFormatJSON is used only by customer data exports.
const (
	ExportFormatCSV   = "csv"
	ExportFormatJSONL = "jsonl"
	ExportFormatJSON  = "json"
)

// Export is a data export (exp_...). Its file is downloaded with
// GET /v1/admin/exports/{id}/download once Status is completed.
type Export struct {
	ID             string         `json:"id"`
	Object         string         `json:"object"`
	Objects        []string       `json:"objects"`
	Format         string         `json:"format"`
	From           time.Time      `json:"from"`
	To             time.Time      `json:"to"`
	Status         ExportStatus   `json:"status"`
	RowCount       int64          `json:"row_count,omitempty"`
	FileID         string         `json:"file_id,omitempty"`
	PIIIncluded    bool           `json:"pii_included"`
	Filters        *ExportFilters `json:"filters,omitempty"`
	FailureMessage string         `json:"failure_message,omitempty"`
	Livemode       bool           `json:"livemode"`
	CreatedAt      time.Time      `json:"created_at"`
	CompletedAt    *time.Time     `json:"completed_at,omitempty"`
	ExpiresAt      *time.Time     `json:"expires_at,omitempty"`
}

// ExportFilters limits the rows of an export. CustomerID is the customer of a customer data export.
type ExportFilters struct {
	ConnectionID string `json:"connection_id,omitempty"`
	Status       string `json:"status,omitempty"`
	Currency     string `json:"currency,omitempty"`
	RecipientID  string `json:"recipient_id,omitempty"` // transfers and transfer_entries
	CustomerID   string `json:"customer_id,omitempty"`
}

// ---- payment link ----

// PaymentLink is a payment link (backed by checkout sessions).
type PaymentLink struct {
	ID             string            `json:"id"`
	Object         string            `json:"object"`
	URL            string            `json:"url"`
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	Description    string            `json:"description,omitempty"`
	Status         string            `json:"status,omitempty"`
	Active         *bool             `json:"active,omitempty"`
	MaxUses        int               `json:"max_uses,omitempty"`
	Uses           int               `json:"uses,omitempty"`
	CustomerNotify json.RawMessage   `json:"customer_notify,omitempty"`
	EmailedAt      *time.Time        `json:"emailed_at,omitempty"` // last e-mail to the customer
	ExpiresAt      *time.Time        `json:"expires_at,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	Livemode       bool              `json:"livemode"`
	Metadata       map[string]string `json:"metadata,omitempty"`

	Reference     string `json:"reference,omitempty"`
	AcceptPartial bool   `json:"accept_partial"` // the customer pays in parts until Amount is paid
	// MinPartialAmount is the least one part may be, except the last.
	MinPartialAmount *int64 `json:"min_partial_amount,omitempty"`
	// AmountPaid is what the link's successful payments add up to, refunds not deducted.
	AmountPaid int64 `json:"amount_paid"`
	// AmountDue is Amount less AmountPaid (at least 0); only for links paid in parts.
	AmountDue          *int64     `json:"amount_due,omitempty"`
	ReminderDays       []int      `json:"reminder_days,omitempty"` // days after creation
	RemindBeforeExpiry bool       `json:"remind_before_expiry"`
	NextReminderAt     *time.Time `json:"next_reminder_at,omitempty"` // nil when none is left
	RemindersSent      int        `json:"reminders_sent"`

	// AmountType is fixed or customer_choice (Amount is then the suggested amount).
	AmountType PaymentLinkAmountType `json:"amount_type,omitempty"`
	MinAmount  *int64                `json:"min_amount,omitempty"` // customer_choice: the least the customer may pay
	MaxAmount  *int64                `json:"max_amount,omitempty"` // customer_choice: the most the customer may pay
	Presets    []int64               `json:"presets,omitempty"`    // customer_choice: amounts offered as buttons, smallest first

	// Transfers is the link's split plan, passed to every payment made with it.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
}

// ---- mandate ----

// Mandate is a recurring payment mandate.
type Mandate struct {
	ID                string         `json:"id"`
	Object            string         `json:"object"`
	CustomerID        string         `json:"customer_id"`
	ConnectionID      string         `json:"connection_id"`
	Provider          string         `json:"provider"`
	Method            *PaymentMethod `json:"method,omitempty"`
	Status            MandateStatus  `json:"status"`
	AmountRule        string         `json:"amount_rule"`
	MaxAmount         int64          `json:"max_amount"`
	Currency          string         `json:"currency"`
	Frequency         string         `json:"frequency"`
	StartAt           *time.Time     `json:"start_at,omitempty"`
	EndAt             *time.Time     `json:"end_at,omitempty"`
	ProviderMandateID string         `json:"provider_mandate_id,omitempty"`
	NextAction        *NextAction    `json:"next_action,omitempty"`
	CheckoutURL       string         `json:"checkout_url,omitempty"`        // page where the customer approves the mandate
	ApproveBy         *time.Time     `json:"approve_by,omitempty"`          // until then the customer can start the approval again
	RevokeRequestedAt *time.Time     `json:"revoke_requested_at,omitempty"` // the provider has not confirmed the revocation yet
	FailureCode       string         `json:"failure_code,omitempty"`
	FailureMessage    string         `json:"failure_message,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	Livemode          bool           `json:"livemode"`
}

// ---- dispute ----

// Dispute is a chargeback or pre-dispute inquiry.
type Dispute struct {
	ID                string        `json:"id"`
	Object            string        `json:"object"`
	PaymentID         string        `json:"payment_id"`
	AttemptID         string        `json:"attempt_id"`
	ConnectionID      string        `json:"connection_id"`
	Provider          string        `json:"provider"`
	ProviderDisputeID string        `json:"provider_dispute_id"`
	Amount            int64         `json:"amount"`
	Currency          string        `json:"currency"`
	Reason            string        `json:"reason"`
	NetworkReasonCode string        `json:"network_reason_code,omitempty"`
	Status            DisputeStatus `json:"status"`
	EvidenceDueBy     *time.Time    `json:"evidence_due_by,omitempty"`
	// EvidenceSubmittedAt is when the evidence was sent (or the merchant answered elsewhere).
	EvidenceSubmittedAt *time.Time       `json:"evidence_submitted_at,omitempty"`
	Evidence            *DisputeEvidence `json:"evidence,omitempty"`
	// Answer is set on a retrieved dispute that needs a response.
	Answer    *DisputeAnswer `json:"answer,omitempty"`
	ClosedAt  *time.Time     `json:"closed_at,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	Livemode  bool           `json:"livemode"`
}

// DisputeEvidence is the saved or submitted evidence.
type DisputeEvidence struct {
	FileIDs   []string          `json:"file_ids"`
	FileTypes map[string]string `json:"file_types,omitempty"`
	Evidence  map[string]string `json:"evidence"`
	// DefenseReason is the provider's defence reason chosen for this answer.
	DefenseReason string `json:"defense_reason,omitempty"`
	// DocumentTypes is the provider's document type of each file, by file ID.
	DocumentTypes map[string]string `json:"document_types,omitempty"`
	// HandledExternally: the merchant answered in the provider's dashboard.
	HandledExternally bool `json:"handled_externally,omitempty"`
	// The provider has not confirmed the submission or acceptance yet.
	SubmissionPendingSince *time.Time `json:"submission_pending_since,omitempty"`
	AcceptPendingSince     *time.Time `json:"accept_pending_since,omitempty"`
}

// DisputeAnswer says how a dispute can be answered through PayMesh.
type DisputeAnswer struct {
	Evidence       bool     `json:"evidence"`
	Accept         bool     `json:"accept"`
	FileTypes      []string `json:"file_types"`
	OneFilePerType bool     `json:"one_file_per_type"`
	FileRequired   bool     `json:"file_required"`
	MaxText        int      `json:"max_text"`
	MaxFileBytes   int64    `json:"max_file_bytes"`
	// DefenseReasons: the evidence needs a DefenseReason from
	// DisputesService.ListDefenseReasons and a document type for each file (DocumentTypes).
	DefenseReasons bool `json:"defense_reasons,omitempty"`
	// NoText: the provider takes documents only; evidence text is refused.
	NoText bool `json:"no_text,omitempty"`
	// ContentTypes lists the file content types the provider takes. Empty means every
	// type PayMesh accepts.
	ContentTypes []string `json:"content_types,omitempty"`
}

// DocumentRequirement says whether a defence reason needs a document type.
type DocumentRequirement string

// Document requirements.
const (
	// DocumentRequired: one file of this type must be given.
	DocumentRequired DocumentRequirement = "required"
	// DocumentOneOrMore: one or more files of this type must be given.
	DocumentOneOrMore DocumentRequirement = "one_or_more"
	// DocumentOptional: at most one file of this type may be given.
	DocumentOptional DocumentRequirement = "optional"
	// DocumentAlternative: one of the alternative types may be given.
	DocumentAlternative DocumentRequirement = "alternative"
)

// DisputeDefenseReason is one of a dispute's defence reasons (Adyen). The evidence names
// one as DisputeEvidenceParams.DefenseReason, and gives each file one of its document
// types. A Required or OneOrMore document must be sent unless Available is true or the
// reason is Satisfied.
type DisputeDefenseReason struct {
	Object string `json:"object"`
	// Code is the provider's code, sent as DisputeEvidenceParams.DefenseReason.
	Code string `json:"code"`
	// Satisfied: the provider already has what this reason needs.
	Satisfied bool                           `json:"satisfied"`
	Documents []DisputeDefenseReasonDocument `json:"documents"`
}

// DisputeDefenseReasonDocument is a document type a defence reason takes.
type DisputeDefenseReasonDocument struct {
	// Code is the provider's document type, used in DisputeEvidenceParams.DocumentTypes.
	Code        string              `json:"code"`
	Requirement DocumentRequirement `json:"requirement"`
	// Available: the provider already holds such a document for this dispute.
	Available bool `json:"available,omitempty"`
}

// ---- event ----

// Event is the unified event envelope (07 §7.2.1), returned by the events API and
// delivered to webhooks.
type Event struct {
	ID         string    `json:"id"`
	Object     string    `json:"object"`
	Type       string    `json:"type"`
	APIVersion string    `json:"api_version"`
	CreatedAt  time.Time `json:"created_at"`
	Livemode   bool      `json:"livemode"`
	TenantID   string    `json:"tenant_id,omitempty"`
	Data       EventData `json:"data"`
	Sequence   int64     `json:"sequence"`
}

// EventData carries the affected object as raw JSON. Decode it with Decode or the
// typed helpers.
type EventData struct {
	Object             json.RawMessage `json:"object"`
	PreviousAttributes map[string]any  `json:"previous_attributes,omitempty"`
	// Attempt is set on payment.attempt_failed.
	Attempt json.RawMessage `json:"attempt,omitempty"`
	// ChangedFields and Via are set on customer.updated: the fields that changed (email,
	// address, ...) and who changed them ("api", or "customer_portal" for the customer). The
	// customer in Object is masked; retrieve it to read the new values.
	ChangedFields []string `json:"changed_fields,omitempty"`
	Via           string   `json:"via,omitempty"`
}

// ObjectType returns data.object.object (for example "payment", "refund").
func (d EventData) ObjectType() string {
	var o struct {
		Object string `json:"object"`
	}
	_ = json.Unmarshal(d.Object, &o)
	return o.Object
}

// Decode unmarshals data.object into v.
func (d EventData) Decode(v any) error { return json.Unmarshal(d.Object, v) }

// Payment decodes data.object as a Payment.
func (d EventData) Payment() (*Payment, error) { return decodeAs[Payment](d.Object) }

// Refund decodes data.object as a Refund.
func (d EventData) Refund() (*Refund, error) { return decodeAs[Refund](d.Object) }

// Mandate decodes data.object as a Mandate.
func (d EventData) Mandate() (*Mandate, error) { return decodeAs[Mandate](d.Object) }

// Dispute decodes data.object as a Dispute.
func (d EventData) Dispute() (*Dispute, error) { return decodeAs[Dispute](d.Object) }

// CheckoutSession decodes data.object as a CheckoutSession.
func (d EventData) CheckoutSession() (*CheckoutSession, error) {
	return decodeAs[CheckoutSession](d.Object)
}

func decodeAs[T any](raw json.RawMessage) (*T, error) {
	v := new(T)
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	return v, nil
}

// ---- shared nested request objects ----

// Address is a postal address.
type Address struct {
	Line1      string `json:"line1,omitempty"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city,omitempty"`
	State      string `json:"state,omitempty"`
	PostalCode string `json:"postal_code,omitempty"`
	Country    string `json:"country,omitempty"`
}

// CustomerInput identifies an existing customer (ID) or describes a new one.
type CustomerInput struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	Phone     string `json:"phone,omitempty"`
	Reference string `json:"reference,omitempty"`
}

// RoutingOverride forces a connection, selects a policy or excludes connections.
type RoutingOverride struct {
	ConnectionID string   `json:"connection_id,omitempty"`
	PolicyID     string   `json:"policy_id,omitempty"`
	Exclude      []string `json:"exclude,omitempty"`
}

// BrowserInfo is passed for 3DS and risk.
type BrowserInfo struct {
	IP           string `json:"ip,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	AcceptHeader string `json:"accept_header,omitempty"`
	Language     string `json:"language,omitempty"`
	ScreenWidth  int    `json:"screen_width,omitempty"`
	ScreenHeight int    `json:"screen_height,omitempty"`
	ColorDepth   int    `json:"screen_color_depth,omitempty"`
}

// TimeRange filters a timestamp field (created[gte]=..., created[lt]=...).
type TimeRange struct {
	Gt  *time.Time `query:"gt"`
	Gte *time.Time `query:"gte"`
	Lt  *time.Time `query:"lt"`
	Lte *time.Time `query:"lte"`
}

// AmountRange filters an amount field (amount[gte]=..., amount[lte]=...).
type AmountRange struct {
	Gt  *int64 `query:"gt"`
	Gte *int64 `query:"gte"`
	Lt  *int64 `query:"lt"`
	Lte *int64 `query:"lte"`
}

// ---- subscriptions ----

// Plan: what a subscription costs and how often it is billed.
type Plan struct {
	ID          string            `json:"id"`
	Object      string            `json:"object"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Amount      int64             `json:"amount"`
	Currency    string            `json:"currency"`
	Frequency   string            `json:"frequency"`
	TrialDays   int               `json:"trial_days"`
	Active      bool              `json:"active"`
	Metadata    map[string]string `json:"metadata"`
	Livemode    bool              `json:"livemode"`
	CreatedAt   time.Time         `json:"created_at"`
}

// Coupon: a discount on the plan's price of subscriptions. PercentOff (basis points) or AmountOff
// in Currency, for Duration once, repeating (DurationPeriods payments) or forever. AppliesTo lists
// where it can be used: CouponAppliesToSubscriptions and/or CouponAppliesToPaymentPages.
type Coupon struct {
	ID              string            `json:"id"`
	Object          string            `json:"object"`
	Code            string            `json:"code,omitempty"`
	Name            string            `json:"name"`
	PercentOff      *int              `json:"percent_off,omitempty"`
	AmountOff       *int64            `json:"amount_off,omitempty"`
	Currency        string            `json:"currency,omitempty"`
	Duration        string            `json:"duration"`
	DurationPeriods *int              `json:"duration_periods,omitempty"`
	MaxRedemptions  *int              `json:"max_redemptions,omitempty"`
	RedeemBy        *time.Time        `json:"redeem_by,omitempty"`
	TimesRedeemed   int               `json:"times_redeemed"`
	Active          bool              `json:"active"`
	AppliesTo       []string          `json:"applies_to,omitempty"`
	Metadata        map[string]string `json:"metadata"`
	Livemode        bool              `json:"livemode"`
	CreatedAt       time.Time         `json:"created_at"`
}

// Subscription: a customer who is billed for a plan on a schedule.
type Subscription struct {
	ID                 string            `json:"id"`
	Object             string            `json:"object"`
	CustomerID         string            `json:"customer_id"`
	PlanID             string            `json:"plan_id"`
	PlanName           string            `json:"plan_name"`
	MandateID          string            `json:"mandate_id"`
	Status             string            `json:"status"`
	Amount             int64             `json:"amount"`
	Currency           string            `json:"currency"`
	Frequency          string            `json:"frequency"`
	StartAt            *time.Time        `json:"start_at,omitempty"`
	TrialDays          int               `json:"trial_days"`
	CurrentPeriodStart *time.Time        `json:"current_period_start,omitempty"`
	CurrentPeriodEnd   *time.Time        `json:"current_period_end,omitempty"`
	NextBillingAt      *time.Time        `json:"next_billing_at,omitempty"`
	TotalCycles        *int              `json:"total_cycles,omitempty"`
	Cycles             int               `json:"cycles"`
	CancelAtPeriodEnd  bool              `json:"cancel_at_period_end"`
	CancelledAt        *time.Time        `json:"cancelled_at,omitempty"`
	CancellationReason string            `json:"cancellation_reason,omitempty"`
	PauseReason        string            `json:"pause_reason,omitempty"`
	NotifyCustomer     bool              `json:"notify_customer"`
	CheckoutURL        string            `json:"checkout_url,omitempty"`
	ManageURL          string            `json:"manage_url,omitempty"` // the customer's page: payments, pay, cancel
	Metadata           map[string]string `json:"metadata"`
	Livemode           bool              `json:"livemode"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
	// PendingAmount is added to the next payment (a credit when negative); PendingLines say why.
	PendingAmount int64              `json:"pending_amount"`
	PendingLines  []SubscriptionLine `json:"pending_lines"`
	// RefundableCredit is the credit an ended subscription had left that is not refunded yet
	// (SubscriptionsService.RefundCredit); 0 while it lives.
	RefundableCredit int64 `json:"refundable_credit"`
	// CouponID reduces the next payments: CouponPeriodsLeft of them, or all when it is nil.
	CouponID          string `json:"coupon_id,omitempty"`
	CouponPeriodsLeft *int   `json:"coupon_periods_left,omitempty"`
	// Transfers split every payment; nil when there is no plan.
	Transfers []TransferPlanItem `json:"transfers,omitempty"`
	// PendingMandate is the mandate the subscription moves to once the customer approves it;
	// nil when no move is waiting.
	PendingMandate *SubscriptionPendingMandate `json:"pending_mandate,omitempty"`
}

// SubscriptionPendingMandate is a mandate move waiting for the customer's approval. Until then
// the subscription debits MandateID.
type SubscriptionPendingMandate struct {
	ID string `json:"id"`
	// ApproveBy: the move is dropped if the customer has not approved the mandate by then.
	ApproveBy time.Time `json:"approve_by"`
	// CheckoutURL is the page where the customer approves the mandate (returned for one
	// subscription).
	CheckoutURL string `json:"checkout_url,omitempty"`
}

// SubscriptionCharge: one billed period of a subscription. Amount 0: a credit paid it (paid, no
// PaymentID).
type SubscriptionCharge struct {
	ID                 string     `json:"id"`
	Object             string     `json:"object"`
	SubscriptionID     string     `json:"subscription_id"`
	PlanID             string     `json:"plan_id"`
	Cycle              int        `json:"cycle"`
	PeriodStart        time.Time  `json:"period_start"`
	PeriodEnd          time.Time  `json:"period_end"`
	Amount             int64      `json:"amount"`
	Currency           string     `json:"currency"`
	Status             string     `json:"status"`
	Attempts           int        `json:"attempts"`
	NextAttemptAt      *time.Time `json:"next_attempt_at,omitempty"`
	PaymentID          string     `json:"payment_id,omitempty"`
	DuplicatePaymentID string     `json:"duplicate_payment_id,omitempty"`
	// PayURL is a page where the customer can pay this failed charge now.
	PayURL         string     `json:"pay_url,omitempty"`
	FailureCode    string     `json:"failure_code,omitempty"`
	FailureMessage string     `json:"failure_message,omitempty"`
	PaidAt         *time.Time `json:"paid_at,omitempty"`
	Livemode       bool       `json:"livemode"`
	CreatedAt      time.Time  `json:"created_at"`
	// Lines add up to Amount: the plan, and what plan changes owe or credit. Empty for older charges.
	Lines []SubscriptionLine `json:"lines"`
}

// SubscriptionLine is one part of a subscription payment. A credit is negative.
type SubscriptionLine struct {
	Description string     `json:"description"`
	Amount      int64      `json:"amount"`
	PeriodStart *time.Time `json:"period_start,omitempty"`
	PeriodEnd   *time.Time `json:"period_end,omitempty"` // exclusive
}

// PlanChangePreview is what a change of plan with proration would add to the next payment.
type PlanChangePreview struct {
	Object string `json:"object"`
	PlanID string `json:"plan_id"`
	// Proration credits the unused time and charges the rest of the period; empty when no period
	// is running.
	Proration         []SubscriptionLine `json:"proration"`
	ProrationAmount   int64              `json:"proration_amount"`
	NextPaymentAmount int64              `json:"next_payment_amount"`
	Currency          string             `json:"currency"`
	NextBillingAt     *time.Time         `json:"next_billing_at,omitempty"`
	// Frequency is the frequency after the change; another one starts a new schedule at
	// NextBillingAt, without proration.
	Frequency string `json:"frequency"`
}

// Subscription decodes data.object as a Subscription.
func (d EventData) Subscription() (*Subscription, error) { return decodeAs[Subscription](d.Object) }

// SubscriptionCharge decodes data.object as a SubscriptionCharge.
func (d EventData) SubscriptionCharge() (*SubscriptionCharge, error) {
	return decodeAs[SubscriptionCharge](d.Object)
}

// ---- invoices ----

// Invoice is a tax invoice of a payment, or a credit note against one (Kind). Prices include
// tax. An issued document never changes; refunds get credit notes automatically. A draft waits
// for what DraftReason names; the customer can complete it at URL.
type Invoice struct {
	ID          string `json:"id"`
	Object      string `json:"object"`
	Kind        string `json:"kind"`   // invoice, credit_note
	Status      string `json:"status"` // draft, issued
	DraftReason string `json:"draft_reason,omitempty"`
	// Number is consecutive per financial year, e.g. INV-2627-00001.
	Number         string         `json:"number,omitempty"`
	Title          string         `json:"title,omitempty"`
	IssuedAt       *time.Time     `json:"issued_at,omitempty"`
	IssueDate      string         `json:"issue_date,omitempty"`
	PaymentID      string         `json:"payment_id"`
	OrderID        string         `json:"order_id,omitempty"`
	CustomerID     string         `json:"customer_id,omitempty"`
	InvoiceID      string         `json:"invoice_id,omitempty"` // credit notes: the invoice credited
	RefundID       string         `json:"refund_id,omitempty"`
	Currency       string         `json:"currency"`
	Amount         int64          `json:"amount"`
	TaxableAmount  int64          `json:"taxable_amount"`
	TaxAmount      int64          `json:"tax_amount"`
	AmountCredited int64          `json:"amount_credited"`
	Lines          []InvoiceLine  `json:"lines"`
	Taxes          []TaxPart      `json:"taxes"`
	Seller         InvoiceParty   `json:"seller"`
	Buyer          *InvoiceParty  `json:"buyer,omitempty"` // masked unless expanded with customer_pii
	PlaceOfSupply  *PlaceOfSupply `json:"place_of_supply,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Note           string         `json:"note,omitempty"`
	URL            string         `json:"url,omitempty"`
	Livemode       bool           `json:"livemode"`
	CreatedAt      time.Time      `json:"created_at"`
}

// InvoiceLine is one item. Amount includes its tax; TaxRate is in basis points.
type InvoiceLine struct {
	Description   string `json:"description"`
	Code          string `json:"code,omitempty"`
	Quantity      int64  `json:"quantity"`
	Unit          string `json:"unit,omitempty"`
	Amount        int64  `json:"amount"`
	TaxRate       int    `json:"tax_rate"`
	TaxableAmount int64  `json:"taxable_amount"`
	TaxAmount     int64  `json:"tax_amount"`
}

// TaxPart is one tax on a document, e.g. CGST at rate "9" (percent).
type TaxPart struct {
	Name   string `json:"name"`
	Rate   string `json:"rate"`
	Amount int64  `json:"amount"`
}

// InvoiceParty is the seller or the buyer.
type InvoiceParty struct {
	Name    string   `json:"name,omitempty"`
	TaxID   string   `json:"tax_id,omitempty"`
	Address *Address `json:"address,omitempty"`
}

// PlaceOfSupply is an Indian GST state ("96": other countries).
type PlaceOfSupply struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Invoice decodes data.object (invoice.issued, credit_note.issued) as an Invoice.
func (d EventData) Invoice() (*Invoice, error) { return decodeAs[Invoice](d.Object) }

// DeletedObject is the response of a delete that returns no object.
type DeletedObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Deleted bool   `json:"deleted"`
}
