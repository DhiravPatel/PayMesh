package cashfree

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---- provider entities (only the fields the adapter reads; API version 2023-08-01) ----

// flexID decodes an identifier that Cashfree has sent as a number in older API versions and a
// string from 2023-08-01 (cf_payment_id changed to string [Verified 2026-12]).
type flexID string

// UnmarshalJSON accepts a JSON string, number or null.
func (f *flexID) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexID(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("cashfree: id is neither string nor number")
	}
	*f = flexID(n.String())
	return nil
}

type order struct {
	CFOrderID        flexID      `json:"cf_order_id"`
	OrderID          string      `json:"order_id"`
	OrderAmount      json.Number `json:"order_amount"`
	OrderCurrency    string      `json:"order_currency"`
	OrderStatus      string      `json:"order_status"`
	PaymentSessionID string      `json:"payment_session_id"`
	OrderExpiryTime  string      `json:"order_expiry_time"`
	CreatedAt        string      `json:"created_at"`
}

type errorDetails struct {
	ErrorCode        string `json:"error_code"`
	ErrorDescription string `json:"error_description"`
	ErrorReason      string `json:"error_reason"`
	ErrorSource      string `json:"error_source"`
}

type payment struct {
	CFPaymentID           flexID          `json:"cf_payment_id"`
	OrderID               string          `json:"order_id"`
	PaymentStatus         string          `json:"payment_status"`
	PaymentAmount         json.Number     `json:"payment_amount"`
	PaymentCurrency       string          `json:"payment_currency"`
	OrderAmount           json.Number     `json:"order_amount"`
	IsCaptured            *bool           `json:"is_captured"`   // absent in webhooks
	Authorization         *authorization  `json:"authorization"` // pre-authorised payments only
	PaymentMessage        string          `json:"payment_message"`
	PaymentTime           string          `json:"payment_time"`
	PaymentCompletionTime string          `json:"payment_completion_time"`
	BankReference         string          `json:"bank_reference"`
	PaymentGroup          string          `json:"payment_group"`
	PaymentMethod         json.RawMessage `json:"payment_method"`
	ErrorDetails          *errorDetails   `json:"error_details"`
}

type authorization struct {
	Action         string      `json:"action"`
	Status         string      `json:"status"`
	CapturedAmount json.Number `json:"captured_amount"`
}

type refund struct {
	CFRefundID        flexID          `json:"cf_refund_id"`
	CFPaymentID       flexID          `json:"cf_payment_id"`
	RefundID          string          `json:"refund_id"`
	OrderID           string          `json:"order_id"`
	RefundAmount      json.Number     `json:"refund_amount"`
	RefundCurrency    string          `json:"refund_currency"`
	RefundStatus      string          `json:"refund_status"`
	RefundARN         string          `json:"refund_arn"`
	StatusDescription string          `json:"status_description"`
	RefundSpeed       json.RawMessage `json:"refund_speed"`
	ProcessedSpeed    string          `json:"processed_speed"` // webhooks send this instead of refund_speed
	RefundType        string          `json:"refund_type"`
	ProcessedAt       string          `json:"processed_at"`
	CreatedAt         string          `json:"created_at"`
}

// ---- status mapping tables (data, 05 §5.8) ----

// orderStatuses are the documented order statuses [Verified 2026-12, orders/create].
var orderStatuses = []string{"ACTIVE", "PAID", "EXPIRED", "TERMINATED", "TERMINATION_REQUESTED"}

// orderStatusMap is total over orderStatuses. ACTIVE is refined by the order's payments.
var orderStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"ACTIVE":                sdk.AttemptRequiresAction,
	"PAID":                  sdk.AttemptSucceeded,
	"EXPIRED":               sdk.AttemptExpired,
	"TERMINATED":            sdk.AttemptCancelled,
	"TERMINATION_REQUESTED": sdk.AttemptProcessing, // a payment may still complete
}

// paymentStatuses are the documented payment statuses [Verified 2026-12-08:
// https://www.cashfree.com/docs/payments/online/resources/payment-lifecycle].
var paymentStatuses = []string{"SUCCESS", "NOT_ATTEMPTED", "FAILED", "USER_DROPPED", "VOID", "CANCELLED", "PENDING", "FLAGGED"}

