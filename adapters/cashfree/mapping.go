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
	PaymentMessage        string          `json:"payment_message"`
	PaymentTime           string          `json:"payment_time"`
	PaymentCompletionTime string          `json:"payment_completion_time"`
	BankReference         string          `json:"bank_reference"`
	PaymentGroup          string          `json:"payment_group"`
	PaymentMethod         json.RawMessage `json:"payment_method"`
	ErrorDetails          *errorDetails   `json:"error_details"`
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

// paymentStatuses are the documented payment statuses [Verified 2026-12, get-payments-for-an-order].
var paymentStatuses = []string{"SUCCESS", "NOT_ATTEMPTED", "FAILED", "USER_DROPPED", "VOID", "CANCELLED", "PENDING"}

// paymentStatusMap is total over paymentStatuses.
var paymentStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"SUCCESS":       sdk.AttemptSucceeded,
	"NOT_ATTEMPTED": sdk.AttemptRequiresAction,
	"FAILED":        sdk.AttemptFailed,
	"USER_DROPPED":  sdk.AttemptFailed,
	"VOID":          sdk.AttemptCancelled,
	"CANCELLED":     sdk.AttemptFailed,
	"PENDING":       sdk.AttemptProcessing,
}

// statusFailures gives the failure for failed statuses that carry no error_details meaning.
var statusFailures = map[string]sdk.FailureCode{
	"USER_DROPPED": sdk.FailCancelled,
	"CANCELLED":    sdk.FailCancelled,
}

// refundStatuses: SUCCESS, PENDING, PENDING_APPROVAL, CANCELLED, ONHOLD, REJECTED [Verified
// 2026-12, refunds/create]; FAILED from spec 07 §7.1.4 [Unverified].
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

// errorMap maps error_details.error_code to normalized failure codes. "<group>:<code>" keys
// (group = payment_group, e.g. "upi") override the generic entry. Cashfree publishes the full
// payment-failure code list only as a downloadable spreadsheet, which was not reviewed; only
// TRANSACTION_DECLINED is confirmed [Verified 2026-12]. The rest are [Unverified] guesses kept
// so that common failures are not reported as unknown; confirm with a test account.
var errorMap = sdk.ErrorMap{
	"TRANSACTION_DECLINED":     sdk.FailCardDeclined,
	"upi:TRANSACTION_DECLINED": sdk.FailUPICustomerDeclined,

	// [Unverified]
	"INSUFFICIENT_FUNDS":           sdk.FailInsufficientFunds,
	"AUTHENTICATION_FAILED":        sdk.FailAuthenticationFailed,
	"AUTHENTICATION_ERROR":         sdk.FailAuthenticationFailed,
	"INVALID_VPA":                  sdk.FailUPIVPAInvalid,
	"TRANSACTION_TIMEOUT":          sdk.FailExpired,
	"upi:TRANSACTION_TIMEOUT":      sdk.FailUPITimeoutCustomer,
	"BANK_UNAVAILABLE":             sdk.FailProcessingError,
	"upi:BANK_UNAVAILABLE":         sdk.FailUPIBankUnavailable,
	"net_banking:BANK_UNAVAILABLE": sdk.FailNetbankingBankUnavailable,
	"RISK_REJECTED":                sdk.FailRiskRejectedByProvider,
	"PAYMENT_METHOD_UNSUPPORTED":   sdk.FailProviderConfiguration,
	"CARD_EXPIRED":                 sdk.FailExpiredCard,
	"INVALID_CVV":                  sdk.FailIncorrectCVC,
	"LIMIT_EXCEEDED":               sdk.FailAmountLimitExceeded,
	"upi:LIMIT_EXCEEDED":           sdk.FailUPIDailyLimitExceeded,
	"USER_DROPPED":                 sdk.FailCancelled,
	"PAYMENT_FAILED":               sdk.FailProcessingError,
}

// verifiedErrorCodes are payment failure codes seen in official docs [Verified 2026-12].
var verifiedErrorCodes = []string{"TRANSACTION_DECLINED"}

// unverifiedErrorCodes are mapped defensively [Unverified].
var unverifiedErrorCodes = []string{
	"INSUFFICIENT_FUNDS", "AUTHENTICATION_FAILED", "AUTHENTICATION_ERROR", "INVALID_VPA",
	"TRANSACTION_TIMEOUT", "BANK_UNAVAILABLE", "RISK_REJECTED", "PAYMENT_METHOD_UNSUPPORTED",
	"CARD_EXPIRED", "INVALID_CVV", "LIMIT_EXCEEDED", "USER_DROPPED", "PAYMENT_FAILED",
}

