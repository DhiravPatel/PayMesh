package phonepe

import (
	"encoding/json"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---- provider entities (only the fields the adapter reads) [Unverified shapes] ----

// txnData is the `data` object of the status response and of decoded callbacks.
type txnData struct {
	MerchantID            string     `json:"merchantId"`
	MerchantTransactionID string     `json:"merchantTransactionId"`
	TransactionID         string     `json:"transactionId"`
	Amount                int64      `json:"amount"`
	State                 string     `json:"state"`
	ResponseCode          string     `json:"responseCode"`
	PaymentInstrument     instrument `json:"paymentInstrument"`
}

type instrument struct {
	Type              string `json:"type"`
	UTR               string `json:"utr"`
	CardType          string `json:"cardType"`
	PGTransactionID   string `json:"pgTransactionId"`
	BankTransactionID string `json:"bankTransactionId"`
	BankID            string `json:"bankId"`
	ARN               string `json:"arn"`
}

// payData is the `data` object of the /pg/v1/pay response.
type payData struct {
	MerchantID            string `json:"merchantId"`
	MerchantTransactionID string `json:"merchantTransactionId"`
	InstrumentResponse    struct {
		Type         string `json:"type"`
		RedirectInfo struct {
			URL    string `json:"url"`
			Method string `json:"method"`
		} `json:"redirectInfo"`
		IntentURL string `json:"intentUrl"`
		QRData    string `json:"qrData"`
	} `json:"instrumentResponse"`
}

// ---- status mapping tables (data, 05 §5.8) [Unverified vocabulary] ----

// paymentCodeMap maps the envelope `code` of a status response or callback. It is total over
// documentedPaymentCodes minus TRANSACTION_NOT_FOUND (a NotFound observation) and the
// businessErrors (API rejections, not states).
var paymentCodeMap = sdk.StatusMap[sdk.AttemptState]{
	"PAYMENT_INITIATED": sdk.AttemptRequiresAction,
	"PAYMENT_PENDING":   sdk.AttemptProcessing,
	"PAYMENT_SUCCESS":   sdk.AttemptSucceeded,
	"PAYMENT_ERROR":     sdk.AttemptFailed,
	"PAYMENT_DECLINED":  sdk.AttemptFailed,
	"TIMED_OUT":         sdk.AttemptFailed,
}

// paymentStateMap is the fallback on data.state when the code is not in paymentCodeMap.
var paymentStateMap = sdk.StatusMap[sdk.AttemptState]{
	"COMPLETED": sdk.AttemptSucceeded,
	"FAILED":    sdk.AttemptFailed,
	"PENDING":   sdk.AttemptProcessing,
}

// refundCodeMap maps the envelope code for refund transactions (refund status uses the same
// status API with the refund's merchantTransactionId).
var refundCodeMap = sdk.StatusMap[sdk.RefundState]{
	"PAYMENT_INITIATED": sdk.RefundProcessing,
	"PAYMENT_PENDING":   sdk.RefundProcessing,
	"PAYMENT_SUCCESS":   sdk.RefundSucceeded,
	"PAYMENT_ERROR":     sdk.RefundFailed,
	"PAYMENT_DECLINED":  sdk.RefundFailed,
	"TIMED_OUT":         sdk.RefundFailed,
}

var refundStateMap = sdk.StatusMap[sdk.RefundState]{
	"COMPLETED": sdk.RefundSucceeded,
	"FAILED":    sdk.RefundFailed,
	"PENDING":   sdk.RefundProcessing,
}

// documentedPaymentCodes are the envelope codes PayMesh knows of for PG v1 [Unverified; the
// v1 reference was not reachable during the 2026-12-04 review].
var documentedPaymentCodes = []string{
	"PAYMENT_INITIATED", "PAYMENT_PENDING", "PAYMENT_SUCCESS", "PAYMENT_ERROR", "PAYMENT_DECLINED",
	"TIMED_OUT", "TRANSACTION_NOT_FOUND", "BAD_REQUEST", "AUTHORIZATION_FAILED", "INTERNAL_SERVER_ERROR",
}

// documentedStates are the data.state values [Unverified].
var documentedStates = []string{"COMPLETED", "FAILED", "PENDING"}

// ---- error mapping (REQ-ERR-001) ----

// errorMap maps data.responseCode (NPCI-style UPI response codes as relayed by PhonePe) to
// normalized failures [Unverified: both PhonePe's relay of these codes and the NPCI meanings
// must be confirmed]. Unmapped → unknown (REQ-ERR-002).
var errorMap = sdk.ErrorMap{
	"ZA":  sdk.FailUPICustomerDeclined,   // transaction declined by customer
	"ZM":  sdk.FailUPICustomerDeclined,   // invalid MPIN
	"Z6":  sdk.FailUPICustomerDeclined,   // number of PIN tries exceeded
	"Z9":  sdk.FailInsufficientFunds,     // insufficient funds in customer account
	"Z8":  sdk.FailUPIDailyLimitExceeded, // per-transaction limit exceeded
	"Z7":  sdk.FailUPIDailyLimitExceeded, // transaction frequency limit exceeded
	"U69": sdk.FailUPITimeoutCustomer,    // collect request expired
	"ZH":  sdk.FailUPIVPAInvalid,         // invalid virtual address
	"XH":  sdk.FailUPIVPAInvalid,         // remitter account does not exist
	"U16": sdk.FailRiskRejectedByProvider,
	"U30": sdk.FailProcessingError, // debit failed
	"XY":  sdk.FailUPIBankUnavailable,
}

// documentedResponseCodes is the set the totality test checks against errorMap.
var documentedResponseCodes = []string{"ZA", "ZM", "Z6", "Z9", "Z8", "Z7", "U69", "ZH", "XH", "U16", "U30", "XY"}

// codeFailureMap is used when data.responseCode is absent: it maps the envelope code, with
// "UPI:" overrides for UPI instruments.
var codeFailureMap = sdk.ErrorMap{
	"PAYMENT_ERROR":        sdk.FailProcessingError,
	"PAYMENT_DECLINED":     sdk.FailCardDeclined,
	"TIMED_OUT":            sdk.FailExpired,
	"UPI:PAYMENT_DECLINED": sdk.FailUPICustomerDeclined,
	"UPI:TIMED_OUT":        sdk.FailUPITimeoutCustomer,
}

// mapFailure derives a normalized failure for a failed transaction. A mapped responseCode
// wins; an explicit TIMED_OUT keeps its timeout meaning; an unmapped responseCode is unknown.
func mapFailure(code, message string, d txnData) *sdk.Failure {
	msg := safeMessage(message)
	if d.ResponseCode != "" {
		if c, ok := errorMap[d.ResponseCode]; ok {
			return sdk.NewFailure(c, d.ResponseCode, msg)
		}
		if code != "TIMED_OUT" {
			f, _ := errorMap.Map(d.ResponseCode, msg)
			return f
		}
	}
	if strings.EqualFold(d.PaymentInstrument.Type, "UPI") {
		if c, ok := codeFailureMap["UPI:"+code]; ok {
			return sdk.NewFailure(c, code, msg)
		}
	}
	f, _ := codeFailureMap.Map(code, msg)
	return f
}

// ---- envelope → observation ----

func decodeData(raw json.RawMessage) (txnData, error) {
	var d txnData
	if len(raw) == 0 || string(raw) == "null" {
		return d, nil
	}
	err := json.Unmarshal(raw, &d)
	return d, err
}

// paymentObservation maps a status response or decoded callback for a payment.
func paymentObservation(env apiResponse, d txnData, src sdk.ObservationSource, now time.Time) sdk.PaymentObservation {
	if env.Code == codeNotFound {
		return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, ProviderStatusRaw: env.Code, Source: src, ObservedAt: now}
	}
	st, ok := paymentCodeMap.Lookup(env.Code)
	if !ok {
		if st, ok = paymentStateMap.Lookup(d.State); !ok {
			st = sdk.AttemptUnknown
		}
	}
	obs := sdk.PaymentObservation{
		State:             st,
		ProviderPaymentID: d.TransactionID,
		ProviderStatusRaw: strings.TrimSuffix(env.Code+"/"+d.State, "/"),
		Source:            src,
		ObservedAt:        now,
		UTR:               d.PaymentInstrument.UTR,
		RRN:               d.PaymentInstrument.UTR,
		MethodDetails:     methodDetails(d.PaymentInstrument),
	}
	switch st {
	case sdk.AttemptSucceeded:
		obs.AmountAuthorized, obs.AmountCaptured = d.Amount, d.Amount
	case sdk.AttemptFailed:
		obs.Failure = mapFailure(env.Code, env.Message, d)
	}
	return obs
}

