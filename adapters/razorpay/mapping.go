package razorpay

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---- provider entities (only the fields the adapter reads) ----

type order struct {
	ID         string          `json:"id"`
	Entity     string          `json:"entity"`
	Amount     int64           `json:"amount"`
	AmountPaid int64           `json:"amount_paid"`
	AmountDue  int64           `json:"amount_due"`
	Currency   string          `json:"currency"`
	Receipt    string          `json:"receipt"`
	Status     string          `json:"status"`
	Attempts   int             `json:"attempts"`
	Notes      json.RawMessage `json:"notes"`
	CreatedAt  int64           `json:"created_at"`
	Payments   *collection     `json:"payments,omitempty"` // with expand[]=payments
}

type payment struct {
	ID               string          `json:"id"`
	Entity           string          `json:"entity"`
	Amount           int64           `json:"amount"`
	Currency         string          `json:"currency"`
	Status           string          `json:"status"`
	OrderID          string          `json:"order_id"`
	Method           string          `json:"method"`
	Captured         *bool           `json:"captured"`
	AmountRefunded   int64           `json:"amount_refunded"`
	Fee              *int64          `json:"fee"`
	Tax              *int64          `json:"tax"`
	Bank             string          `json:"bank"`
	Wallet           string          `json:"wallet"`
	VPA              string          `json:"vpa"`
	CustomerID       string          `json:"customer_id"`
	TokenID          string          `json:"token_id"`
	Card             *card           `json:"card"`
	Notes            json.RawMessage `json:"notes"`
	AcquirerData     json.RawMessage `json:"acquirer_data"`
	ErrorCode        string          `json:"error_code"`
	ErrorDescription string          `json:"error_description"`
	ErrorSource      string          `json:"error_source"`
	ErrorStep        string          `json:"error_step"`
	ErrorReason      string          `json:"error_reason"`
	CreatedAt        int64           `json:"created_at"`
}

type card struct {
	Last4   string `json:"last4"`
	Network string `json:"network"`
	Type    string `json:"type"`
	Issuer  string `json:"issuer"`
	Intl    bool   `json:"international"`
}

type refund struct {
	ID             string          `json:"id"`
	Entity         string          `json:"entity"`
	Amount         int64           `json:"amount"`
	Currency       string          `json:"currency"`
	PaymentID      string          `json:"payment_id"`
	Receipt        string          `json:"receipt"`
	Status         string          `json:"status"`
	SpeedRequested string          `json:"speed_requested"`
	SpeedProcessed string          `json:"speed_processed"`
	AcquirerData   json.RawMessage `json:"acquirer_data"`
	Notes          json.RawMessage `json:"notes"`
	CreatedAt      int64           `json:"created_at"`
}

type dispute struct {
	ID         string `json:"id"`
	PaymentID  string `json:"payment_id"`
	Amount     int64  `json:"amount"`
	Currency   string `json:"currency"`
	ReasonCode string `json:"reason_code"`
	RespondBy  int64  `json:"respond_by"`
	Status     string `json:"status"`
	Phase      string `json:"phase"`
}

type collection struct {
	Count int               `json:"count"`
	Items []json.RawMessage `json:"items"`
}

// ---- status mapping tables (data, 05 §5.8) ----

// paymentStatusMap is total over the documented payment statuses [Verified 2026-12:
// created, authorized, captured, refunded, failed]. "refunded" normally means the payment was
// captured and later refunded: the attempt itself succeeded; refunds are tracked separately.
// Use payment.state, which also knows auto-refunded payments that were never captured.
var paymentStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"created":    sdk.AttemptRequiresAction,
	"authorized": sdk.AttemptAuthorized,
	"captured":   sdk.AttemptSucceeded,
	"refunded":   sdk.AttemptSucceeded,
	"failed":     sdk.AttemptFailed,
}

// state is the attempt state of one payment.
//
// A payment Razorpay refunded on its own was never captured (`captured` is false): the merchant
// got no money, so it is cancelled, not succeeded [Verified 2026-12-08:
// https://razorpay.com/docs/payments/refunds/auto-refunds].
//
// On an automatic-capture payment `authorized` only lasts until Razorpay captures it, and the
// merchant has nothing to do: it stays processing, so PayMesh keeps asking for the result.
func (p payment) state() sdk.AttemptState {
	st, ok := paymentStatusMap.Lookup(p.Status)
	switch {
	case !ok:
		return sdk.AttemptUnknown
	case p.Status == "refunded" && p.neverCaptured():
		return sdk.AttemptCancelled
	case st == sdk.AttemptAuthorized && notesMap(p.Notes)[noteCapture] == string(sdk.CaptureAutomatic):
		return sdk.AttemptProcessing
	}
	return st
}