// paymentStatusMap is total over paymentStatuses.
var paymentStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"SUCCESS":       sdk.AttemptSucceeded, // refined by is_captured, see paymentState
	"NOT_ATTEMPTED": sdk.AttemptRequiresAction,
	"FAILED":        sdk.AttemptFailed,
	"USER_DROPPED":  sdk.AttemptFailed,
	"VOID":          sdk.AttemptCancelled,
	"CANCELLED":     sdk.AttemptFailed, // the bank confirmed too late and Cashfree reversed the money
	"PENDING":       sdk.AttemptProcessing,
	"FLAGGED":       sdk.AttemptProcessing, // high risk: the merchant approves or rejects it in the dashboard
}

// openStatuses can still become SUCCESS, also after the order has expired: Cashfree honours a
// payment started before the expiry until its transaction time limit (10 minutes to 24 hours).
var openStatuses = map[string]bool{"NOT_ATTEMPTED": true, "PENDING": true, "FLAGGED": true}

// paymentState maps one payment. A pre-authorised payment is SUCCESS while the money is only
// blocked. The adapter never asks for that, but Cashfree can switch it on for a whole account;
// such a payment stays processing until the merchant captures or voids it at Cashfree.
func paymentState(p payment) sdk.AttemptState {
	st, ok := paymentStatusMap.Lookup(p.PaymentStatus)
	if !ok {
		return sdk.AttemptUnknown
	}
	// Webhooks have no is_captured; there the message of the documented pre-authorisation samples
	// tells, and the status inquiry that follows decides.
	blocked := strings.HasPrefix(p.PaymentMessage, "PRE_AUTH")
	if p.IsCaptured != nil {
		blocked = !*p.IsCaptured
	}
	if st == sdk.AttemptSucceeded && blocked && !p.captureDone() {
		return sdk.AttemptProcessing
	}
	return st
}

// captureDone reports a finished capture of a pre-authorised payment. The documented UPI sample
// has one with is_captured false, so the authorization block counts too.
func (p payment) captureDone() bool {
	a := p.Authorization
	return a != nil && a.Action == "CAPTURE" && a.Status == "SUCCESS"
}

// statusFailures gives the failure for failed statuses that say more than any error code.
var statusFailures = map[string]sdk.FailureCode{
	"USER_DROPPED": sdk.FailCancelled,
	"CANCELLED":    sdk.FailExpired,
}

// refundStatuses: SUCCESS, PENDING, PENDING_APPROVAL, CANCELLED, ONHOLD, REJECTED [Verified
// 2026-12-08, refunds/create]. FAILED is not documented and kept only to be safe.
var refundStatuses = []string{"SUCCESS", "PENDING", "PENDING_APPROVAL", "CANCELLED", "ONHOLD", "REJECTED", "FAILED"}

var refundStatusMap = sdk.StatusMap[sdk.RefundState]{
	"SUCCESS":          sdk.RefundSucceeded,
	"PENDING":          sdk.RefundProcessing,
	"PENDING_APPROVAL": sdk.RefundProcessing,
	"ONHOLD":           sdk.RefundProcessing,
	"CANCELLED":        sdk.RefundFailed,
	"REJECTED":         sdk.RefundFailed,
	"FAILED":           sdk.RefundFailed,
}

// ---- error mapping (REQ-ERR-001) ----

