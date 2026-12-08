package phonepe

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---- provider entities (only the fields the adapter reads) [Verified 2026-12-08,
// api-reference/order-status and api-reference/refund] ----

// paise decodes an amount given as a JSON integer or, as the field table says, a string.
type paise int64

// UnmarshalJSON implements json.Unmarshaler.
func (p *paise) UnmarshalJSON(b []byte) error {
	s := string(bytes.Trim(b, `"`))
	if s == "" || s == "null" {
		*p = 0
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return errors.New("invalid amount")
	}
	*p = paise(n)
	return nil
}

type order struct {
	MerchantOrderID   string    `json:"merchantOrderId"`
	OrderID           string    `json:"orderId"`
	State             string    `json:"state"`
	Amount            paise     `json:"amount"`
	ErrorCode         string    `json:"errorCode"`
	DetailedErrorCode string    `json:"detailedErrorCode"`
	PaymentDetails    []payment `json:"paymentDetails"`
	PaymentFlow       struct {
		Type string `json:"type"`
	} `json:"paymentFlow"`
	ErrorContext struct {
		Description string `json:"description"`
	} `json:"errorContext"`
}

// payment is one attempt of the customer on PhonePe's page, or one transaction of a refund.
type payment struct {
	TransactionID     string  `json:"transactionId"`
	PaymentMode       string  `json:"paymentMode"`
	State             string  `json:"state"`
	ErrorCode         string  `json:"errorCode"`
	DetailedErrorCode string  `json:"detailedErrorCode"`
	Splits            []split `json:"splitInstruments"`
	split
}

type split struct {
	Rail struct {
		UTR string `json:"utr"`
		VPA string `json:"vpa"`
	} `json:"rail"`
	Instrument struct {
		Type             string `json:"type"`
		BankID           string `json:"bankId"`
		ARN              string `json:"arn"`
		BRN              string `json:"brn"`
		CardNetwork      string `json:"cardNetwork"`
		MaskedCardNumber string `json:"maskedCardNumber"`
	} `json:"instrument"`
}

// parts returns the instruments of a payment: its own, then the parts of a split payment.
func (p payment) parts() []split { return append([]split{p.split}, p.Splits...) }

type refund struct {
	MerchantRefundID        string    `json:"merchantRefundId"`
	OriginalMerchantOrderID string    `json:"originalMerchantOrderId"`
	RefundID                string    `json:"refundId"`
	State                   string    `json:"state"`
	Amount                  paise     `json:"amount"`
	ErrorCode               string    `json:"errorCode"`
	DetailedErrorCode       string    `json:"detailedErrorCode"`
	PaymentDetails          []payment `json:"paymentDetails"`
	Splits                  []split   `json:"splitInstruments"`
}

// codeNoSuchOrder: "No entry found for given merchant order id".
const codeNoSuchOrder = "INVALID_MERCHANT_ORDER_ID"

// ---- status mapping tables (data, 05 §5.8) [Verified 2026-12-08, uat-testing-go-live/uat-checklist] ----

// orderStateMap maps the root state, the only one PhonePe allows a merchant to rely on.
var orderStateMap = sdk.StatusMap[sdk.AttemptState]{
	"PENDING":   sdk.AttemptProcessing, // requires_action while no payment is under way
	"COMPLETED": sdk.AttemptSucceeded,
	"FAILED":    sdk.AttemptFailed,
	// Mandate debits: PhonePe tells the customer, then debits a day later.
	"NOTIFICATION_IN_PROGRESS": sdk.AttemptProcessing,
	"NOTIFIED":                 sdk.AttemptProcessing,
}

var refundStateMap = sdk.StatusMap[sdk.RefundState]{
	"PENDING":   sdk.RefundProcessing,
	"CONFIRMED": sdk.RefundProcessing, // "still in progress, not yet final"
	"COMPLETED": sdk.RefundSucceeded,
	"FAILED":    sdk.RefundFailed,
}

// ---- error mapping (REQ-ERR-001) ----

// errorMap maps detailedErrorCode, then errorCode [Verified 2026-12-08, error-codes/common-errors].
// Codes PhonePe explains only as a "temporary technical issue" are processing errors; anything
// else is unknown (REQ-ERR-002).
var errorMap = sdk.ErrorMap{
	// UPI (detailed codes)
	"Z9": sdk.FailInsufficientFunds, "IE": sdk.FailInsufficientFunds,
	"ZM": sdk.FailAuthenticationFailed, "Z6": sdk.FailAuthenticationFailed, "AM": sdk.FailAuthenticationFailed,
	"Z7": sdk.FailUPIDailyLimitExceeded, "Z8": sdk.FailUPIDailyLimitExceeded,
	"U03": sdk.FailAmountLimitExceeded, "ZU": sdk.FailAmountLimitExceeded,
	"U69": sdk.FailUPITimeoutCustomer, "REQUEST_TIME_OUT": sdk.FailUPITimeoutCustomer,
	"ZA": sdk.FailUPICustomerDeclined, "REQUEST_DECLINE_BY_REQUESTEE": sdk.FailUPICustomerDeclined,
	"ZH":  sdk.FailUPIVPAInvalid,
	"U90": sdk.FailUPIBankUnavailable, "UT": sdk.FailUPIBankUnavailable, "U28": sdk.FailUPIBankUnavailable,
	"XB": sdk.FailUPIBankUnavailable, "XY": sdk.FailUPIBankUnavailable, "S96": sdk.FailUPIBankUnavailable,
	"XT": sdk.FailUPIBankUnavailable, "IR": sdk.FailUPIBankUnavailable,

	// the customer left
	"ORDER_EXPIRED": sdk.FailExpired, "TXN_AUTO_FAILED": sdk.FailExpired, "TIMED_OUT": sdk.FailExpired,
	"AUTH_TIMEOUT": sdk.FailExpired, "TRANSACTION_TIME_OUT": sdk.FailExpired, "CONNECTION_TIMEOUT": sdk.FailExpired,
	"ORDER_CANCELLED_BY_USER": sdk.FailCancelled, "CANCELLED_BY_USER": sdk.FailCancelled, "TXN_CANCELLED": sdk.FailCancelled,

	// PhonePe blocked the payment because of the merchant's setup
	"INTERNAL_SECURITY_BLOCK_1": sdk.FailProviderConfiguration, // page not opened from the registered site
	"INTERNAL_SECURITY_BLOCK_2": sdk.FailProviderConfiguration,
	"INTERNAL_SECURITY_BLOCK_4": sdk.FailProviderConfiguration,
	"INTERNAL_SECURITY_BLOCK_5": sdk.FailProviderConfiguration,
	"INTERNAL_SECURITY_BLOCK_6": sdk.FailProviderConfiguration, "BL_077": sdk.FailProviderConfiguration,
	"MERCHANT_CONFIG_NOT_FOUND": sdk.FailProviderConfiguration, "UNSUPPORTED_BY_MERCHANT": sdk.FailProviderConfiguration,
	"INTERNAL_SECURITY_BLOCK": sdk.FailRiskRejectedByProvider,

	// cards
	"AUTHENTICATION_FAILED": sdk.FailAuthenticationFailed, "WRONG_PIN": sdk.FailAuthenticationFailed,
	"OTP_EXPIRED": sdk.FailAuthenticationFailed, "AUTH_PROCESS_FAILED": sdk.FailAuthenticationFailed,
	"MAX_AUTH_EXCEEDED": sdk.FailAuthenticationFailed, "OTP_VALIDATION_FAILURE": sdk.FailAuthenticationFailed,
	"CARD_EXPIRED": sdk.FailExpiredCard, "INVALID_CVV_EXPIRY": sdk.FailIncorrectCVC,
	"INVALID_CARD_NUMBER": sdk.FailCardDeclined, "INVALID_CARD": sdk.FailCardDeclined, "INVALID_CARD_DETAILS": sdk.FailCardDeclined,
	"INCORRECT_DETAILS": sdk.FailCardDeclined, "INVALID_CARD_NAME": sdk.FailCardDeclined, "ADDRESS_MISMATCH": sdk.FailCardDeclined,
	"TRANSACTION_DECLINED": sdk.FailCardDeclined, "AUTHORIZATION_FAILED": sdk.FailCardDeclined, "BUSINESS_RISK_RULES": sdk.FailCardDeclined,
	"CARD_BLOCKED": sdk.FailCardDeclined, "CUSTOMER_CARD_BLOCKED": sdk.FailCardDeclined, "CARD_NOT_ALLOWED": sdk.FailCardDeclined,
	"CARD_NOT_EXIST": sdk.FailCardDeclined, "CARD_NOT_ACTIVE": sdk.FailCardDeclined, "CARD_DEACTIVATED": sdk.FailCardDeclined,
	"CARD_BIN_NOT_SUPPORTED": sdk.FailCardDeclined, "INVALID_CARD_TYPE": sdk.FailCardDeclined, "MERCHANT_RESTRICTION": sdk.FailCardDeclined,
	"ONLINE_TRANSACTIONS_DISABLED": sdk.FailCardDeclined, "INTERNATIONAL_TXN_NOT_ALLOWED": sdk.FailCardDeclined,
	"RESTRICTED_USAGE": sdk.FailCardDeclined, "UNSUPPORTED_TRANSACTION": sdk.FailCardDeclined,
	"INSUFFICIENT_BALANCE": sdk.FailInsufficientFunds, "INSUFFICIENT_FUNDS": sdk.FailInsufficientFunds,
	"TRANSACTION_LIMIT_EXCEEDED": sdk.FailAmountLimitExceeded, "WITHDRAWAL_LIMIT_EXCEEDED": sdk.FailAmountLimitExceeded,

	// general codes, used when the detailed one is not listed
	"INVALID_MPIN": sdk.FailAuthenticationFailed, "MPIN_LIMIT_BREACHED": sdk.FailAuthenticationFailed, "MPIN_NOT_SET": sdk.FailAuthenticationFailed,
	"TXN_LIMIT_BREACHED": sdk.FailAmountLimitExceeded, "TXN_FREQ_LIMIT_BREACHED": sdk.FailUPIDailyLimitExceeded,
	"INVALID_VPA": sdk.FailUPIVPAInvalid, "TXN_BLOCKED": sdk.FailRiskRejectedByProvider, "TXN_NOT_COMPLETED": sdk.FailExpired,
	"BANK_TECHNICAL_ISSUE": sdk.FailProcessingError, "BANK_NOT_ABLE_TO_PROCESS": sdk.FailProcessingError,
	"TECHNICAL_ISSUE": sdk.FailProcessingError, "TECHNICAL_ISSUE_BANK": sdk.FailProcessingError, "BANK_ERROR": sdk.FailProcessingError,
	"TECHNICAL_ISSUE_NETWORK": sdk.FailProcessingError, "PROCESSOR_ERROR": sdk.FailProcessingError, "SERVER_ERROR": sdk.FailProcessingError,
	"SERVER_UNAVAILABLE": sdk.FailProcessingError, "ACQUIRER_UNAVAILABLE": sdk.FailProcessingError, "NETWORK_ERROR": sdk.FailProcessingError,
	"PG_TECHNICAL_FAILURE": sdk.FailProcessingError, "GENERIC_ERROR": sdk.FailProcessingError, "GENERIC_NPCI_ERROR": sdk.FailProcessingError,
	"TXN_FAILED": sdk.FailProcessingError, "TRANSACTION_DECLINED_PG": sdk.FailProcessingError,
}

func mapFailure(o order) *sdk.Failure {
	detailed, general := o.DetailedErrorCode, o.ErrorCode
	if n := len(o.PaymentDetails); detailed == "" && general == "" && n > 0 {
		detailed, general = o.PaymentDetails[n-1].DetailedErrorCode, o.PaymentDetails[n-1].ErrorCode
	}
	msg := safeMessage(o.ErrorContext.Description)
	if c, ok := errorMap[detailed]; ok {
		return sdk.NewFailure(c, safeCode(detailed), msg)
	}
	raw := safeCode(detailed)
	if raw == "" {
		raw = safeCode(general)
	}
	if c, ok := errorMap[general]; ok {
		return sdk.NewFailure(c, raw, msg)
	}
	return sdk.NewFailure(sdk.FailUnknown, raw, msg)
}

// ---- entity → observation ----

func paymentObservation(o order, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	st, ok := orderStateMap.Lookup(o.State)
	if !ok {
		st = sdk.AttemptUnknown
	}
	obs := sdk.PaymentObservation{State: st, ProviderOrderID: o.OrderID, ProviderStatusRaw: safeCode(o.State), Source: src, ObservedAt: now}
	// The customer may try several times on one order: the payment is the completed try, or
	// else the one still running.
	var cur *payment
	for i := range o.PaymentDetails {
		p := &o.PaymentDetails[i]
		switch {
		case p.State == "COMPLETED" && cur != nil && cur.State == "COMPLETED":
			obs.DuplicateProviderPayments = append(obs.DuplicateProviderPayments, p.TransactionID)
		case p.State == "COMPLETED", p.State == "PENDING" && (cur == nil || cur.State != "COMPLETED"):
			cur = p
		}
	}
	if cur != nil {
		obs.ProviderPaymentID = cur.TransactionID
	}
	switch st {
	case sdk.AttemptProcessing:
		if cur == nil && !isDebit(o) {
			obs.State = sdk.AttemptRequiresAction // on the page, nothing under way
		}
	case sdk.AttemptSucceeded:
		if o.Amount <= 0 {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("phonepe: completed order without amount"))
		}
		// The order amount: a fee the customer paid on top is not the merchant's and refunds
		// are bounded by the order.
		obs.AmountAuthorized, obs.AmountCaptured = int64(o.Amount), int64(o.Amount)
		if cur != nil {
			for _, s := range cur.parts() {
				setOnce(&obs.UTR, s.Rail.UTR)
				setOnce(&obs.ARN, s.Instrument.ARN)
				setOnce(&obs.RRN, s.Rail.UTR)
				setOnce(&obs.RRN, s.Instrument.BRN)
			}
			obs.MethodDetails = methodDetails(*cur)
		}
	case sdk.AttemptFailed:
		obs.Failure = mapFailure(o)
	}
	return obs, nil
}