func (p payment) neverCaptured() bool { return p.Captured != nil && !*p.Captured }

// orderStatusMap is used only when an order has no visible payments [Verified 2026-12:
// created, attempted, paid]. "attempted" without visible payments means a payment exists
// that the payments listing does not show yet: processing, never failed.
var orderStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"created":   sdk.AttemptRequiresAction,
	"attempted": sdk.AttemptProcessing,
	"paid":      sdk.AttemptSucceeded,
}

// refundStatusMap is total over documented refund statuses [Verified 2026-12].
var refundStatusMap = sdk.StatusMap[sdk.RefundState]{
	"pending":   sdk.RefundProcessing,
	"processed": sdk.RefundSucceeded,
	"failed":    sdk.RefundFailed,
}

// disputeState maps a dispute entity [Verified 2026-12-08: https://razorpay.com/docs/payments/disputes
// and /docs/webhooks/disputes]. Fraud alerts and retrieval requests come before a chargeback and
// move no money; only they end in "closed".
func disputeState(status, phase string) (sdk.DisputeStatus, bool) {
	switch status {
	case "open":
		if phase == "fraud" || phase == "retrieval" {
			return sdk.DisputeWarningNeedsResponse, true
		}
		return sdk.DisputeNeedsResponse, true
	case "under_review":
		return sdk.DisputeUnderReview, true
	case "won":
		return sdk.DisputeWon, true
	case "lost":
		return sdk.DisputeLost, true
	case "closed":
		return sdk.DisputeWarningClosed, true
	}
	return "", false
}

// settlementStatuses documented for the settlement entity [Verified 2026-12].
var settlementStatuses = []string{"created", "processed", "failed"}

// ---- error mapping (REQ-ERR-001) ----