// errorMap maps payment failures. Keys are, from most to least specific, "<group>:<reason>",
// "<reason>" (error_details.error_reason, lower case) and "<ERROR_CODE>" (error_code). The table
// is total over the error codes of Cashfree's payment error list [Verified 2026-12-08:
// https://gocashassets.s3.ap-south-1.amazonaws.com/repostmancollection/Error+List.xlsx, linked
// from https://www.cashfree.com/docs/api-reference/payments/errors]; reasons that say no more
// than their code are left to the code. The choices themselves are PayMesh decisions.
var errorMap = sdk.ErrorMap{
	// error codes
	"GATEWAY_ERROR":               sdk.FailProcessingError,
	"NETWORK_ERROR":               sdk.FailProcessingError,
	"upi:NETWORK_ERROR":           sdk.FailUPIBankUnavailable,
	"net_banking:NETWORK_ERROR":   sdk.FailNetbankingBankUnavailable,
	"NETWOR_ERROR":                sdk.FailProcessingError, // spelled like this in the list
	"MERCHANT_BLOCKED":            sdk.FailUPICustomerDeclined,
	"PAYMENT_INSTRUMENT_BLOCKED":  sdk.FailCardDeclined,
	"PAYMENT_INSTRUMENT_INACTIVE": sdk.FailCardDeclined,
	"TRANSACTION_CANCELLED":       sdk.FailCancelled,
	"TRANSACTION_DECLINED":        sdk.FailCardDeclined,
	"upi:TRANSACTION_DECLINED":    sdk.FailProcessingError, // mostly the bank, not the customer
	"TRANSACTION_FAILED":          sdk.FailProcessingError,
	"TRANSACTION_NOT_INITIATED":   sdk.FailProcessingError,
	"VALIDATION_ERROR":            sdk.FailAmountLimitExceeded, // listed only for a transaction limit
	"VALIDATION_FAILED":           sdk.FailProcessingError,
	"VALIDATION_FAILURE":          sdk.FailProcessingError,

	// The list says of these two that it is not sure whether the bank took the money.
	"response_awaited":      sdk.FailUnknown,
	"duplicate_transaction": sdk.FailUnknown,

	// funds and limits
	"insufficient_funds":              sdk.FailInsufficientFunds,
	"wallet:insufficient_funds":       sdk.FailWalletInsufficientBalance,
	"credit_limit":                    sdk.FailInsufficientFunds,
	"transaction_amount_limit":        sdk.FailAmountLimitExceeded,
	"maximum_amount_limit":            sdk.FailAmountLimitExceeded,
	"minimum_amount_limit":            sdk.FailAmountLimitExceeded,
	"merchant_transaction_limit":      sdk.FailAmountLimitExceeded,
	"amount_limit_exceed":             sdk.FailAmountLimitExceeded,
	"transaction_limit_exceed":        sdk.FailAmountLimitExceeded,
	"debit_amount_limit":              sdk.FailAmountLimitExceeded,
	"limit_exceed":                    sdk.FailAmountLimitExceeded,
	"daily_amount_limit":              sdk.FailAmountLimitExceeded,
	"upi:daily_amount_limit":          sdk.FailUPIDailyLimitExceeded,
	"daily_limit_exceed":              sdk.FailAmountLimitExceeded,
	"upi:daily_limit_exceed":          sdk.FailUPIDailyLimitExceeded,
	"transaction_count_limit":         sdk.FailAmountLimitExceeded,
	"upi:transaction_count_limit":     sdk.FailUPIDailyLimitExceeded,
	"transaction_frequency_limit":     sdk.FailAmountLimitExceeded,
	"upi:transaction_frequency_limit": sdk.FailUPIDailyLimitExceeded,

	// card details
	"expired_card":         sdk.FailExpiredCard,
	"card_expired":         sdk.FailExpiredCard,
	"invalid_expiry_date":  sdk.FailExpiredCard,
	"invalid_expiray_date": sdk.FailExpiredCard,
	"invalid_card_expiry":  sdk.FailExpiredCard,
	"invalid_cvv":          sdk.FailIncorrectCVC,
	"invalid_card_cvv":     sdk.FailIncorrectCVC,
	"invalid_card_number":  sdk.FailCardDeclined,
	"invalid_cardnumber":   sdk.FailCardDeclined,
	"not_honoured":         sdk.FailDoNotHonor,

	// authentication
	"invalid_pin":           sdk.FailAuthenticationFailed,
	"invalid_mpin":          sdk.FailAuthenticationFailed,
	"invalid_atmpin":        sdk.FailAuthenticationFailed,
	"inactive_pin":          sdk.FailAuthenticationFailed,
	"invalid_otp":           sdk.FailAuthenticationFailed,
	"pin_try_exceeded":      sdk.FailAuthenticationFailed,
	"transaction_pin_limit": sdk.FailAuthenticationFailed,
	"auth_failure":          sdk.FailAuthenticationFailed,
	"authentication_error":  sdk.FailAuthenticationFailed,
	"fingerprint_mismatch":  sdk.FailAuthenticationFailed,

	// the customer said no, or was too late
	"customer_cancelled":         sdk.FailCancelled,
	"user_cancelled":             sdk.FailCancelled,
	"user_dropped":               sdk.FailCancelled,
	"customer_inactive":          sdk.FailCancelled,
	"user_decline":               sdk.FailCancelled,
	"upi:customer_cancelled":     sdk.FailUPICustomerDeclined,
	"upi:user_cancelled":         sdk.FailUPICustomerDeclined,
	"upi:user_decline":           sdk.FailUPICustomerDeclined,
	"upi:auth_declined":          sdk.FailUPICustomerDeclined,
	"request_expired":            sdk.FailExpired,
	"upi:request_expired":        sdk.FailUPITimeoutCustomer,
	"auth_timeout":               sdk.FailExpired,
	"upi:auth_timeout":           sdk.FailUPITimeoutCustomer,
	"transaction_time_limit":     sdk.FailExpired,
	"upi:transaction_time_limit": sdk.FailUPITimeoutCustomer,
	"transaction_timeout":        sdk.FailExpired,

	// UPI ID
	"invalid_vpa":           sdk.FailUPIVPAInvalid,
	"expired_vpa":           sdk.FailUPIVPAInvalid,
	"vpa_not_exist":         sdk.FailUPIVPAInvalid,
	"vpa_resolution_failed": sdk.FailUPIVPAInvalid,

	// the bank or the UPI app is down
	"bank_offline":                     sdk.FailProcessingError,
	"issuer_bank_offline":              sdk.FailProcessingError,
	"bank_server_downtime":             sdk.FailProcessingError,
	"upi:bank_server_downtime":         sdk.FailUPIBankUnavailable,
	"net_banking:bank_server_downtime": sdk.FailNetbankingBankUnavailable,
	"upi:bank_offline":                 sdk.FailUPIBankUnavailable,
	"net_banking:bank_offline":         sdk.FailNetbankingBankUnavailable,
	"upi:issuer_bank_offline":          sdk.FailUPIBankUnavailable,
	"net_banking:issuer_bank_offline":  sdk.FailNetbankingBankUnavailable,
	"upi:psp_unresponsive":             sdk.FailUPIBankUnavailable,
	"upi:psp_timeout":                  sdk.FailUPIBankUnavailable,
	"upi:psp_server_downtime":          sdk.FailUPIBankUnavailable,

	// risk
	"fraud_detected":       sdk.FailRiskRejectedByProvider,
	"risk_denied":          sdk.FailRiskRejectedByProvider,
	"exceeds_risk":         sdk.FailRiskRejectedByProvider,
	"law_violation":        sdk.FailRiskRejectedByProvider,
	"compliance_violation": sdk.FailRiskRejectedByProvider,
	"psp_decline_spam":     sdk.FailRiskRejectedByProvider,

	// the merchant's set-up at Cashfree
	"inactive_terminal":               sdk.FailProviderConfiguration,
	"terminal_configuration_error":    sdk.FailProviderConfiguration,
	"credentials_missing":             sdk.FailProviderConfiguration,
	"invalid_merchant":                sdk.FailProviderConfiguration,
	"account_blocked_merchant":        sdk.FailProviderConfiguration,
	"payment_instrument_not_register": sdk.FailProviderConfiguration,
	"invalid_currency":                sdk.FailProviderConfiguration,
	"currency_not_supported":          sdk.FailProviderConfiguration,
}

