package adyen

import (
	"slices"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Mapping tables are data (05 §5.8); tests assert totality over the documented vocabularies.

// resultCodes maps every documented Checkout resultCode (spec 11.8 plus codes listed on
// https://docs.adyen.com/online-payments/build-your-integration/payment-result-codes)
// (the list is Adyen's, the mapping PayMesh's). Authorised maps to authorized and is
// refined to succeeded when capture is automatic (see authorisedState).
var resultCodes = sdk.StatusMap[sdk.AttemptState]{
	"Authorised":                sdk.AttemptAuthorized,
	"Refused":                   sdk.AttemptFailed,
	"Pending":                   sdk.AttemptProcessing,
	"Received":                  sdk.AttemptProcessing,
	"RedirectShopper":           sdk.AttemptRequiresAction,
	"IdentifyShopper":           sdk.AttemptRequiresAction,
	"ChallengeShopper":          sdk.AttemptRequiresAction,
	"PresentToShopper":          sdk.AttemptRequiresAction,
	"Error":                     sdk.AttemptFailed,
	"Cancelled":                 sdk.AttemptCancelled,
	"PartiallyAuthorised":       sdk.AttemptAuthorized, // only with partial payments, which PayMesh never requests
	"AuthenticationFinished":    sdk.AttemptProcessing,
	"AuthenticationNotRequired": sdk.AttemptProcessing,
}

// modificationStatuses maps the status of /captures, /cancels and /refunds responses.
// Modifications are asynchronous; "received" is the only documented value.
var modificationStatuses = sdk.StatusMap[sdk.AttemptState]{
	"received": sdk.AttemptProcessing,
}

// refusalReasonCodes maps Adyen refusalReasonCode values
// (https://docs.adyen.com/development-resources/refusal-reasons, 2026-12-08).
var refusalReasonCodes = sdk.ErrorMap{
	"2":  sdk.FailCardDeclined,           // Refused
	"3":  sdk.FailCardDeclined,           // Referral
	"4":  sdk.FailProcessingError,        // Acquirer Error
	"5":  sdk.FailCardDeclined,           // Blocked Card
	"6":  sdk.FailExpiredCard,            // Expired Card
	"7":  sdk.FailAmountLimitExceeded,    // Invalid Amount
	"8":  sdk.FailCardDeclined,           // Invalid Card Number
	"9":  sdk.FailProcessingError,        // Issuer Unavailable
	"10": sdk.FailCardDeclined,           // Not supported
	"11": sdk.FailAuthenticationFailed,   // 3D Not Authenticated
	"12": sdk.FailInsufficientFunds,      // Not enough balance
	"14": sdk.FailRiskRejectedByProvider, // Acquirer Fraud
	"15": sdk.FailCancelled,              // Cancelled
	"16": sdk.FailCancelled,              // Shopper Cancelled
	"17": sdk.FailCardDeclined,           // Invalid Pin
	"18": sdk.FailCardDeclined,           // Pin tries exceeded
	"19": sdk.FailCardDeclined,           // Pin validation not possible
	"20": sdk.FailRiskRejectedByProvider, // FRAUD
	"21": sdk.FailProcessingError,        // Not Submitted
	"22": sdk.FailRiskRejectedByProvider, // FRAUD-CANCELLED
	"23": sdk.FailCardDeclined,           // Transaction Not Permitted
	"24": sdk.FailIncorrectCVC,           // CVC Declined
	"25": sdk.FailCardDeclined,           // Restricted Card
	"26": sdk.FailCardDeclined,           // Revocation Of Auth
	"27": sdk.FailDoNotHonor,             // Declined Non Generic
	"28": sdk.FailAmountLimitExceeded,    // Withdrawal amount exceeded
	"29": sdk.FailAmountLimitExceeded,    // Withdrawal count exceeded
	"31": sdk.FailRiskRejectedByProvider, // Issuer Suspected Fraud
	"32": sdk.FailCardDeclined,           // AVS Declined
	"33": sdk.FailAuthenticationRequired, // Card requires online pin
	"34": sdk.FailCardDeclined,           // No checking account available on Card
	"35": sdk.FailCardDeclined,           // No savings account available on Card
	"36": sdk.FailAuthenticationRequired, // Mobile pin required
	"37": sdk.FailCardDeclined,           // Contactless fallback
	"38": sdk.FailAuthenticationRequired, // Authentication required
	"39": sdk.FailAuthenticationFailed,   // RReq not received from DS
	"40": sdk.FailCardDeclined,           // Current AID is in Penalty Box
	"41": sdk.FailAuthenticationRequired, // CVM Required Restart Payment
	"42": sdk.FailAuthenticationFailed,   // 3DS Authentication Error
	"46": sdk.FailCardDeclined,           // Blocked by Adyen to prevent excessive retry fees
	"50": sdk.FailCardDeclined,           // Token Revoked
}

// refusalReasons maps the textual reason carried by AUTHORISATION webhooks (same catalogue,
// text form).
var refusalReasons = sdk.ErrorMap{
	"Refused":                               sdk.FailCardDeclined,
	"Referral":                              sdk.FailCardDeclined,
	"Acquirer Error":                        sdk.FailProcessingError,
	"Blocked Card":                          sdk.FailCardDeclined,
	"Expired Card":                          sdk.FailExpiredCard,
	"Invalid Amount":                        sdk.FailAmountLimitExceeded,
	"Invalid Card Number":                   sdk.FailCardDeclined,
	"Issuer Unavailable":                    sdk.FailProcessingError,
	"Not supported":                         sdk.FailCardDeclined,
	"3D Not Authenticated":                  sdk.FailAuthenticationFailed,
	"Not enough balance":                    sdk.FailInsufficientFunds,
	"Acquirer Fraud":                        sdk.FailRiskRejectedByProvider,
	"Cancelled":                             sdk.FailCancelled,
	"Shopper Cancelled":                     sdk.FailCancelled,
	"FRAUD":                                 sdk.FailRiskRejectedByProvider,
	"FRAUD-CANCELLED":                       sdk.FailRiskRejectedByProvider,
	"Transaction Not Permitted":             sdk.FailCardDeclined,
	"CVC Declined":                          sdk.FailIncorrectCVC,
	"Restricted Card":                       sdk.FailCardDeclined,
	"Declined Non Generic":                  sdk.FailDoNotHonor,
	"Withdrawal amount exceeded":            sdk.FailAmountLimitExceeded,
	"Withdrawal count exceeded":             sdk.FailAmountLimitExceeded,
	"Issuer Suspected Fraud":                sdk.FailRiskRejectedByProvider,
	"AVS Declined":                          sdk.FailCardDeclined,
	"Authentication required":               sdk.FailAuthenticationRequired,
	"3DS Authentication Error":              sdk.FailAuthenticationFailed,
	"Transaction marked as fraud":           sdk.FailRiskRejectedByProvider,
	"Invalid Pin":                           sdk.FailCardDeclined,
	"Pin tries exceeded":                    sdk.FailCardDeclined,
	"Pin validation not possible":           sdk.FailCardDeclined,
	"Not Submitted":                         sdk.FailProcessingError,
	"Revocation Of Auth":                    sdk.FailCardDeclined,
	"Card requires online pin":              sdk.FailAuthenticationRequired,
	"No checking account available on Card": sdk.FailCardDeclined,
	"No savings account available on Card":  sdk.FailCardDeclined,
	"Mobile pin required":                   sdk.FailAuthenticationRequired,
	"Contactless fallback":                  sdk.FailCardDeclined,
	"RReq not received from DS":             sdk.FailAuthenticationFailed,
	"Current AID is in Penalty Box":         sdk.FailCardDeclined,
	"CVM Required Restart Payment":          sdk.FailAuthenticationRequired,
	"Transaction blocked by Adyen to prevent excessive retry fees": sdk.FailCardDeclined,
	"Token Revoked": sdk.FailCardDeclined,
}

// apmSpec describes an international APM: the Adyen paymentMethod type, how it is started,
// its country and currencies (https://docs.adyen.com/payment-methods/<method>, 2026-12-08).
// A redirect payment is authorised without a /payments/details call, which only reads the
// result (Checkout API v67 release note); the AUTHORISATION webhook brings it.
type apmSpec struct {
	adyenType  string
	redirect   bool // true: POST /payments → redirect action; false: /sessions → Drop-in
	direct     bool // captured at once: no separate capture, whatever the account setting
	country    string
	currencies []string
}

var apmTable = map[string]apmSpec{
	"ideal":      {"ideal", true, true, "NL", []string{"EUR"}},
	"eps":        {"eps", true, true, "AT", []string{"EUR"}},
	"alipay":     {"alipay", true, true, "CN", nil},
	"bancontact": {"bcmc", false, true, "BE", []string{"EUR"}},
	"sepa_debit": {"sepadirectdebit", false, false, "", []string{"EUR"}},
	"blik":       {"blik", false, true, "PL", []string{"PLN"}},
}

var apmOrder = []string{"ideal", "eps", "alipay", "bancontact", "sepa_debit", "blik"}

// walletTypes maps PayMesh wallet providers to Adyen paymentMethod types (Drop-in).
var walletTypes = map[string]string{"apple_pay": "applepay", "google_pay": "googlepay"}

// Webhooks.
const ackBody = "[accepted]"

type eventKind int

const (
	evAuthorisation eventKind = iota + 1
	evCapture
	evCaptureFailed
	evCancellation
	evCancelOrRefund
	evOfferClosed
	evExpire
	evPending
	evRefund
	evRefundFailed
	evRefundReversed
	evDispute
	evReport
)

// eventCodes lists every handled standard-webhook eventCode; others are Ignored
// (https://docs.adyen.com/development-resources/webhooks/webhook-types, 2026-12-08).
var eventCodes = map[string]eventKind{
	"AUTHORISATION":                     evAuthorisation,
	"CAPTURE":                           evCapture,
	"CAPTURE_FAILED":                    evCaptureFailed,
	"CANCELLATION":                      evCancellation,
	"TECHNICAL_CANCEL":                  evCancellation,
	"CANCEL_OR_REFUND":                  evCancelOrRefund,
	"OFFER_CLOSED":                      evOfferClosed,
	"EXPIRE":                            evExpire,
	"PENDING":                           evPending,
	"REFUND":                            evRefund,
	"REFUND_FAILED":                     evRefundFailed,
	"REFUNDED_REVERSED":                 evRefundReversed,
	"NOTIFICATION_OF_CHARGEBACK":        evDispute,
	"CHARGEBACK":                        evDispute,
	"CHARGEBACK_REVERSED":               evDispute,
	"SECOND_CHARGEBACK":                 evDispute,
	"PREARBITRATION_WON":                evDispute,
	"PREARBITRATION_LOST":               evDispute,
	"REQUEST_FOR_INFORMATION":           evDispute,
	"NOTIFICATION_OF_FRAUD":             evDispute,
	"INFORMATION_SUPPLIED":              evDispute,
	"DISPUTE_DEFENSE_PERIOD_ENDED":      evDispute,
	"DISPUTE_OPENED_WITH_CHARGEBACK":    evDispute,
	"PREARBITRATION_OPEN":               evDispute,
	"PREARBITRATION_ACCEPTED":           evDispute,
	"PREARBITRATION_DECLINED":           evDispute,
	"PREARBITRATION_ISSUER_WITHDRAWN":   evDispute,
	"SCHEME_ARBITRATION":                evDispute,
	"SCHEME_ARBITRATION_WON":            evDispute,
	"SCHEME_ARBITRATION_LOST":           evDispute,
	"ISSUER_RESPONSE_TIMEFRAME_EXPIRED": evDispute,
	"REPORT_AVAILABLE":                  evReport,
}

// disputeEvents maps dispute eventCodes to normalized dispute statuses
// (https://docs.adyen.com/risk-management/disputes-api/dispute-notifications, 2026-12-08). Won
// and lost are final in PayMesh, so an event that can still change is under review:
// CHARGEBACK_REVERSED returns the money while the bank reviews the defense, and a
// SECOND_CHARGEBACK can take it again.
var disputeEvents = sdk.StatusMap[sdk.DisputeStatus]{
	"NOTIFICATION_OF_CHARGEBACK":        sdk.DisputeNeedsResponse,
	"CHARGEBACK":                        sdk.DisputeNeedsResponse,
	"CHARGEBACK_REVERSED":               sdk.DisputeUnderReview,
	"SECOND_CHARGEBACK":                 sdk.DisputeLost,
	"PREARBITRATION_WON":                sdk.DisputeWon,
	"PREARBITRATION_LOST":               sdk.DisputeLost,
	"REQUEST_FOR_INFORMATION":           sdk.DisputeWarningNeedsResponse,
	"NOTIFICATION_OF_FRAUD":             sdk.DisputeWarningClosed,
	"INFORMATION_SUPPLIED":              sdk.DisputeUnderReview,
	"DISPUTE_DEFENSE_PERIOD_ENDED":      sdk.DisputeLost, // not defended in time, or accepted
	"DISPUTE_OPENED_WITH_CHARGEBACK":    sdk.DisputeNeedsResponse,
	"PREARBITRATION_OPEN":               sdk.DisputeNeedsResponse,
	"PREARBITRATION_ACCEPTED":           sdk.DisputeUnderReview,
	"PREARBITRATION_DECLINED":           sdk.DisputeUnderReview,
	"PREARBITRATION_ISSUER_WITHDRAWN":   sdk.DisputeUnderReview, // pending or won
	"SCHEME_ARBITRATION":                sdk.DisputeUnderReview,
	"SCHEME_ARBITRATION_WON":            sdk.DisputeWon,
	"SCHEME_ARBITRATION_LOST":           sdk.DisputeLost,
	"ISSUER_RESPONSE_TIMEFRAME_EXPIRED": sdk.DisputeWon,
}

func subscribedEvents() []string {
	out := make([]string, 0, len(eventCodes))
	for k := range eventCodes {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