// errorMap maps Razorpay payment error_reason values to normalized failure codes. Keys of the
// form "<method>:<reason>" override the generic "<reason>" entry for one method. The generic
// table is total over every reason listed at https://razorpay.com/docs/errors/payments/list
// [Verified 2026-12]; the mapping choices themselves are PayMesh decisions.
var errorMap = sdk.ErrorMap{
	// authentication
	"authentication_failed": sdk.FailAuthenticationFailed,
	"incorrect_otp":         sdk.FailAuthenticationFailed,
	"otp_attempts_exceeded": sdk.FailAuthenticationFailed,
	"otp_expired":           sdk.FailAuthenticationFailed,
	"incorrect_pin":         sdk.FailAuthenticationFailed,
	"incorrect_atm_pin":     sdk.FailAuthenticationFailed,
	"pin_attempts_exceeded": sdk.FailAuthenticationFailed,
	"pin_not_set":           sdk.FailAuthenticationFailed,
	"card_not_enrolled":     sdk.FailAuthenticationFailed,
	"verification_failed":   sdk.FailAuthenticationFailed,

	// issuer / instrument declines
	"card_declined":                         sdk.FailCardDeclined,
	"debit_declined":                        sdk.FailCardDeclined,
	"payment_declined":                      sdk.FailCardDeclined,
	"authorisation_declined_by_psp":         sdk.FailCardDeclined,
	"debit_instrument_blocked":              sdk.FailCardDeclined,
	"debit_instrument_inactive":             sdk.FailCardDeclined,
	"card_number_invalid":                   sdk.FailCardDeclined,
	"card_type_invalid":                     sdk.FailCardDeclined,
	"incorrect_card_details":                sdk.FailCardDeclined,
	"incorrect_card_expiry_date":            sdk.FailCardDeclined,
	"incorrect_cardholder_name":             sdk.FailCardDeclined,
	"user_not_eligible":                     sdk.FailCardDeclined,
	"user_not_registered_for_netbanking":    sdk.FailCardDeclined,
	"credit_limit_expired":                  sdk.FailCardDeclined,
	"credit_limit_inactive":                 sdk.FailCardDeclined,
	"credit_limit_not_approved":             sdk.FailCardDeclined,
	"credit_not_permitted":                  sdk.FailCardDeclined,
	"transaction_on_vpa_restricted":         sdk.FailCardDeclined,
	"funds_blocked_by_mandate":              sdk.FailCardDeclined,
	"card_expired":                          sdk.FailExpiredCard,
	"incorrect_cvv":                         sdk.FailIncorrectCVC,
	"insufficient_funds":                    sdk.FailInsufficientFunds,
	"credit_limit_exceeded":                 sdk.FailInsufficientFunds,
	"international_transaction_not_allowed": sdk.FailCardDeclined,

	// UPI specifics
	"invalid_vpa":                          sdk.FailUPIVPAInvalid,
	"vpa_resolution_failed":                sdk.FailUPIVPAInvalid,
	"payment_collect_request_expired":      sdk.FailUPITimeoutCustomer,
	"collect_request_pending":              sdk.FailUPITimeoutCustomer,
	"psp_app_not_available":                sdk.FailUPIBankUnavailable,
	"psp_app_not_supported":                sdk.FailUPIBankUnavailable,
	"psp_not_available":                    sdk.FailUPIBankUnavailable,
	"psp_not_registered":                   sdk.FailUPIBankUnavailable,
	"upi_app_technical_error":              sdk.FailUPIBankUnavailable,
	"transaction_daily_limit_exceeded":     sdk.FailUPIDailyLimitExceeded,
	"transaction_daily_count_exceeded":     sdk.FailUPIDailyLimitExceeded,
	"transaction_frequency_limit_exceeded": sdk.FailUPIDailyLimitExceeded,
	"upi:transaction_limit_exceeded":       sdk.FailUPIDailyLimitExceeded,
	"upi:payment_cancelled":                sdk.FailUPICustomerDeclined,
	"upi:payment_declined":                 sdk.FailUPICustomerDeclined,
	"upi:debit_declined":                   sdk.FailUPICustomerDeclined,
	"upi:incorrect_pin":                    sdk.FailUPICustomerDeclined,
	"upi:pin_attempts_exceeded":            sdk.FailUPICustomerDeclined,
	"upi:payment_timed_out":                sdk.FailUPITimeoutCustomer,
	"upi:request_timed_out":                sdk.FailUPITimeoutCustomer,
	"upi:bank_technical_error":             sdk.FailUPIBankUnavailable,
	"upi:bank_not_available":               sdk.FailUPIBankUnavailable,
	"upi:issuer_technical_error":           sdk.FailUPIBankUnavailable,
	"upi:insufficient_funds":               sdk.FailInsufficientFunds,

	// customer abandonment / expiry
	"payment_cancelled":       sdk.FailCancelled,
	"payment_timed_out":       sdk.FailExpired,
	"request_timed_out":       sdk.FailExpired,
	"payment_session_expired": sdk.FailExpired,

	// bank / provider availability
	"bank_technical_error":                 sdk.FailProcessingError,
	"bank_not_available":                   sdk.FailProcessingError,
	"bank_cutoff_in_progress":              sdk.FailProcessingError,
	"issuer_technical_error":               sdk.FailProcessingError,
	"netbanking:bank_technical_error":      sdk.FailNetbankingBankUnavailable,
	"netbanking:bank_not_available":        sdk.FailNetbankingBankUnavailable,
	"netbanking:bank_cutoff_in_progress":   sdk.FailNetbankingBankUnavailable,
	"gateway_technical_error":              sdk.FailProcessingError,
	"invalid_response_from_gateway":        sdk.FailProcessingError,
	"server_error":                         sdk.FailProcessingError,
	"payment_declined_due_to_high_traffic": sdk.FailProviderUnavailable,
	"payment_failed":                       sdk.FailProcessingError,
	"payment_pending":                      sdk.FailProcessingError,
	"payment_pending_approval":             sdk.FailProcessingError,
	"deemed_transaction":                   sdk.FailProcessingError,
	"duplicate_rrn_found":                  sdk.FailProcessingError,
	"credit_failed":                        sdk.FailProcessingError,
	"capture_failed":                       sdk.FailProcessingError,
	"beneficiary_account_does_not_exist":   sdk.FailProcessingError,
	"beneficiary_account_dormant":          sdk.FailProcessingError,

	// risk
	"payment_risk_check_failed": sdk.FailRiskRejectedByProvider,
	"compliance_violation":      sdk.FailRiskRejectedByProvider,
	"payment_amount_tampered":   sdk.FailRiskRejectedByProvider,
	"collect_on_mcc_blocked":    sdk.FailRiskRejectedByProvider,

	// limits
	"transaction_limit_exceeded":      sdk.FailAmountLimitExceeded,
	"mcc_amount_limit_exceeded":       sdk.FailAmountLimitExceeded,
	"amount_less_than_minimum_amount": sdk.FailAmountLimitExceeded,
	"emi_greater_than_max_amount":     sdk.FailAmountLimitExceeded,

	// merchant configuration
	"payment_method_not_enabled":       sdk.FailProviderConfiguration,
	"card_network_not_enabled":         sdk.FailProviderConfiguration,
	"bank_not_enabled":                 sdk.FailProviderConfiguration,
	"live_mode_not_enabled":            sdk.FailProviderConfiguration,
	"merchant_not_activated":           sdk.FailProviderConfiguration,
	"recurring_payment_not_enabled":    sdk.FailProviderConfiguration,
	"upi_collect_not_enabled":          sdk.FailProviderConfiguration,
	"upi_intent_not_enabled":           sdk.FailProviderConfiguration,
	"upi_autopay_not_supported_on_psp": sdk.FailProviderConfiguration,
	"emi_plan_unavailable":             sdk.FailProviderConfiguration,

	// request/integration problems surfaced on a failed payment (our bug or config)
	"bank_account_invalid":             sdk.FailProcessingError,
	"bank_account_validation_failed":   sdk.FailProcessingError,
	"duplicate_refund_id":              sdk.FailProcessingError,
	"duplicate_request":                sdk.FailProcessingError,
	"input_validation_failed":          sdk.FailProcessingError,
	"invalid_amount":                   sdk.FailProcessingError,
	"invalid_currency":                 sdk.FailProviderConfiguration,
	"invalid_device":                   sdk.FailProcessingError,
	"invalid_email":                    sdk.FailProcessingError,
	"invalid_mobile_number":            sdk.FailProcessingError,
	"mobile_number_invalid":            sdk.FailProcessingError,
	"invalid_order_id":                 sdk.FailProcessingError,
	"invalid_request":                  sdk.FailProcessingError,
	"invalid_user_details":             sdk.FailProcessingError,
	"mismatch_in_transaction_details":  sdk.FailProcessingError,
	"order_already_paid":               sdk.FailProcessingError,
	"order_amount_mismatch":            sdk.FailProcessingError,
	"order_payment_method_mismatch":    sdk.FailProcessingError,
	"record_not_found":                 sdk.FailProcessingError,
	"refund_limit_crossed":             sdk.FailProcessingError,
	"mandate_creation_declined":        sdk.FailCardDeclined,
	"mandate_creation_expired":         sdk.FailExpired,
	"mandate_creation_failed":          sdk.FailProcessingError,
	"mandate_creation_timeout":         sdk.FailExpired,
	"reqauth_mandate_not_acknowledged": sdk.FailProcessingError,

	// Further reasons of the S2S error index [Verified 2026-12-08:
	// https://razorpay.com/docs/payments/payment-gateway/s2s-integration/test-s2s/error-index].
	"acs_maximum_attempts_reached":      sdk.FailAuthenticationFailed,
	"expired_otp":                       sdk.FailAuthenticationFailed,
	"otp_length_invalid":                sdk.FailAuthenticationFailed,
	"pin_required":                      sdk.FailAuthenticationFailed,
	"avs_failure":                       sdk.FailCardDeclined,
	"card_bin_not_found":                sdk.FailCardDeclined,
	"card_disabled_for_online_payments": sdk.FailCardDeclined,
	"card_lost_or_stolen":               sdk.FailCardDeclined,
	"card_name_invalid":                 sdk.FailCardDeclined,
	"card_not_eligible":                 sdk.FailCardDeclined,
	"card_read_error":                   sdk.FailCardDeclined,
	"card_restricted":                   sdk.FailCardDeclined,
	"cross_border_error":                sdk.FailCardDeclined,
	"declined_by_bank":                  sdk.FailCardDeclined,
	"declined_by_customer_psp":          sdk.FailUPICustomerDeclined,
	"fallback_declined":                 sdk.FailCardDeclined,
	"invalid_iin":                       sdk.FailCardDeclined,
	"invalid_transaction":               sdk.FailCardDeclined,
	"issuer_declined":                   sdk.FailCardDeclined,
	"issuer_special_condition":          sdk.FailCardDeclined,
	"transaction_not_allowed":           sdk.FailCardDeclined,
	"vpa_restricted":                    sdk.FailCardDeclined,
	"card_cvv_invalid":                  sdk.FailIncorrectCVC,
	"giftcard_limits_exhausted":         sdk.FailInsufficientFunds,
	"customer_psp_timeout":              sdk.FailUPITimeoutCustomer,
	"customer_psp_unavailable":          sdk.FailUPIBankUnavailable,
	"customer_vpa_not_supported":        sdk.FailUPIVPAInvalid,
	"remitter_bank_throttling":          sdk.FailUPIBankUnavailable,
	"upi_app_not_available":             sdk.FailUPIBankUnavailable,
	"first_time_user_freeze_period":     sdk.FailUPIDailyLimitExceeded,
	"first_transaction_limit_exceeded":  sdk.FailUPIDailyLimitExceeded,
	"psp_amount_cap_exceeded":           sdk.FailUPIDailyLimitExceeded,
	"psp_frequency_limit_exceeded":      sdk.FailUPIDailyLimitExceeded,
	"transaction_amount_limit_exceeded": sdk.FailAmountLimitExceeded,
	"bin_disabled":                      sdk.FailProviderConfiguration,
	"terminal_not_found":                sdk.FailProviderConfiguration,
	"tpv_not_enabled":                   sdk.FailProviderConfiguration,
	"amount_mismatch":                   sdk.FailProcessingError,
	"decryption_failed":                 sdk.FailProcessingError,
	"duplicate_transaction":             sdk.FailProcessingError,
	"extra_field_sent":                  sdk.FailProcessingError,
	"fees_greater_than_amount":          sdk.FailProcessingError,
	"incorrect_request":                 sdk.FailProcessingError,
	"invalid_data":                      sdk.FailProcessingError,
	"invalid_txn_id":                    sdk.FailProcessingError,
	"pending_confirmation":              sdk.FailProcessingError,
	"request_failure":                   sdk.FailProcessingError,
	"request_validation_failed":         sdk.FailProcessingError,
	"service_unavailable":               sdk.FailProcessingError,
	"terminal_error":                    sdk.FailProcessingError,
}