// listedErrorCodes are the error codes of Cashfree's payment error list.
var listedErrorCodes = []string{"GATEWAY_ERROR", "NETWORK_ERROR", "NETWOR_ERROR", "MERCHANT_BLOCKED",
	"PAYMENT_INSTRUMENT_BLOCKED", "PAYMENT_INSTRUMENT_INACTIVE", "TRANSACTION_CANCELLED", "TRANSACTION_DECLINED",
	"TRANSACTION_FAILED", "TRANSACTION_NOT_INITIATED", "VALIDATION_ERROR", "VALIDATION_FAILED", "VALIDATION_FAILURE"}

// mapFailure maps a failed payment to a normalized failure (REQ-ERR-002: unmapped → unknown).
func mapFailure(p payment, fallback *errorDetails) *sdk.Failure {
	ed := p.ErrorDetails
	if ed == nil {
		ed = fallback
	}
	if ed == nil {
		ed = &errorDetails{}
	}
	providerCode, msg := ed.ErrorCode, safeMessage(ed.ErrorDescription)
	if providerCode == "" {
		msg = safeMessage(p.PaymentMessage)
	}
	if c, ok := statusFailures[p.PaymentStatus]; ok {
		if providerCode == "" {
			providerCode = p.PaymentStatus
		}
		return sdk.NewFailure(c, providerCode, msg)
	}
	reason, group := strings.ToLower(strings.TrimSpace(ed.ErrorReason)), groupOf(p)
	for _, key := range []string{group + ":" + reason, reason, group + ":" + ed.ErrorCode} {
		if c, ok := errorMap[key]; ok {
			return sdk.NewFailure(c, providerCode, msg)
		}
	}
	f, _ := errorMap.Map(providerCode, msg)
	return f
}

