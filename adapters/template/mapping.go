package template

import (
	"fmt"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---- provider entities ----
//
// TEMPLATE: the provider's response shapes. Decode amounts as strings (or json.Number), never
// as float64, and convert them with sdk.ParseDecimal / sdk.FormatDecimal.

// providerPayment is the payment object returned by create, get and payment webhooks:
//
//	{"id": "pay_123", "reference": "att_...", "status": "paid", "amount": "2500.00",
//	 "currency": "INR", "method": "upi", "rrn": "...", "updated_at": "2026-12-04T10:00:00Z",
//	 "next_action": {"type": "upi_intent", "url": "upi://pay?..."},
//	 "error": {"code": "INSUFFICIENT_FUNDS", "message": "..."}}
type providerPayment struct {
	ID         string          `json:"id"`
	Reference  string          `json:"reference"`
	Status     string          `json:"status"`
	Amount     string          `json:"amount"`
	Currency   string          `json:"currency"`
	Method     string          `json:"method"`
	RRN        string          `json:"rrn"`
	UpdatedAt  string          `json:"updated_at"`
	NextAction *providerAction `json:"next_action"`
	Error      *providerError  `json:"error"`
}

type providerAction struct {
	Type string `json:"type"` // upi_intent | redirect
	URL  string `json:"url"`
}

type providerError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// providerRefund is the refund object returned by create, get and refund webhooks.
type providerRefund struct {
	ID        string         `json:"id"`
	Reference string         `json:"reference"`
	PaymentID string         `json:"payment_id"`
	Status    string         `json:"status"`
	Amount    string         `json:"amount"`
	Currency  string         `json:"currency"`
	ARN       string         `json:"arn"`
	UpdatedAt string         `json:"updated_at"`
	Error     *providerError `json:"error"`
}

// ---- status mapping tables (data, not if-chains: 05 §5.8 step 4) ----

// documentedPaymentStatuses is every payment status the provider documents. TestStatusMapTotal
// fails if paymentStatusMap misses one of them, or maps anything else.
// TEMPLATE: copy the full list from the provider docs and cite the page in RESEARCH.md.
var documentedPaymentStatuses = []string{"created", "pending", "paid", "failed", "cancelled", "expired"}

// paymentStatusMap maps each documented provider status to exactly one normalized state
// (CNF-STS). Undocumented values map to unknown: the core then keeps asking, it never guesses.
var paymentStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"created":   sdk.AttemptRequiresAction, // waiting for the customer (next_action)
	"pending":   sdk.AttemptProcessing,     // customer acted; outcome not final
	"paid":      sdk.AttemptSucceeded,
	"failed":    sdk.AttemptFailed,
	"cancelled": sdk.AttemptCancelled,
	"expired":   sdk.AttemptExpired,
}

// stateFailure is the failure attached to terminal states whose meaning is fixed by the state
// itself. AttemptFailed uses errorMap on the provider's error code instead.
var stateFailure = map[sdk.AttemptState]sdk.FailureCode{
	sdk.AttemptCancelled: sdk.FailCancelled,
	sdk.AttemptExpired:   sdk.FailExpired,
}

// documentedRefundStatuses is every refund status the provider documents.
// TEMPLATE: the provider's refund statuses.
var documentedRefundStatuses = []string{"pending", "processed", "failed"}

// refundStatusMap maps each documented refund status to one normalized refund state.
var refundStatusMap = sdk.StatusMap[sdk.RefundState]{
	"pending":   sdk.RefundProcessing,
	"processed": sdk.RefundSucceeded,
	"failed":    sdk.RefundFailed,
}

// ---- error mapping (REQ-ERR-001/002) ----

// documentedErrorCodes is every payment failure code the provider documents. Each must map to a
// known normalized code other than unknown, and each needs a fixture (CNF-ERR-01).
// TEMPLATE: the provider's decline/error codes.
var documentedErrorCodes = []string{
	"INSUFFICIENT_FUNDS", "CARD_DECLINED", "AUTHENTICATION_FAILED",
	"UPI_DECLINED_BY_CUSTOMER", "UPI_TIMEOUT", "RISK_REJECTED",
}

// errorMap maps provider failure codes to normalized failure codes. Unmapped codes become
// `unknown`, which is never failover-eligible (REQ-ERR-002). Map a code only when the docs say
// what it means; a wrong mapping can make an unsafe failover look safe.
var errorMap = sdk.ErrorMap{
	"INSUFFICIENT_FUNDS":       sdk.FailInsufficientFunds,
	"CARD_DECLINED":            sdk.FailCardDeclined,
	"AUTHENTICATION_FAILED":    sdk.FailAuthenticationFailed,
	"UPI_DECLINED_BY_CUSTOMER": sdk.FailUPICustomerDeclined,
	"UPI_TIMEOUT":              sdk.FailUPITimeoutCustomer,
	"RISK_REJECTED":            sdk.FailRiskRejectedByProvider,
}