// documentedErrorReasons lists every error reason on the Razorpay payment error list
// (BAD_REQUEST_ERROR and GATEWAY_ERROR sections) as reviewed on 2026-12-08. The totality test
// asserts each one is in errorMap.
var documentedErrorReasons = []string{
	"amount_less_than_minimum_amount", "authentication_failed", "bank_account_invalid",
	"bank_account_validation_failed", "bank_not_enabled", "bank_technical_error", "capture_failed",
	"card_expired", "card_network_not_enabled", "card_not_enrolled", "card_number_invalid",
	"card_type_invalid", "compliance_violation", "debit_instrument_blocked", "duplicate_refund_id",
	"duplicate_request", "emi_greater_than_max_amount", "emi_plan_unavailable", "incorrect_atm_pin",
	"incorrect_card_details", "incorrect_card_expiry_date", "incorrect_cardholder_name",
	"incorrect_cvv", "incorrect_otp", "incorrect_pin", "input_validation_failed",
	"insufficient_funds", "international_transaction_not_allowed", "invalid_amount",
	"invalid_currency", "invalid_device", "invalid_email", "invalid_mobile_number",
	"invalid_order_id", "invalid_request", "invalid_user_details", "invalid_vpa",
	"live_mode_not_enabled", "merchant_not_activated", "mismatch_in_transaction_details",
	"mobile_number_invalid", "order_already_paid", "order_payment_method_mismatch",
	"order_amount_mismatch", "otp_attempts_exceeded", "otp_expired", "payment_cancelled",
	"payment_failed", "payment_method_not_enabled", "payment_pending_approval",
	"payment_risk_check_failed", "payment_timed_out", "pin_attempts_exceeded", "pin_not_set",
	"record_not_found", "recurring_payment_not_enabled", "refund_limit_crossed", "server_error",
	"transaction_daily_limit_exceeded", "transaction_limit_exceeded",
	"transaction_frequency_limit_exceeded", "transaction_on_vpa_restricted",
	"upi_app_technical_error", "upi_autopay_not_supported_on_psp", "upi_collect_not_enabled",
	"upi_intent_not_enabled", "user_not_eligible", "user_not_registered_for_netbanking",
	"verification_failed",
	// GATEWAY_ERROR reasons
	"authorisation_declined_by_psp", "bank_cutoff_in_progress", "bank_not_available",
	"beneficiary_account_does_not_exist", "beneficiary_account_dormant", "card_declined",
	"collect_on_mcc_blocked", "collect_request_pending", "credit_limit_exceeded",
	"credit_limit_expired", "credit_limit_inactive", "credit_limit_not_approved",
	"credit_not_permitted", "credit_failed", "debit_declined", "deemed_transaction",
	"debit_instrument_inactive", "duplicate_rrn_found", "funds_blocked_by_mandate",
	"gateway_technical_error", "invalid_response_from_gateway", "issuer_technical_error",
	"mandate_creation_declined", "mandate_creation_expired", "mandate_creation_failed",
	"mandate_creation_timeout", "mcc_amount_limit_exceeded", "payment_amount_tampered",
	"payment_collect_request_expired", "payment_declined",
	"payment_declined_due_to_high_traffic", "payment_pending", "payment_session_expired",
	"psp_app_not_available", "psp_app_not_supported", "psp_not_available", "psp_not_registered",
	"reqauth_mandate_not_acknowledged", "request_timed_out", "vpa_resolution_failed",
}