// groupOf normalizes payment_group to the error-map override prefix.
func groupOf(p payment) string {
	switch g := strings.ToLower(p.PaymentGroup); {
	case g == "upi" || strings.HasPrefix(g, "upi"):
		return "upi"
	case g == "net_banking" || g == "netbanking":
		return "net_banking"
	default:
		return g
	}
}

// ---- entity → observation ----

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05-07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func amountOf(n json.Number, cur string) (int64, error) {
	if n == "" {
		return 0, nil
	}
	return sdk.ParseDecimal(n.String(), cur)
}

// capturedAmount is what the customer paid towards the order. payment_amount is larger than the
// order when the merchant lets Cashfree add a service fee, and smaller when an offer applied
// [Verified 2026-12-08: PaymentEntity.order_amount and the payment webhook samples]. The fee is
// not part of the PayMesh payment, so the result never exceeds the order amount.
func capturedAmount(p payment, orderAmount json.Number, orderCurrency string) (int64, error) {
	if orderAmount == "" {
		orderAmount = p.OrderAmount
	}
	if orderCurrency == "" {
		orderCurrency = p.PaymentCurrency
	}
	limit, err := amountOf(orderAmount, orderCurrency)
	if err != nil {
		return 0, fmt.Errorf("order_amount: %w", err)
	}
	if p.PaymentCurrency != "" && p.PaymentCurrency != orderCurrency && limit > 0 {
		return limit, nil
	}
	n := p.PaymentAmount
	if p.captureDone() && p.Authorization.CapturedAmount != "" {
		n = p.Authorization.CapturedAmount
	}
	paid, err := amountOf(n, orderCurrency)
	if err != nil {
		return 0, fmt.Errorf("payment_amount: %w", err)
	}
	if limit > 0 && (paid > limit || paid == 0) {
		return limit, nil
	}
	return paid, nil
}

// paymentObservation maps one payment of order o. fallback carries webhook-level error_details
// (webhooks put them next to, not inside, the payment).
func paymentObservation(o order, p payment, fallback *errorDetails, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	st := paymentState(p)
	obs := sdk.PaymentObservation{
		State:             st,
		ProviderPaymentID: string(p.CFPaymentID),
		ProviderStatusRaw: "payment:" + p.PaymentStatus,
		Source:            src,
		ObservedAt:        now,
		MethodDetails:     methodDetails(p),
		RRN:               bankReference(p.BankReference),
	}
	switch st {
	case sdk.AttemptSucceeded:
		amt, err := capturedAmount(p, o.OrderAmount, o.OrderCurrency)
		if err != nil {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, fmt.Errorf("cashfree: %w", err))
		}
		obs.AmountAuthorized, obs.AmountCaptured = amt, amt
	case sdk.AttemptFailed:
		obs.Failure = mapFailure(p, fallback)
	}
	if groupOf(p) == "upi" {
		obs.UTR = obs.RRN
	}
	return obs, nil
}

// bankReference drops the placeholders Cashfree sends when there is no reference.
func bankReference(s string) string {
	s = strings.TrimSpace(s)
	switch strings.ToUpper(s) {
	case "NA", "N/A", "NULL", "0":
		return ""
	}
	return s
}