func methodDetails(in instrument) sdk.MethodDetails {
	md := sdk.MethodDetails{}
	switch strings.ToUpper(in.Type) {
	case "CARD":
		md.CardType = strings.ToLower(in.CardType)
	case "NETBANKING":
		md.BankCode = in.BankID
	}
	return md
}

func refundObservation(env apiResponse, d txnData, src sdk.ObservationSource, now time.Time) sdk.RefundObservation {
	if env.Code == codeNotFound {
		return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, ProviderStatusRaw: env.Code, Source: src, ObservedAt: now}
	}
	st, ok := refundCodeMap.Lookup(env.Code)
	if !ok {
		if st, ok = refundStateMap.Lookup(d.State); !ok {
			st = sdk.RefundUnknown
		}
	}
	obs := sdk.RefundObservation{
		State:             st,
		ProviderRefundID:  d.TransactionID,
		ProviderStatusRaw: strings.TrimSuffix(env.Code+"/"+d.State, "/"),
		Amount:            sdk.Money{Amount: d.Amount, Currency: "INR"},
		UTR:               d.PaymentInstrument.UTR,
		ARN:               d.PaymentInstrument.ARN,
		ObservedAt:        now,
		Source:            src,
	}
	if st == sdk.RefundFailed {
		code := env.Code
		if d.ResponseCode != "" {
			code = d.ResponseCode
		}
		obs.Failure = sdk.NewFailure(sdk.FailProcessingError, code, safeMessage(env.Message))
	}
	return obs
}
