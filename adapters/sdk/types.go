package adaptersdk

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// Environment separates test and live data (REQ-TEN-002).
type Environment string

const (
	EnvTest Environment = "test"
	EnvLive Environment = "live"
)

// Maturity of an adapter or of one method capability (05 §5.3.1, REQ-ADP-003).
type Maturity string

const (
	MaturityPlanned             Maturity = "planned"
	MaturityExperimental        Maturity = "experimental"
	MaturitySandboxVerified     Maturity = "sandbox_verified"
	MaturityTestAccountVerified Maturity = "test_account_verified"
	MaturityProduction          Maturity = "production"
)

var maturityRank = map[Maturity]int{
	MaturityPlanned: 0, MaturityExperimental: 1, MaturitySandboxVerified: 2,
	MaturityTestAccountVerified: 3, MaturityProduction: 4,
}

// AtLeast reports whether m is at least other. Unknown values rank lowest.
func (m Maturity) AtLeast(other Maturity) bool { return maturityRank[m] >= maturityRank[other] }

// Valid reports whether m is a known maturity.
func (m Maturity) Valid() bool { _, ok := maturityRank[m]; return ok }

// AdapterInfo is adapter metadata shown in the dashboard and recorded on attempts.
type AdapterInfo struct {
	Code               string    `json:"code"`
	DisplayName        string    `json:"display_name"`
	Version            string    `json:"version"`          // semver of the adapter
	ContractVersion    string    `json:"contract_version"` // "2.0"
	ProviderAPIVersion string    `json:"provider_api_version,omitempty"`
	DocsURL            string    `json:"docs_url,omitempty"`
	DocsReviewedAt     time.Time `json:"docs_reviewed_at,omitempty"`
	Maintainer         string    `json:"maintainer,omitempty"`
	SecurityContact    string    `json:"security_contact,omitempty"`
	Maturity           Maturity  `json:"maturity"`
}

// Connection is a merchant's configured account at one provider, in one environment.
// It is constructed by the core for each call.
type Connection struct {
	ID          string
	TenantID    string
	Environment Environment
	// Credentials lazily decrypts secrets; values are never stored in struct fields.
	Credentials CredentialAccessor
	// Settings validated against the adapter's settings schema.
	Settings map[string]string
	// HTTPClient is provided by the core: egress allowlist, TLS 1.2+, timeouts, tracing,
	// redaction. Adapters MUST use only this client (see Do).
	HTTPClient *http.Client
	Clock      Clock
	// Logger is a redacting, connection-scoped logger supplied by the core (may be nil in tests:
	// use Connection.Log()).
	Logger *slog.Logger
	// NotifyURL is the PayMesh inbound webhook URL for this connection.
	NotifyURL string
}

// Setting returns a connection setting or def when unset.
func (c Connection) Setting(name, def string) string {
	if v, ok := c.Settings[name]; ok && v != "" {
		return v
	}
	return def
}

// Now returns the connection clock's time, falling back to the system clock.
func (c Connection) Now() time.Time {
	if c.Clock != nil {
		return c.Clock.Now()
	}
	return time.Now()
}

// Clock is an injectable clock (testability, sandbox clock advance).
type Clock interface{ Now() time.Time }

// SystemClock is the real wall clock.
type SystemClock struct{}

// Now returns time.Now().
func (SystemClock) Now() time.Time { return time.Now() }

// AttemptState is the normalized state of a payment attempt (03 §3.7).
type AttemptState string

const (
	AttemptInitialized    AttemptState = "initialized"
	AttemptRequestSent    AttemptState = "request_sent"
	AttemptRequiresAction AttemptState = "requires_action"
	AttemptProcessing     AttemptState = "processing"
	AttemptAuthorized     AttemptState = "authorized"
	AttemptSucceeded      AttemptState = "succeeded"
	AttemptFailed         AttemptState = "failed"
	AttemptCancelled      AttemptState = "cancelled"
	AttemptExpired        AttemptState = "expired"
	AttemptUnknown        AttemptState = "unknown"
)

// ObservationSource says where an observation came from.
type ObservationSource string

const (
	SourceSyncResponse   ObservationSource = "sync_response"
	SourceStatusInquiry  ObservationSource = "status_inquiry"
	SourceWebhook        ObservationSource = "webhook"
	SourceReconciliation ObservationSource = "reconciliation"
	SourceManual         ObservationSource = "manual"
)

// IsVerifiedProviderSource reports whether a source counts as a verified provider observation
// for the late-success rule (03 §3.6).
func (s ObservationSource) IsVerifiedProviderSource() bool {
	switch s {
	case SourceWebhook, SourceStatusInquiry, SourceReconciliation, SourceSyncResponse, SourceManual:
		return true
	}
	return false
}

// MethodType is the normalized payment method type.
type MethodType string