func methodDetails(p payment) sdk.MethodDetails {
	var pm struct {
		UPI *struct {
			UPIID string `json:"upi_id"`
		} `json:"upi"`
		Card *struct {
			CardNumber  string `json:"card_number"`
			CardNetwork string `json:"card_network"`
			CardType    string `json:"card_type"`
		} `json:"card"`
		Netbanking *struct {
			BankCode json.RawMessage `json:"netbanking_bank_code"`
		} `json:"netbanking"`
		App *struct {
			Provider string `json:"provider"`
		} `json:"app"`
	}
	var md sdk.MethodDetails
	if len(p.PaymentMethod) == 0 || p.PaymentMethod[0] != '{' || json.Unmarshal(p.PaymentMethod, &pm) != nil {
		return md
	}
	if pm.UPI != nil && pm.UPI.UPIID != "" {
		md.PayerVPAMasked = sdk.MaskVPA(pm.UPI.UPIID)
	}
	if pm.Card != nil {
		n := strings.TrimSpace(pm.Card.CardNumber)
		if len(n) >= 4 {
			last := n[len(n)-4:]
			if strings.Trim(last, "0123456789") == "" {
				md.CardLast4 = last
			}
		}
		md.CardNetwork = strings.ToLower(pm.Card.CardNetwork)
		md.CardBrand = md.CardNetwork
		md.CardType = pm.Card.CardType
	}
	if pm.Netbanking != nil && len(pm.Netbanking.BankCode) > 0 {
		var s flexID
		if json.Unmarshal(pm.Netbanking.BankCode, &s) == nil {
			md.BankCode = string(s)
		}
	}
	if pm.App != nil {
		md.Wallet = pm.App.Provider
	}
	return md
}

// orderObservation derives the attempt state from an order and its payments.
//
// Precedence: a captured payment is succeeded (further ones are duplicates); a blocked
// (pre-authorised) payment is processing; a PAID, TERMINATED or TERMINATION_REQUESTED order
// decides; then any payment that can still succeed, so that a newer failed try, or the expiry of
// the order, never reports a payment as over while money may still move; then EXPIRED; then the
// latest payment; and with no payments the customer has still to act.
func orderObservation(o order, payments []payment, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	var paid, held, open, latest *payment
	var duplicates []string
	for i := range payments {
		p := &payments[i]
		if latest == nil || laterThan(*p, *latest) {
			latest = p
		}
		switch {
		case paymentState(*p) == sdk.AttemptSucceeded && paid == nil:
			paid = p
		case paymentState(*p) == sdk.AttemptSucceeded:
			if laterThan(*paid, *p) {
				paid, p = p, paid // the first one paid the order
			}
			duplicates = append(duplicates, string(p.CFPaymentID))
		case p.PaymentStatus == "SUCCESS":
			held = p
		case openStatuses[p.PaymentStatus] && (open == nil || laterThan(*p, *open)):
			open = p
		}
	}
	orderState, known := orderStatusMap.Lookup(o.OrderStatus)
	if !known {
		orderState = sdk.AttemptUnknown
	}
	use := latest
	switch {
	case paid != nil:
		use = paid
	case held != nil:
		use = held
	case !known, o.OrderStatus != "ACTIVE" && o.OrderStatus != "EXPIRED":
		use = nil
	case open != nil:
		use = open
	case o.OrderStatus == "EXPIRED":
		use = nil
	}
	obs := sdk.PaymentObservation{State: orderState, Source: src, ObservedAt: now}
	var err error
	switch {
	case use != nil:
		if obs, err = paymentObservation(o, *use, nil, src, now); err != nil {
			return sdk.PaymentObservation{}, err
		}
		obs.DuplicateProviderPayments = duplicates
		if o.OrderStatus == "EXPIRED" && obs.State == sdk.AttemptRequiresAction {
			obs.State = sdk.AttemptProcessing // no new try is possible, the last one is still running
		}
	case orderState == sdk.AttemptSucceeded:
		amt, err := amountOf(o.OrderAmount, o.OrderCurrency)
		if err != nil {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, fmt.Errorf("cashfree: order_amount: %w", err))
		}
		obs.AmountAuthorized, obs.AmountCaptured = amt, amt
	case orderState == sdk.AttemptExpired:
		obs.Failure = sdk.NewFailure(sdk.FailExpired, o.OrderStatus, "order expired")
	}
	obs.ProviderOrderID = string(o.CFOrderID)
	obs.ProviderStatusRaw = strings.TrimSuffix("order:"+o.OrderStatus+","+obs.ProviderStatusRaw, ",")
	return obs, nil
}