func setOnce(dst *string, v string) {
	if *dst == "" {
		*dst = v
	}
}

var cardNetworks = map[string]string{"VISA": "visa", "MASTER_CARD": "mastercard", "RUPAY": "rupay", "AMEX": "amex", "DINERS_CLUB": "diners"}

var last4Re = regexp.MustCompile(`[Xx*]([0-9]{4})$`)

func methodDetails(p payment) sdk.MethodDetails {
	var md sdk.MethodDetails
	for _, s := range p.parts() {
		if s.Rail.VPA != "" && md.PayerVPAMasked == "" {
			md.PayerVPAMasked = sdk.MaskVPA(s.Rail.VPA)
		}
		in := s.Instrument
		switch in.Type {
		case "CREDIT_CARD", "DEBIT_CARD":
			md.CardType = strings.ToLower(strings.TrimSuffix(in.Type, "_CARD"))
			md.CardNetwork = cardNetworks[in.CardNetwork]
			md.CardBrand = md.CardNetwork
			md.PayerBank = in.BankID
			if m := last4Re.FindStringSubmatch(in.MaskedCardNumber); m != nil {
				md.CardLast4 = m[1]
			}
		case "NET_BANKING":
			md.BankCode = in.BankID
		case "WALLET":
			md.Wallet = "phonepe"
		}
	}
	return md
}

func refundObservation(r refund, src sdk.ObservationSource, now time.Time) sdk.RefundObservation {
	st, ok := refundStateMap.Lookup(r.State)
	if !ok {
		st = sdk.RefundUnknown
	}
	obs := sdk.RefundObservation{State: st, ProviderRefundID: r.RefundID, ProviderStatusRaw: safeCode(r.State),
		Amount: sdk.Money{Amount: int64(r.Amount), Currency: "INR"}, ObservedAt: now, Source: src}
	parts := r.Splits
	for _, p := range r.PaymentDetails {
		parts = append(parts, p.parts()...)
	}
	for _, s := range parts {
		setOnce(&obs.UTR, s.Rail.UTR)
		setOnce(&obs.ARN, s.Instrument.ARN)
	}
	if st == sdk.RefundFailed {
		code := safeCode(r.DetailedErrorCode)
		setOnce(&code, safeCode(r.ErrorCode))
		obs.Failure = sdk.NewFailure(sdk.FailProcessingError, code, "refund failed at provider")
	}
	return obs
}