// mapFailure maps a failed payment's error fields to a normalized failure. A method-specific
// override wins over the generic reason; an unmapped reason yields FailUnknown (REQ-ERR-002).
func mapFailure(p payment) *sdk.Failure {
	reason := p.ErrorReason
	if reason == "" || reason == "NA" {
		reason = p.ErrorCode
	}
	msg := safeMessage(p.ErrorDescription)
	if c, ok := errorMap[p.Method+":"+reason]; ok {
		return sdk.NewFailure(c, reason, msg)
	}
	f, _ := errorMap.Map(reason, msg)
	return f
}

// ---- entity → observation ----

func unixTime(s int64) time.Time {
	if s <= 0 {
		return time.Time{}
	}
	return time.Unix(s, 0).UTC()
}

// notesMap decodes Razorpay notes leniently: Razorpay returns [] when there are no notes.
func notesMap(raw json.RawMessage) map[string]string {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func acquirerString(raw json.RawMessage, key string) string {
	if len(raw) == 0 || raw[0] != '{' {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

// paymentObservation maps one Razorpay payment entity.
func paymentObservation(p payment, src sdk.ObservationSource, now time.Time) sdk.PaymentObservation {
	st := p.state()
	obs := sdk.PaymentObservation{
		State:             st,
		ProviderPaymentID: p.ID,
		ProviderOrderID:   p.OrderID,
		ProviderStatusRaw: "payment:" + p.Status,
		Source:            src,
		ObservedAt:        now,
		RRN:               acquirerString(p.AcquirerData, "rrn"),
		MethodDetails:     methodDetails(p),
	}
	switch st {
	case sdk.AttemptAuthorized:
		obs.AmountAuthorized = p.Amount
		if at := unixTime(p.CreatedAt); !at.IsZero() {
			obs.CaptureBefore = at.Add(captureWindow)
		}
	case sdk.AttemptSucceeded:
		obs.AmountAuthorized = p.Amount
		obs.AmountCaptured = p.Amount
	case sdk.AttemptFailed:
		obs.Failure = mapFailure(p)
	}
	if p.Fee != nil && p.Currency != "" {
		fee := *p.Fee
		if p.Tax != nil {
			// Razorpay's fee includes GST; the tax portion is reported separately [Verified 2026-12].
			fee -= *p.Tax
			obs.ProviderTax = &sdk.Money{Amount: *p.Tax, Currency: p.Currency}
		}
		obs.ProviderFee = &sdk.Money{Amount: fee, Currency: p.Currency}
	}
	if p.Method == "upi" {
		obs.UTR = obs.RRN
	}
	return obs
}

func methodDetails(p payment) sdk.MethodDetails {
	md := sdk.MethodDetails{Wallet: p.Wallet}
	switch p.Method {
	case "upi":
		if p.VPA != "" {
			md.PayerVPAMasked = sdk.MaskVPA(p.VPA)
		}
	case "netbanking":
		md.BankCode = p.Bank
	case "card", "emi":
		if p.Card != nil {
			md.CardLast4 = p.Card.Last4
			md.CardNetwork = strings.ToLower(p.Card.Network)
			md.CardBrand = strings.ToLower(p.Card.Network)
			md.CardType = p.Card.Type
		}
	}
	return md
}

// orderObservation derives the attempt state from an order and all its payments.
//
// Precedence: any captured (or captured-then-refunded) payment → succeeded (extra captured
// payments are reported as duplicates); else any authorized payment → authorized; else the
// most recent payment's status; else the order status.
func orderObservation(o order, payments []payment, src sdk.ObservationSource, now time.Time) sdk.PaymentObservation {
	var captured, authorized []payment
	var latest *payment
	auto := notesMap(o.Notes)[noteCapture] == string(sdk.CaptureAutomatic)
	for i := range payments {
		p := payments[i]
		switch {
		case p.state() == sdk.AttemptSucceeded:
			captured = append(captured, p)
		case p.Status == "authorized": // wins over a later failed payment, whoever captures it
			authorized = append(authorized, p)
		}
		if latest == nil || p.CreatedAt > latest.CreatedAt || (p.CreatedAt == latest.CreatedAt && p.ID > latest.ID) {
			latest = &payments[i]
		}
	}
	var obs sdk.PaymentObservation
	switch {
	case len(captured) > 0:
		// The first payment is the order's; Razorpay lists the newest first.
		slices.SortStableFunc(captured, func(a, b payment) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) })
		obs = paymentObservation(captured[0], src, now)
		for _, p := range captured[1:] {
			if p.Status == "refunded" {
				continue // paid twice, but already returned
			}
			obs.DuplicateProviderPayments = append(obs.DuplicateProviderPayments, p.ID)
		}
	case len(authorized) > 0:
		obs = paymentObservation(authorized[0], src, now)
		for _, p := range authorized[1:] {
			if auto {
				break // Razorpay captures one payment per order and refunds the others
			}
			obs.DuplicateProviderPayments = append(obs.DuplicateProviderPayments, p.ID)
		}
	case latest != nil:
		obs = paymentObservation(*latest, src, now)
		if o.Status == "paid" {
			// A paid order has a captured payment that this listing does not show yet.
			obs = sdk.PaymentObservation{State: sdk.AttemptProcessing, ProviderStatusRaw: obs.ProviderStatusRaw, Source: src, ObservedAt: now}
		}
	default:
		st, ok := orderStatusMap.Lookup(o.Status)
		if !ok {
			st = sdk.AttemptUnknown
		}
		obs = sdk.PaymentObservation{State: st, Source: src, ObservedAt: now}
		if st == sdk.AttemptSucceeded {
			obs.AmountCaptured, obs.AmountAuthorized = o.AmountPaid, o.AmountPaid
		}
	}
	if auto && obs.State == sdk.AttemptAuthorized { // payments whose own notes were lost
		obs.State, obs.CaptureBefore = sdk.AttemptProcessing, time.Time{}
	}
	if o.Amount > 0 { // a fee the customer pays on top is not part of the PayMesh payment
		obs.AmountCaptured = min(obs.AmountCaptured, o.Amount)
	}
	obs.ProviderOrderID = o.ID
	obs.ProviderStatusRaw = "order:" + o.Status + "," + obs.ProviderStatusRaw
	obs.ProviderStatusRaw = strings.TrimSuffix(obs.ProviderStatusRaw, ",")
	return obs
}

func refundObservation(r refund, src sdk.ObservationSource, now time.Time) sdk.RefundObservation {
	st, ok := refundStatusMap.Lookup(r.Status)
	if !ok {
		st = sdk.RefundUnknown
	}
	obs := sdk.RefundObservation{
		State:             st,
		ProviderRefundID:  r.ID,
		ProviderStatusRaw: r.Status,
		Amount:            sdk.Money{Amount: r.Amount, Currency: r.Currency},
		SpeedProcessed:    r.SpeedProcessed,
		ARN:               acquirerString(r.AcquirerData, "arn"),
		RRN:               acquirerString(r.AcquirerData, "rrn"),
		UTR:               acquirerString(r.AcquirerData, "utr"),
		ObservedAt:        now,
		Source:            src,
	}
	if st == sdk.RefundFailed {
		obs.Failure = sdk.NewFailure(sdk.FailProcessingError, "refund_failed", "refund failed at provider")
	}
	return obs
}

func decodeItems[T any](c *collection) ([]T, error) {
	if c == nil {
		return nil, nil
	}
	out := make([]T, 0, len(c.Items))
	for _, raw := range c.Items {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