func laterThan(a, b payment) bool {
	ta, tb := parseTime(a.PaymentTime), parseTime(b.PaymentTime)
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	return string(a.CFPaymentID) > string(b.CFPaymentID)
}

// refundSpeedProcessed reads refund_speed {requested, accepted, processed, message} (API) or
// processed_speed (webhooks) [Verified 2026-12-08].
func refundSpeedProcessed(r refund) string {
	var speed struct {
		Processed string `json:"processed"`
	}
	if len(r.RefundSpeed) > 0 {
		_ = json.Unmarshal(r.RefundSpeed, &speed) // an unexpected shape only loses the speed
	}
	if speed.Processed == "" {
		speed.Processed = r.ProcessedSpeed
	}
	if strings.EqualFold(speed.Processed, "STANDARD") {
		return "normal"
	}
	return strings.ToLower(speed.Processed)
}

func refundObservation(r refund, src sdk.ObservationSource, now time.Time) (sdk.RefundObservation, error) {
	st, ok := refundStatusMap.Lookup(r.RefundStatus)
	if !ok {
		st = sdk.RefundUnknown
	}
	amt, err := amountOf(r.RefundAmount, r.RefundCurrency)
	if err != nil {
		return sdk.RefundObservation{}, sdk.ProtocolError(200, fmt.Errorf("cashfree: refund_amount: %w", err))
	}
	obs := sdk.RefundObservation{
		State:             st,
		ProviderRefundID:  string(r.CFRefundID),
		ProviderStatusRaw: r.RefundStatus,
		Amount:            sdk.Money{Amount: amt, Currency: r.RefundCurrency},
		SpeedProcessed:    refundSpeedProcessed(r),
		ARN:               bankReference(r.RefundARN),
		ObservedAt:        now,
		Source:            src,
	}
	if st == sdk.RefundFailed {
		obs.Failure = sdk.NewFailure(sdk.FailProcessingError, r.RefundStatus, safeMessage(r.StatusDescription))
	}
	if r.RefundType == "PAYMENT_AUTO_REFUND" || r.RefundType == "UNRECONCILED_AUTO_REFUND" {
		obs.Origin = "provider_auto"
	}
	return obs, nil
}

// disputeState maps a dispute webhook [Verified 2026-12-08:
// https://www.cashfree.com/docs/api-reference/payments/latest/disputes/dispute-webhooks].
// dispute_status is <stage>_<status>. The same dispute can move on to a later stage, so it is
// final only with DISPUTE_CLOSED. A retrieval is a request for documents and moves no money.
func disputeState(event, status string) (sdk.DisputeStatus, bool) {
	closed := event == "DISPUTE_CLOSED"
	if strings.HasPrefix(status, "RETRIEVAL_") {
		switch {
		case closed:
			return sdk.DisputeWarningClosed, true
		case strings.HasSuffix(status, "_CREATED"), strings.HasSuffix(status, "_INSUFFICIENT_EVIDENCE"):
			return sdk.DisputeWarningNeedsResponse, true
		}
		return sdk.DisputeUnderReview, true
	}
	switch {
	case strings.HasSuffix(status, "_MERCHANT_WON") && closed:
		return sdk.DisputeWon, true
	case strings.HasSuffix(status, "_MERCHANT_LOST") && closed:
		return sdk.DisputeLost, true
	case strings.HasSuffix(status, "_MERCHANT_ACCEPTED") && closed:
		return sdk.DisputeAccepted, true
	case closed:
		return "", false
	case strings.HasSuffix(status, "_CREATED"), strings.HasSuffix(status, "_INSUFFICIENT_EVIDENCE"):
		return sdk.DisputeNeedsResponse, true
	case strings.HasSuffix(status, "_DOCS_RECEIVED"), strings.HasSuffix(status, "_UNDER_REVIEW"),
		strings.Contains(status, "_MERCHANT_"):
		return sdk.DisputeUnderReview, true
	}
	return "", false
}