const (
	MethodUPI              MethodType = "upi"
	MethodCard             MethodType = "card"
	MethodNetbanking       MethodType = "netbanking"
	MethodWallet           MethodType = "wallet"
	MethodEMI              MethodType = "emi"
	MethodBNPL             MethodType = "bnpl"
	MethodBankTransfer     MethodType = "bank_transfer"
	MethodPaylater         MethodType = "paylater"
	MethodInternationalAPM MethodType = "international_apm"
)

// AllMethodTypes lists every known method type.
var AllMethodTypes = []MethodType{MethodUPI, MethodCard, MethodNetbanking, MethodWallet, MethodEMI,
	MethodBNPL, MethodBankTransfer, MethodPaylater, MethodInternationalAPM}

// Valid reports whether t is a known method type.
func (t MethodType) Valid() bool {
	for _, m := range AllMethodTypes {
		if m == t {
			return true
		}
	}
	return false
}

// CaptureMethod is automatic or manual capture.
type CaptureMethod string

const (
	CaptureAutomatic CaptureMethod = "automatic"
	CaptureManual    CaptureMethod = "manual"
)

// Money is an amount in minor units plus ISO 4217 currency (03 §3.3). Never floating point.
type Money struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// PaymentMethod is the normalized payment method (04 §4.3.2).
type PaymentMethod struct {
	Type         MethodType          `json:"type"`
	UPI          *UPIMethod          `json:"upi,omitempty"`
	Card         *CardMethod         `json:"card,omitempty"`
	Netbanking   *NetbankingMethod   `json:"netbanking,omitempty"`
	Wallet       *WalletMethod       `json:"wallet,omitempty"`
	EMI          *EMIMethod          `json:"emi,omitempty"`
	BNPL         *BNPLMethod         `json:"bnpl,omitempty"`
	BankTransfer *BankTransferMethod `json:"bank_transfer,omitempty"`
	APM          *InternationalAPM   `json:"apm,omitempty"`
}

// UPIMethod options.
type UPIMethod struct {
	Flow string `json:"flow"`          // intent | qr | collect
	VPA  string `json:"vpa,omitempty"` // only for collect; never logged
}

// CardMethod options. Card data itself never reaches PayMesh in Community Edition.
type CardMethod struct {
	Token             string `json:"token,omitempty"` // pmt_... resolved by core to SavedMethodToken
	NetworkPreference string `json:"network_preference,omitempty"`
	Installments      *int   `json:"installments,omitempty"`
	ProviderHosted    bool   `json:"provider_hosted,omitempty"`
	Flow              string `json:"flow,omitempty"` // hosted | sdk | token | s2s_tokenized
}

// NetbankingMethod options. BankCode is the PayMesh code (IFSC bank prefix, 10 §10.4).
type NetbankingMethod struct {
	BankCode string `json:"bank_code"`
}

// WalletMethod options.
type WalletMethod struct {
	Provider string `json:"provider"`
	// Flow optionally pins the wallet flow ("redirect", "sdk", "intent"). Empty means any flow
	// the routed connection supports for this wallet.
	Flow string `json:"flow,omitempty"`
}

// EMIMethod options.
type EMIMethod struct {
	Kind         string `json:"kind"` // card | cardless
	TenureMonths int    `json:"tenure_months,omitempty"`
	BankCode     string `json:"bank_code,omitempty"`
}

// BNPLMethod options.
type BNPLMethod struct {
	Provider string `json:"provider"`
}

// BankTransferMethod options.
type BankTransferMethod struct {
	Kind string `json:"kind"` // virtual_account | sepa | ach
}

// InternationalAPM options.
type InternationalAPM struct {
	Type string `json:"type"` // ideal | bancontact | pix | sepa_debit | ...
}

// Flow returns the flow of the method used for capability matching.
func (m PaymentMethod) Flow() string {
	switch m.Type {
	case MethodUPI:
		if m.UPI != nil && m.UPI.Flow != "" {
			return m.UPI.Flow
		}
		return "intent"
	case MethodCard:
		if m.Card != nil {
			if m.Card.Flow != "" {
				return m.Card.Flow
			}
			if m.Card.Token != "" {
				return "token"
			}
		}
		return "hosted"
	case MethodWallet:
		if m.Wallet != nil {
			return m.Wallet.Flow
		}
		return "" // any flow the connection supports
	case MethodNetbanking, MethodBNPL:
		return "redirect"
	case MethodEMI:
		if m.EMI != nil && m.EMI.Kind != "" {
			return m.EMI.Kind
		}
		return "card"
	case MethodBankTransfer:
		if m.BankTransfer != nil && m.BankTransfer.Kind != "" {
			return m.BankTransfer.Kind
		}
		return "virtual_account"
	case MethodInternationalAPM:
		if m.APM != nil {
			return m.APM.Type
		}
	}
	return ""
}

// Customer fields the tenant allowed to share with the provider.
type Customer struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	Phone     string `json:"phone,omitempty"`
	Reference string `json:"reference,omitempty"`
}