// ---- money ----

// formatAmount renders minor units in the provider's decimal format ("2500.00" for INR 250000)
// using the shipped ISO 4217 exponents. Integer arithmetic only (REQ-MNY-001, CNF-MNY).
// TEMPLATE: if the provider takes integer minor units instead, send m.Amount unchanged.
func formatAmount(m sdk.Money) (string, error) {
	return sdk.FormatDecimal(m.Amount, m.Currency)
}

// parseAmount is the inverse of formatAmount.
func parseAmount(s, currency string) (int64, error) {
	return sdk.ParseDecimal(s, currency)
}

// ---- observations ----

func observedAt(s string, now time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return now
}

// paymentObservation maps a provider payment to a normalized observation. A decline is a
// failed observation, never an error; only a response that cannot be trusted is an error.
func paymentObservation(p providerPayment, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	state, ok := paymentStatusMap.Lookup(p.Status)
	if !ok {
		state = sdk.AttemptUnknown
	}
	obs := sdk.PaymentObservation{
		State:             state,
		ProviderPaymentID: p.ID,
		ProviderStatusRaw: p.Status,
		RRN:               p.RRN,
		Source:            src,
		ObservedAt:        observedAt(p.UpdatedAt, now),
	}
	if p.Method == string(sdk.MethodUPI) {
		obs.UTR = p.RRN
	}
	switch state {
	case sdk.AttemptSucceeded:
		amt, err := parseAmount(p.Amount, p.Currency)
		if err != nil {
			return sdk.PaymentObservation{}, fmt.Errorf("%s: paid payment amount: %w", Code, err)
		}
		obs.AmountAuthorized, obs.AmountCaptured = amt, amt
	case sdk.AttemptFailed:
		obs.Failure = mapFailure(p.Error)
	case sdk.AttemptRequiresAction:
		na, err := nextAction(p.NextAction)
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
		obs.NextAction = na
	default:
		if code, ok := stateFailure[state]; ok {
			obs.Failure = sdk.NewFailure(code, p.Status, "")
		}
	}
	return obs, nil
}

// mapFailure maps the provider error of a failed payment through errorMap.
func mapFailure(e *providerError) *sdk.Failure {
	if e == nil {
		return sdk.NewFailure(sdk.FailUnknown, "", "")
	}
	f, _ := errorMap.Map(e.Code, safeMessage(e.Message))
	return f
}

// nextAction maps the provider's next action. It must never carry secrets (REQ-NA-001).
// TEMPLATE: the provider's next-action shapes (QR payloads, SDK hand-off, form POST, ...).
func nextAction(a *providerAction) (*sdk.NextAction, error) {
	if a == nil || a.URL == "" {
		return nil, sdk.ProtocolError(200, fmt.Errorf("%s: payment requires action but has no next_action", Code))
	}
	switch a.Type {
	case "upi_intent":
		if !strings.HasPrefix(a.URL, "upi://") {
			return nil, sdk.ProtocolError(200, fmt.Errorf("%s: upi_intent URL is not upi://", Code))
		}
		return &sdk.NextAction{Type: sdk.NextActionUPIIntent, UPIIntent: &sdk.UPIIntentAction{IntentURL: a.URL}}, nil
	case "redirect":
		if !strings.HasPrefix(a.URL, "https://") {
			return nil, sdk.ProtocolError(200, fmt.Errorf("%s: redirect URL is not https", Code))
		}
		return &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: a.URL, Method: "GET"}}, nil
	}
	return nil, sdk.ProtocolError(200, fmt.Errorf("%s: unknown next_action type %q", Code, a.Type))
}

// refundObservation maps a provider refund to a normalized observation.
func refundObservation(r providerRefund, src sdk.ObservationSource, now time.Time) sdk.RefundObservation {
	st, ok := refundStatusMap.Lookup(r.Status)
	if !ok {
		st = sdk.RefundUnknown
	}
	obs := sdk.RefundObservation{
		State:             st,
		ProviderRefundID:  r.ID,
		ProviderStatusRaw: r.Status,
		ARN:               r.ARN,
		Source:            src,
		ObservedAt:        observedAt(r.UpdatedAt, now),
	}
	if amt, err := parseAmount(r.Amount, r.Currency); err == nil {
		obs.Amount = sdk.Money{Amount: amt, Currency: r.Currency}
	}
	if st == sdk.RefundFailed {
		code, msg := "refund_failed", ""
		if r.Error != nil {
			code, msg = r.Error.Code, safeMessage(r.Error.Message)
		}
		obs.Failure = sdk.NewFailure(sdk.FailProcessingError, code, msg)
	}
	return obs
}