// mapFailure maps a failed payment to a normalized failure (REQ-ERR-002: unmapped → unknown).
func mapFailure(p payment, fallback *errorDetails) *sdk.Failure {
	ed := p.ErrorDetails
	if ed == nil {
		ed = fallback
	}
	if ed == nil || ed.ErrorCode == "" {
		if c, ok := statusFailures[p.PaymentStatus]; ok {
			return sdk.NewFailure(c, p.PaymentStatus, safeMessage(p.PaymentMessage))
		}
		f, _ := errorMap.Map("", safeMessage(p.PaymentMessage))
		return f
	}
	msg := safeMessage(ed.ErrorDescription)
	// The status itself (customer dropped / cancelled) is more specific than any error code.
	if c, ok := statusFailures[p.PaymentStatus]; ok {
		return sdk.NewFailure(c, ed.ErrorCode, msg)
	}
	if c, ok := errorMap[groupOf(p)+":"+ed.ErrorCode]; ok {
		return sdk.NewFailure(c, ed.ErrorCode, msg)
	}
	f, _ := errorMap.Map(ed.ErrorCode, msg)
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

// paymentObservation maps one Cashfree payment entity. fallback carries webhook-level
// error_details (webhooks put them next to, not inside, the payment).
func paymentObservation(p payment, fallback *errorDetails, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	st, ok := paymentStatusMap.Lookup(p.PaymentStatus)
	if !ok {
		st = sdk.AttemptUnknown
	}
	obs := sdk.PaymentObservation{
		State:             st,
		ProviderPaymentID: string(p.CFPaymentID),
		ProviderStatusRaw: "payment:" + p.PaymentStatus,
		Source:            src,
		ObservedAt:        now,
		MethodDetails:     methodDetails(p),
	}
	if st == sdk.AttemptSucceeded {
		amt, err := amountOf(p.PaymentAmount, p.PaymentCurrency)
		if err != nil {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, fmt.Errorf("cashfree: payment_amount: %w", err))
		}
		obs.AmountAuthorized, obs.AmountCaptured = amt, amt
	}
	if st == sdk.AttemptFailed {
		obs.Failure = mapFailure(p, fallback)
	}
	obs.RRN = p.BankReference
	if groupOf(p) == "upi" {
		obs.UTR = p.BankReference
	}
	return obs, nil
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
// Precedence: any SUCCESS payment → succeeded (further SUCCESS payments are reported as
// duplicates); otherwise a non-ACTIVE order status decides; an ACTIVE order follows its most
// recent payment (by payment_time); with no payments it awaits the customer.
func orderObservation(o order, payments []payment, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	var success []payment
	var latest *payment
	for i := range payments {
		p := payments[i]
		if p.PaymentStatus == "SUCCESS" {
			success = append(success, p)
		}
		if latest == nil || laterThan(p, *latest) {
			latest = &payments[i]
		}
	}
	var obs sdk.PaymentObservation
	var err error
	orderState, known := orderStatusMap.Lookup(o.OrderStatus)
	switch {
	case len(success) > 0:
		obs, err = paymentObservation(success[0], nil, src, now)
		for _, p := range success[1:] {
			obs.DuplicateProviderPayments = append(obs.DuplicateProviderPayments, string(p.CFPaymentID))
		}
	case !known:
		obs = sdk.PaymentObservation{State: sdk.AttemptUnknown, Source: src, ObservedAt: now}
	case o.OrderStatus != "ACTIVE":
		obs = sdk.PaymentObservation{State: orderState, Source: src, ObservedAt: now}
		if latest != nil {
			obs.ProviderPaymentID = string(latest.CFPaymentID)
		}
		switch orderState {
		case sdk.AttemptSucceeded:
			amt, perr := amountOf(o.OrderAmount, o.OrderCurrency)
			if perr != nil {
				return sdk.PaymentObservation{}, sdk.ProtocolError(200, fmt.Errorf("cashfree: order_amount: %w", perr))
			}
			obs.AmountAuthorized, obs.AmountCaptured = amt, amt
		case sdk.AttemptExpired:
			obs.Failure = sdk.NewFailure(sdk.FailExpired, o.OrderStatus, "order expired")
		}
	case latest != nil:
		obs, err = paymentObservation(*latest, nil, src, now)
	default:
		obs = sdk.PaymentObservation{State: orderState, Source: src, ObservedAt: now}
	}
	if err != nil {
		return sdk.PaymentObservation{}, err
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

// refundSpeedProcessed reads refund_speed, an object {requested, accepted, processed, message}
// in recent API versions [Verified 2026-12] or a plain string in older ones [Unverified].
func refundSpeedProcessed(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 && raw[0] == '{' {
		var o struct {
			Processed string `json:"processed"`
		}
		if json.Unmarshal(raw, &o) == nil {
			s = o.Processed
		}
	} else if len(raw) > 0 {
		_ = json.Unmarshal(raw, &s)
	}
	switch strings.ToUpper(s) {
	case "INSTANT":
		return "instant"
	case "STANDARD":
		return "normal"
	}
	return strings.ToLower(s)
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
		SpeedProcessed:    refundSpeedProcessed(r.RefundSpeed),
		ARN:               r.RefundARN,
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