// BrowserInfo for 3DS and risk.
type BrowserInfo struct {
	IP           string `json:"ip,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	AcceptHeader string `json:"accept_header,omitempty"`
	Language     string `json:"language,omitempty"`
	ScreenWidth  int    `json:"screen_width,omitempty"`
	ScreenHeight int    `json:"screen_height,omitempty"`
	ColorDepth   int    `json:"screen_color_depth,omitempty"`
	TimezoneMin  int    `json:"timezone_offset_minutes,omitempty"`
	JavaScript   *bool  `json:"javascript_enabled,omitempty"`
	// IPCountry is the ISO 3166 country the merchant resolved IP to, for risk rules.
	IPCountry string `json:"ip_country,omitempty"`
}

// MandateSetup asks the provider to set up a mandate with the first payment.
type MandateSetup struct {
	MandateID  string    `json:"mandate_id"`
	AmountRule string    `json:"amount_rule"` // max | fixed
	MaxAmount  Money     `json:"max_amount"`
	Frequency  string    `json:"frequency"`
	StartAt    time.Time `json:"start_at,omitempty"`
	EndAt      time.Time `json:"end_at,omitempty"`
}

// CreatePaymentRequest is the normalized create request (05 §5.3.1).
type CreatePaymentRequest struct {
	OperationID       string // op_...; deterministic provider idempotency key derives from it
	AttemptID         string
	ProviderReference string // send as merchant order/receipt/reference (REQ-DOM-002)
	IdempotencyKey    string // if provider supports it
	Amount            Money
	Method            PaymentMethod
	CaptureMethod     CaptureMethod
	Customer          *Customer
	Description       string
	ReturnURL         string // PayMesh return endpoint; adapter must not use the merchant URL directly
	NotifyURL         string // PayMesh inbound webhook URL for this connection
	ExpiresAt         time.Time
	BrowserInfo       *BrowserInfo
	MandateSetup      *MandateSetup
	SavedMethodToken  string // provider token for this connection, if any
	// ProviderCustomerID is the customer record at the provider on this connection: the one that
	// holds SavedMethodToken, or, with SetupFutureUsage, the one of an earlier saved method of
	// the same customer (empty for the first). Contract 2.2.
	ProviderCustomerID string
	// OffSession marks a payment with SavedMethodToken made while the customer is not there
	// (a merchant-initiated transaction). The provider must not ask for a customer action; an
	// issuer that insists on one is a failure with authentication_required. Contract 2.2.
	OffSession bool
	// BillingAddress and ShippingAddress are nil when the merchant gave none. Adapters send the
	// parts the provider has fields for. Contract 2.2.
	BillingAddress  *Address
	ShippingAddress *Address
	// SetupFutureUsage ("on_session" or "off_session") asks the provider to tokenize the method.
	// The core routes such payments only to connections that declare Payment.SaveMethod; those
	// return the token as PaymentObservation.SavedMethodToken once the payment is authorized or
	// succeeded, in the create response or in a status inquiry.
	SetupFutureUsage string
	// StatementDescriptor (at most 22 characters) is the text the merchant wants on the
	// customer's bank statement. Adapters drop it when the provider cannot take it.
	StatementDescriptor string
	Metadata            map[string]string // only keys the tenant allowlisted for forwarding
	Deadline            time.Time
	// RequestThreeDS asks the provider to authenticate the cardholder with 3-D Secure for this
	// attempt (frictionless or challenge, as the issuer decides). Contract 2.1. The core sets it
	// only on a card attempt (method card, or EMI on a card) that re-attempts a payment on the
	// same connection after an authentication_required soft decline (06 §6.9.5, 10 §10.3), and
	// only when the connection declares Payment.ThreeDS; never for mandate executions or
	// saved-method (off-session) payments. An adapter that declares Payment.ThreeDS MUST map it
	// to the provider's "request 3DS" parameter; when the provider needs the customer, the
	// result is RequiresCustomerAction with a redirect/SDK next action as for any 3DS flow.
	// Adapters that cannot honour it MUST NOT declare Payment.ThreeDS.
	RequestThreeDS bool
	// Scenario is a sandbox-only scenario override (PayMesh-Sandbox-Scenario header). Ignored by
	// real adapters.
	Scenario string
}

// PaymentRef identifies a payment at the provider for inquiries and modifications.
type PaymentRef struct {
	AttemptID         string
	ProviderReference string
	ProviderPaymentID string // may be empty if the response was lost
	ProviderOrderID   string
	Amount            Money
	Mandate           *MandateRef // set for a mandate debit (contract 2.6)
}

// NextAction is what the client must do (03 §3.8). It MUST never contain secrets (REQ-NA-001).
type NextAction struct {
	Type                string              `json:"type"`
	Redirect            *RedirectAction     `json:"redirect,omitempty"`
	UPIIntent           *UPIIntentAction    `json:"upi_intent,omitempty"`
	UPIQR               *UPIQRAction        `json:"upi_qr,omitempty"`
	UPICollectPending   *UPICollectAction   `json:"upi_collect_pending,omitempty"`
	SDKHandoff          *SDKHandoffAction   `json:"sdk_handoff,omitempty"`
	DisplayBankTransfer *BankTransferAction `json:"display_bank_transfer,omitempty"`
	AwaitOTP            *AwaitOTPAction     `json:"await_otp,omitempty"`
}

// Next action type names.
const (
	NextActionRedirect            = "redirect"
	NextActionUPIIntent           = "upi_intent"
	NextActionUPIQR               = "upi_qr"
	NextActionUPICollectPending   = "upi_collect_pending"
	NextActionSDKHandoff          = "sdk_handoff"
	NextActionDisplayBankTransfer = "display_bank_transfer"
	NextActionAwaitOTP            = "await_otp"
)

// RedirectAction sends the customer to a URL.
type RedirectAction struct {
	URL        string            `json:"url"`
	Method     string            `json:"method"` // GET | POST
	FormFields map[string]string `json:"form_fields,omitempty"`
}

// UPIIntentAction carries the upi://pay URL built by the provider.
type UPIIntentAction struct {
	IntentURL       string            `json:"intent_url"`
	AppSpecificURLs map[string]string `json:"app_specific_urls,omitempty"`
}

// UPIQRAction carries the QR payload.
type UPIQRAction struct {
	QRPayload  string    `json:"qr_payload"`
	QRImageURL string    `json:"qr_image_url,omitempty"`
	ExpiresAt  time.Time `json:"expires_at,omitempty"`
}

// UPICollectAction indicates a collect request is pending in the customer's app.
type UPICollectAction struct {
	VPAMasked string    `json:"vpa_masked"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

// The expiry of a next action renders as the API renders every timestamp (RFC 3339, UTC,
// milliseconds) and is left out when the provider gave none.
func actionExpiry(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// MarshalJSON implements json.Marshaler.
func (a UPIQRAction) MarshalJSON() ([]byte, error) {
	type plain UPIQRAction
	return json.Marshal(struct {
		plain
		ExpiresAt string `json:"expires_at,omitempty"`
	}{plain(a), actionExpiry(a.ExpiresAt)})
}

// MarshalJSON implements json.Marshaler.
func (a UPICollectAction) MarshalJSON() ([]byte, error) {
	type plain UPICollectAction
	return json.Marshal(struct {
		plain
		ExpiresAt string `json:"expires_at,omitempty"`
	}{plain(a), actionExpiry(a.ExpiresAt)})
}

// MarshalJSON implements json.Marshaler.
func (a BankTransferAction) MarshalJSON() ([]byte, error) {
	type plain BankTransferAction
	return json.Marshal(struct {
		plain
		ExpiresAt string `json:"expires_at,omitempty"`
	}{plain(a), actionExpiry(a.ExpiresAt)})
}

// SDKHandoffAction hands off to a provider client SDK.
type SDKHandoffAction struct {
	Provider      string         `json:"provider"`
	ClientPayload map[string]any `json:"client_payload"`
	SDKMinVersion string         `json:"sdk_min_version,omitempty"`
}

// BankTransferAction displays virtual account details.
type BankTransferAction struct {
	AccountNumber string    `json:"account_number"`
	IFSC          string    `json:"ifsc,omitempty"`
	Routing       string    `json:"routing,omitempty"`
	Reference     string    `json:"reference"`
	ExpiresAt     time.Time `json:"expires_at,omitempty"`
}

// AwaitOTPAction for provider-hosted OTP flows exposed by API.
type AwaitOTPAction struct {
	OTPLength   int `json:"otp_length"`
	ResendAfter int `json:"resend_after"`
}

// MethodDetails are non-sensitive details reported by the provider.
type MethodDetails struct {
	PayerVPAMasked    string `json:"payer_vpa_masked,omitempty"`
	UPIApp            string `json:"upi_app,omitempty"`
	PayerBank         string `json:"payer_bank,omitempty"`
	CardBrand         string `json:"card_brand,omitempty"`
	CardLast4         string `json:"card_last4,omitempty"`
	CardNetwork       string `json:"card_network,omitempty"`
	CardIssuerCountry string `json:"card_issuer_country,omitempty"`
	CardType          string `json:"card_type,omitempty"`
	CardFingerprint   string `json:"card_fingerprint,omitempty"` // provider-supplied only
	BankCode          string `json:"bank_code,omitempty"`
	Wallet            string `json:"wallet,omitempty"`
	// Bank transfers to a virtual account (contract 2.12).
	TransferMode      string `json:"transfer_mode,omitempty"`
	PayerAccountLast4 string `json:"payer_account_last4,omitempty"`
	PayerIFSC         string `json:"payer_ifsc,omitempty"`
}

// Address is a postal address. Any field may be empty.
type Address struct {
	Line1      string
	Line2      string
	City       string
	State      string
	PostalCode string
	Country    string // ISO 3166-1 alpha-2
}

// SavedMethodRef identifies a saved method for MethodRemover.
type SavedMethodRef struct {
	Token              string // empty when the method was removed before and only the customer record is left
	ProviderCustomerID string
	// EraseCustomer also deletes the provider's customer record (ProviderCustomerID): the
	// customer was erased in PayMesh.
	EraseCustomer bool
}

// SavedToken is a provider/network token returned when setup_future_usage was requested.
type SavedToken struct {
	Token    string       `json:"-"`    // encrypted at rest by the core
	Kind     string       `json:"kind"` // provider_token | network_token
	Portable bool         `json:"portable"`
	Display  TokenDisplay `json:"display"`
	// ProviderCustomerID is the provider's customer record that holds the token, if it has such
	// records. The core passes it back with the token. Contract 2.2.
	ProviderCustomerID string `json:"-"`
}

// TokenDisplay is safe to show (never PAN).
type TokenDisplay struct {
	Brand         string `json:"brand,omitempty"`
	Last4         string `json:"last4,omitempty"`
	ExpMonth      int    `json:"exp_month,omitempty"`
	ExpYear       int    `json:"exp_year,omitempty"`
	IssuerCountry string `json:"issuer_country,omitempty"`
	Type          string `json:"type,omitempty"` // credit | debit | prepaid
}

// PaymentObservation is a normalized provider observation of one attempt.
type PaymentObservation struct {
	State             AttemptState
	ProviderPaymentID string
	ProviderOrderID   string
	ProviderStatusRaw string // stored, never shown by default
	AmountAuthorized  int64
	AmountCaptured    int64
	NextAction        *NextAction
	Failure           *Failure
	MethodDetails     MethodDetails
	ProviderFee       *Money
	ProviderTax       *Money
	RRN, UTR, ARN     string
	SavedMethodToken  *SavedToken
	CaptureBefore     time.Time
	ObservedAt        time.Time // provider timestamp if available, else receipt time
	Sequence          int64     // provider sequence if available, else 0
	Source            ObservationSource
	// NotFound is set by status inquiries when the provider reports the reference does not
	// exist. The core decides (visibility window, 2 consecutive checks) whether that becomes
	// failed(not_found_at_provider) (03 A7).
	NotFound bool
	// DuplicateProviderPayments lists additional provider payment IDs seen for the same
	// reference (provider-side duplicate capture).
	DuplicateProviderPayments []string
	// CaptureFailed reports that a capture the provider had accepted did not go through after
	// all, so the money will not arrive (contract 2.3). State is then AttemptAuthorized and
	// Failure says why. ObservedAt must be the provider's event time: an older success that is
	// delivered later does not undo it.
	CaptureFailed bool
}

// FailureCode is a normalized payment failure code (04 §4.12).
type FailureCode string

// Normalized failure codes.
const (
	FailCardDeclined              FailureCode = "card_declined"
	FailInsufficientFunds         FailureCode = "insufficient_funds"
	FailDoNotHonor                FailureCode = "do_not_honor"
	FailExpiredCard               FailureCode = "expired_card"
	FailIncorrectCVC              FailureCode = "incorrect_cvc"
	FailAuthenticationFailed      FailureCode = "authentication_failed"
	FailAuthenticationRequired    FailureCode = "authentication_required"
	FailUPIVPAInvalid             FailureCode = "upi_vpa_invalid"
	FailUPICustomerDeclined       FailureCode = "upi_customer_declined"
	FailUPITimeoutCustomer        FailureCode = "upi_timeout_customer"
	FailUPIBankUnavailable        FailureCode = "upi_bank_unavailable"
	FailUPIDailyLimitExceeded     FailureCode = "upi_daily_limit_exceeded"
	FailNetbankingBankUnavailable FailureCode = "netbanking_bank_unavailable"
	FailWalletInsufficientBalance FailureCode = "wallet_insufficient_balance"
	FailProviderUnavailable       FailureCode = "provider_unavailable"
	FailProviderRateLimited       FailureCode = "provider_rate_limited"
	FailProviderConfiguration     FailureCode = "provider_configuration_error"
	FailRiskRejectedByProvider    FailureCode = "risk_rejected_by_provider"
	FailAmountLimitExceeded       FailureCode = "amount_limit_exceeded"
	FailExpired                   FailureCode = "expired"
	FailNotFoundAtProvider        FailureCode = "not_found_at_provider"
	FailProcessingError           FailureCode = "processing_error"
	FailUnknown                   FailureCode = "unknown"
	FailRiskBlocked               FailureCode = "risk_blocked" // PayMesh risk engine (not provider)
	FailCancelled                 FailureCode = "cancelled"
)

// FailureCategory groups failure codes (03 §3.5).
type FailureCategory string

// Failure categories.
const (
	CatDeclined             FailureCategory = "declined"
	CatCustomerAbandoned    FailureCategory = "customer_abandoned"
	CatAuthenticationFailed FailureCategory = "authentication_failed"
	CatProviderError        FailureCategory = "provider_error"
	CatConfigurationError   FailureCategory = "configuration_error"
	CatRiskRejected         FailureCategory = "risk_rejected"
	CatExpired              FailureCategory = "expired"
	CatNotFoundAtProvider   FailureCategory = "not_found_at_provider"
)

var failureCategories = map[FailureCode]FailureCategory{
	FailCardDeclined: CatDeclined, FailInsufficientFunds: CatDeclined, FailDoNotHonor: CatDeclined,
	FailExpiredCard: CatDeclined, FailIncorrectCVC: CatDeclined,
	FailAuthenticationFailed: CatAuthenticationFailed, FailAuthenticationRequired: CatAuthenticationFailed,
	FailUPIVPAInvalid: CatDeclined, FailUPICustomerDeclined: CatCustomerAbandoned,
	FailUPITimeoutCustomer: CatCustomerAbandoned, FailUPIBankUnavailable: CatProviderError,
	FailUPIDailyLimitExceeded: CatDeclined, FailNetbankingBankUnavailable: CatProviderError,
	FailWalletInsufficientBalance: CatDeclined, FailProviderUnavailable: CatProviderError,
	FailProviderRateLimited: CatProviderError, FailProviderConfiguration: CatConfigurationError,
	FailRiskRejectedByProvider: CatRiskRejected, FailAmountLimitExceeded: CatDeclined,
	FailExpired: CatExpired, FailNotFoundAtProvider: CatProviderError,
	FailProcessingError: CatProviderError, FailUnknown: CatProviderError,
	FailRiskBlocked: CatRiskRejected, FailCancelled: CatCustomerAbandoned,
}

// Category returns the normalized category of a failure code (unknown codes → provider_error).
func (c FailureCode) Category() FailureCategory {
	if cat, ok := failureCategories[c]; ok {
		return cat
	}
	return CatProviderError
}

// Known reports whether c is a documented normalized code.
func (c FailureCode) Known() bool { _, ok := failureCategories[c]; return ok }

// Failure describes a definitive business failure.
type Failure struct {
	Code         FailureCode
	Category     FailureCategory
	ProviderCode string
	Message      string // safe for merchant; no PII
}

// NewFailure builds a Failure with the code's default category.
func NewFailure(code FailureCode, providerCode, message string) *Failure {
	return &Failure{Code: code, Category: code.Category(), ProviderCode: providerCode, Message: message}
}

// RefundState is the normalized refund state as observed at the provider.
type RefundState string

// Refund states (03 §3.11). Pending/Unknown/Cancelled are core-only states.
const (
	RefundPending    RefundState = "pending"
	RefundProcessing RefundState = "processing"
	RefundSucceeded  RefundState = "succeeded"
	RefundFailed     RefundState = "failed"
	RefundUnknown    RefundState = "unknown"
	RefundCancelled  RefundState = "cancelled"
)

// CreateRefundRequest is the normalized refund request. Refunds execute on the connection and
// provider payment that captured the funds (REQ-RFD-001).
type CreateRefundRequest struct {
	OperationID       string
	RefundID          string
	ProviderReference string // derived deterministically from the refund ID (REQ-RFD-009)
	IdempotencyKey    string
	Payment           PaymentRef
	Amount            Money
	PaymentAmount     Money
	Reason            string
	Speed             string // normal | instant
	Metadata          map[string]string
	Deadline          time.Time
}

// RefundRef identifies a refund at the provider.
type RefundRef struct {
	RefundID          string
	ProviderReference string
	ProviderRefundID  string
	Payment           PaymentRef
}

// RefundObservation is a normalized provider observation of a refund.
type RefundObservation struct {
	State             RefundState
	ProviderRefundID  string
	ProviderStatusRaw string
	Amount            Money
	SpeedProcessed    string
	ARN, UTR, RRN     string
	Failure           *Failure
	ObservedAt        time.Time
	Sequence          int64
	Source            ObservationSource
	// Origin is "provider_auto" when the provider refunded on its own (e.g. UPI late success).
	Origin   string
	NotFound bool
}

// CaptureRequest captures an authorized payment.
type CaptureRequest struct {
	OperationID    string
	IdempotencyKey string
	Payment        PaymentRef
	Amount         Money
	Final          bool
	Deadline       time.Time
}

// VoidRequest releases an authorization.
type VoidRequest struct {
	OperationID    string
	IdempotencyKey string
	Payment        PaymentRef
	Deadline       time.Time
}

// MandateState is the normalized mandate state (03 §3.12).
type MandateState string

// Mandate states.
const (
	MandateCreated                MandateState = "created"
	MandateRequiresCustomerAction MandateState = "requires_customer_action"
	MandatePendingConfirmation    MandateState = "pending_confirmation"
	MandateActive                 MandateState = "active"
	MandatePaused                 MandateState = "paused"
	MandateRevoked                MandateState = "revoked"
	MandateExpired                MandateState = "expired"
	MandateFailed                 MandateState = "failed"
)

// CreateMandateRequest sets up a recurring mandate.
type CreateMandateRequest struct {
	OperationID       string
	MandateID         string
	ProviderReference string
	IdempotencyKey    string
	Customer          *Customer
	Method            PaymentMethod
	AmountRule        string
	MaxAmount         Money
	Frequency         string
	StartAt, EndAt    time.Time
	FirstPayment      *Money
	ReturnURL         string
	NotifyURL         string
	Deadline          time.Time
}

// MandateRef identifies a mandate at the provider.
type MandateRef struct {
	MandateID          string
	ProviderReference  string
	ProviderMandateID  string
	ProviderCustomerID string
	Method             MethodType
}

// MandateObservation is a normalized provider observation of a mandate.
type MandateObservation struct {
	State              MandateState
	ProviderMandateID  string
	ProviderCustomerID string
	ProviderStatusRaw  string
	NextAction         *NextAction
	Failure            *Failure
	PreDebitNotifiedAt time.Time
	ObservedAt         time.Time
	Source             ObservationSource
	NotFound           bool
}

// ExecuteMandateRequest debits a mandate. Executions never fail over (REQ-MDT-001).
type ExecuteMandateRequest struct {
	OperationID       string
	AttemptID         string
	ProviderReference string
	IdempotencyKey    string
	Mandate           MandateRef
	Customer          *Customer
	Description       string
	Amount            Money
	DebitAt           time.Time
	Deadline          time.Time
}

// SettlementQuery filters settlement listings.
type SettlementQuery struct {
	From, To time.Time
	Cursor   string
}

// Settlement is one provider payout to the merchant. Fee and Tax are what the payout itself cost
// (an instant settlement); the fees of its payments are on the items. Net is what reaches the bank.
type Settlement struct {
	ProviderSettlementID string    `json:"provider_settlement_id"`
	Amount               Money     `json:"amount"`
	Fee                  int64     `json:"fee"`
	Tax                  int64     `json:"tax"`
	Net                  int64     `json:"net"`
	UTR                  string    `json:"utr,omitempty"`
	Status               string    `json:"status"`
	SettledAt            time.Time `json:"settled_at"`
	// Items are the payout's transactions when the provider lists them together with it
	// (ItemsIncluded); the core then does not call ListSettlementItems. A payout may come back on
	// several pages, each with some of its items. Contract 2.4.
	Items         []TxnRecord `json:"-"`
	ItemsIncluded bool        `json:"-"`
}

// SettlementPage is a page of settlements.
type SettlementPage struct {
	Items      []Settlement
	NextCursor string
	// Unreadable counts records (payouts or their transactions) that were left out because they
	// could not be read (contract 2.9).
	Unreadable int
}

// SettlementItemPage is a page of transactions belonging to one settlement.
type SettlementItemPage struct {
	Items      []TxnRecord
	NextCursor string
	Unreadable int // see SettlementPage
}

// TxnQuery filters transaction listings.
type TxnQuery struct {
	From, To time.Time
	Cursor   string
}

// TxnPage is a page of provider transactions.
type TxnPage struct {
	Items      []TxnRecord
	NextCursor string
	Unreadable int // see SettlementPage
}

// TxnKind classifies reconciliation records (08 §8.6).
type TxnKind string

// Transaction kinds.
const (
	TxnPayment            TxnKind = "payment"
	TxnRefund             TxnKind = "refund"
	TxnChargeback         TxnKind = "chargeback"
	TxnChargebackReversal TxnKind = "chargeback_reversal"
	TxnFee                TxnKind = "fee"
	TxnTax                TxnKind = "tax"
	TxnAdjustment         TxnKind = "adjustment"
	TxnPayout             TxnKind = "payout"
)

// TxnRecord is a provider transaction as reported for reconciliation.
type TxnRecord struct {
	SourceKey         string // stable unique key at the source
	Kind              TxnKind
	ProviderReference string
	ProviderPaymentID string
	ProviderRefundID  string
	SettlementID      string
	BankReference     string
	Amount            Money
	Fee, Tax, Net     int64
	// BalanceCurrency is the currency of Fee, Tax and Net when the provider converted the payment; ""
	// when it is that of Amount (contract 2.8).
	BalanceCurrency string
	StatusRaw       string
	// State is the normalized attempt state for payment records, or the refund state for
	// refund records (as string), so reconciliation can detect status mismatches.
	State      string
	OccurredAt time.Time
	SettledAt  time.Time
}

// DisputeStatus is the normalized dispute status (03 §3.13).
type DisputeStatus string

// Dispute statuses.
const (
	DisputeWarningNeedsResponse DisputeStatus = "warning_needs_response"
	DisputeWarningClosed        DisputeStatus = "warning_closed"
	DisputeNeedsResponse        DisputeStatus = "needs_response"
	DisputeUnderReview          DisputeStatus = "under_review"
	DisputeWon                  DisputeStatus = "won"
	DisputeLost                 DisputeStatus = "lost"
	DisputeAccepted             DisputeStatus = "accepted"
)

// DisputeRef identifies a dispute at the provider.
type DisputeRef struct {
	ProviderDisputeID string
	Payment           PaymentRef
}

// DisputeObservation is a normalized dispute observation.
type DisputeObservation struct {
	ProviderDisputeID string
	Payment           PaymentRef
	Amount            Money
	Reason            string // fraudulent | product_not_received | duplicate | ...
	NetworkReasonCode string
	Status            DisputeStatus
	EvidenceDueBy     time.Time
	ObservedAt        time.Time
}

// EvidenceRequest submits dispute evidence.
type EvidenceRequest struct {
	Ref   DisputeRef
	Text  map[string]string
	Files []EvidenceFile
	// Reason is the defence reason code the merchant chose from DefenseReasons (contract 2.10;
	// empty unless Disputes.Reasons).
	Reason string
}

// EvidenceFile is one uploaded evidence document.
type EvidenceFile struct {
	Name string
	// Type says what the document proves (EvidenceReceipt and so on). Contract 2.5.
	Type string
	// ProviderType is the provider's document type for this file under EvidenceRequest.Reason
	// (contract 2.10; empty unless Disputes.Reasons).
	ProviderType string
	ContentType  string
	Data         []byte
}

// WebhookInput is the raw inbound provider webhook. Nothing in it is trusted before
// VerifyWebhook succeeds (REQ-WHI-001).
type WebhookInput struct {
	RawBody    []byte
	Headers    http.Header
	ReceivedAt time.Time
	// Query is the raw query string of the inbound request (some providers sign it).
	Query string
}

// VerifiedWebhook is returned by VerifyWebhook and passed to ParseWebhook.
type VerifiedWebhook struct {
	DedupeKey       string
	ProviderEventID string
	EventType       string // may be filled only if the signature scheme exposes it cheaply
	// Timestamp is a time covered by the signature (a signed delivery timestamp or event time),
	// or the receive time when the scheme signs none. Never fill it from an unsigned header or
	// field: the core drops webhooks whose time is older than the dedupe tombstone horizon.
	// DedupeKey must likewise be derived only from signed content.
	Timestamp time.Time
	RawBody   []byte
	Headers   http.Header
	// AckStatus/AckBody override the default acknowledgement (HTTP 200, empty body).
	AckStatus int
	AckBody   string
}

// ObservationKind is the kind of object an observation is about.
type ObservationKind string

// Observation kinds.
const (
	ObsPayment ObservationKind = "payment"
	ObsRefund  ObservationKind = "refund"
	ObsDispute ObservationKind = "dispute"
	ObsMandate ObservationKind = "mandate"
	// ObsReport announces a report file the adapter can download (ReportFetcher). Contract 2.10.
	ObsReport ObservationKind = "report"
	// ObsQRCode reports a UPI QR code: a payment made with it (QRCode.Payment) or that it closed.
	// Contract 2.11.
	ObsQRCode ObservationKind = "qr_code"
	// ObsVirtualAccount reports a virtual account: a credit to it (VirtualAccount.Payment) or that it
	// closed. Contract 2.12.
	ObsVirtualAccount ObservationKind = "virtual_account"
	// ObsTransfer reports a transfer of a payment to a recipient account. Contract 2.13.
	ObsTransfer ObservationKind = "transfer"
)

// ReportNotice names a report file that is ready at the provider.
type ReportNotice struct {
	// Name is the file name, taken from signed content only. Only settlement reports that the
	// core can import are announced.
	Name string
}

// Observation is one normalized fact from a webhook.
type Observation struct {
	Kind      ObservationKind
	EventType string // raw provider event type, for history
	Ignored   bool   // unknown/irrelevant event type: stored, marked ignored

	Payment    *PaymentObservation
	PaymentRef *PaymentRef

	Refund    *RefundObservation
	RefundRef *RefundRef

	Dispute *DisputeObservation

	Mandate    *MandateObservation
	MandateRef *MandateRef

	Report *ReportNotice

	QRCode *QRCodeObservation

	VirtualAccount *VAObservation

	Transfer *TransferObservation
}

// CredentialAccessor lazily decrypts connection secrets.
type CredentialAccessor interface {
	// Get returns the named credential. The returned Secret must be closed after use.
	Get(ctx context.Context, name string) (*Secret, error)
}

// Log returns the connection logger, or a discarding logger when none is set.
func (c Connection) Log() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.New(slog.DiscardHandler)
}
