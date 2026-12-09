package stripe

import (
	"slices"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Mapping tables are data (05 §5.8). Tests assert totality over the documented vocabularies.

// paymentIntentStatuses maps every documented PaymentIntent status (spec 11.6).
// requires_payment_method with a last_payment_error is a failed attempt; that
// refinement is applied in mapPaymentIntent.
var paymentIntentStatuses = sdk.StatusMap[sdk.AttemptState]{
	"requires_payment_method": sdk.AttemptRequiresAction,
	"requires_confirmation":   sdk.AttemptRequiresAction,
	"requires_action":         sdk.AttemptRequiresAction,
	"processing":              sdk.AttemptProcessing,
	"requires_capture":        sdk.AttemptAuthorized,
	"canceled":                sdk.AttemptCancelled,
	"succeeded":               sdk.AttemptSucceeded,
}

// checkoutSessionStatuses maps Checkout Session status (hosted flow) when no PaymentIntent is
// attached yet.
var checkoutSessionStatuses = sdk.StatusMap[sdk.AttemptState]{
	"open":     sdk.AttemptRequiresAction,
	"complete": sdk.AttemptProcessing, // refined by payment_status below
	"expired":  sdk.AttemptExpired,
}

// checkoutPaymentStatuses refines a complete session.
var checkoutPaymentStatuses = sdk.StatusMap[sdk.AttemptState]{
	"paid":                sdk.AttemptSucceeded,
	"no_payment_required": sdk.AttemptSucceeded,
	"unpaid":              sdk.AttemptProcessing, // async methods or manual capture: wait for payment_intent.* events
}

// refundStatuses maps every documented Refund status. Stripe "canceled" maps to
// failed because RefundCancelled is a core-only state.
var refundStatuses = sdk.StatusMap[sdk.RefundState]{
	"pending":         sdk.RefundProcessing,
	"requires_action": sdk.RefundProcessing,
	"succeeded":       sdk.RefundSucceeded,
	"failed":          sdk.RefundFailed,
	"canceled":        sdk.RefundFailed,
}

// refundFailureReasons maps Refund.failure_reason.
var refundFailureReasons = sdk.ErrorMap{
	"lost_or_stolen_card":                sdk.FailCardDeclined,
	"expired_or_canceled_card":           sdk.FailExpiredCard,
	"charge_for_pending_refund_disputed": sdk.FailProcessingError,
	"insufficient_funds":                 sdk.FailInsufficientFunds,
	"declined":                           sdk.FailCardDeclined,
	"merchant_request":                   sdk.FailCancelled,
	"unknown":                            sdk.FailUnknown,
}

// disputeStatuses maps every documented Dispute status. The appeal statuses exist from API
// version 2026-09-30.endive on.
var disputeStatuses = sdk.StatusMap[sdk.DisputeStatus]{
	"warning_needs_response": sdk.DisputeWarningNeedsResponse,
	"warning_under_review":   sdk.DisputeUnderReview,
	"warning_closed":         sdk.DisputeWarningClosed,
	"needs_response":         sdk.DisputeNeedsResponse,
	"under_review":           sdk.DisputeUnderReview,
	"won":                    sdk.DisputeWon,
	"lost":                   sdk.DisputeLost,
	"prevented":              sdk.DisputeLost, // the customer was refunded before it became a dispute
	"appeal_needs_response":  sdk.DisputeNeedsResponse,
	"appeal_under_review":    sdk.DisputeUnderReview,
}

// declineCodes maps Stripe decline codes and error codes to normalized failures. The decline
// code is looked up first, then the error code. Sources, read 2026-12-08:
// https://docs.stripe.com/declines/codes and https://docs.stripe.com/error-codes.
var declineCodes = sdk.ErrorMap{
	// decline_code values
	"generic_decline":                       sdk.FailCardDeclined,
	"insufficient_funds":                    sdk.FailInsufficientFunds,
	"do_not_honor":                          sdk.FailDoNotHonor,
	"do_not_try_again":                      sdk.FailDoNotHonor,
	"expired_card":                          sdk.FailExpiredCard,
	"incorrect_cvc":                         sdk.FailIncorrectCVC,
	"invalid_cvc":                           sdk.FailIncorrectCVC,
	"authentication_required":               sdk.FailAuthenticationRequired,
	"authentication_not_handled":            sdk.FailAuthenticationRequired,
	"lost_card":                             sdk.FailCardDeclined,
	"stolen_card":                           sdk.FailCardDeclined,
	"pickup_card":                           sdk.FailCardDeclined,
	"restricted_card":                       sdk.FailCardDeclined,
	"call_issuer":                           sdk.FailCardDeclined,
	"card_not_supported":                    sdk.FailCardDeclined,
	"currency_not_supported":                sdk.FailProviderConfiguration,
	"duplicate_transaction":                 sdk.FailCardDeclined,
	"fraudulent":                            sdk.FailRiskRejectedByProvider,
	"merchant_blacklist":                    sdk.FailRiskRejectedByProvider,
	"security_violation":                    sdk.FailRiskRejectedByProvider,
	"card_velocity_exceeded":                sdk.FailAmountLimitExceeded,
	"withdrawal_count_limit_exceeded":       sdk.FailAmountLimitExceeded,
	"invalid_amount":                        sdk.FailAmountLimitExceeded,
	"incorrect_number":                      sdk.FailCardDeclined,
	"invalid_number":                        sdk.FailCardDeclined,
	"invalid_expiry_month":                  sdk.FailExpiredCard,
	"invalid_expiry_year":                   sdk.FailExpiredCard,
	"incorrect_zip":                         sdk.FailCardDeclined,
	"invalid_account":                       sdk.FailCardDeclined,
	"invalid_pin":                           sdk.FailCardDeclined,
	"issuer_not_available":                  sdk.FailProcessingError,
	"processing_error":                      sdk.FailProcessingError,
	"reenter_transaction":                   sdk.FailProcessingError,
	"try_again_later":                       sdk.FailProcessingError,
	"new_account_information_available":     sdk.FailCardDeclined,
	"no_action_taken":                       sdk.FailCardDeclined,
	"not_permitted":                         sdk.FailCardDeclined,
	"revocation_of_all_authorizations":      sdk.FailCardDeclined,
	"revocation_of_authorization":           sdk.FailCardDeclined,
	"service_not_allowed":                   sdk.FailCardDeclined,
	"stop_payment_order":                    sdk.FailCardDeclined,
	"transaction_not_allowed":               sdk.FailCardDeclined,
	"approve_with_id":                       sdk.FailCardDeclined,
	"testmode_decline":                      sdk.FailCardDeclined,
	"live_mode_test_card":                   sdk.FailCardDeclined,
	"offline_pin_required":                  sdk.FailAuthenticationRequired,
	"online_or_offline_pin_required":        sdk.FailAuthenticationRequired,
	"pin_try_exceeded":                      sdk.FailCardDeclined,
	"mobile_device_authentication_required": sdk.FailAuthenticationRequired,
	"incorrect_address":                     sdk.FailCardDeclined,
	"incorrect_pin":                         sdk.FailCardDeclined,
	"lost_or_stolen_card":                   sdk.FailCardDeclined,
	"invalid_track_data":                    sdk.FailCardDeclined,
	"card_already_activated":                sdk.FailCardDeclined,
	// decline_code values of local payment methods
	"partner_generic_decline":         sdk.FailCardDeclined,
	"klarna_payment_declined":         sdk.FailCardDeclined,
	"invalid_customer_account":        sdk.FailCardDeclined,
	"invalid_billing_agreement":       sdk.FailCardDeclined,
	"invalid_authorization":           sdk.FailCardDeclined,
	"invalid_payment_information":     sdk.FailCardDeclined,
	"expired_payment_information":     sdk.FailCardDeclined,
	"recurring_not_supported_by_bank": sdk.FailCardDeclined,
	"payment_disputed":                sdk.FailCardDeclined,
	"customer_declined":               sdk.FailCancelled,
	"code_invalid":                    sdk.FailAuthenticationFailed,
	"code_expired":                    sdk.FailExpired,
	"payment_limit_exceeded":          sdk.FailAmountLimitExceeded,
	"partner_high_risk_customer":      sdk.FailRiskRejectedByProvider,
	"compliance_violation":            sdk.FailRiskRejectedByProvider,
	"invalid_business_account":        sdk.FailProviderConfiguration,
	"partner_action_not_supported":    sdk.FailProviderConfiguration,
	"partner_payment_not_found":       sdk.FailProcessingError,
	// error.code values (payment-related)
	"card_declined":                          sdk.FailCardDeclined,
	"payment_intent_authentication_failure":  sdk.FailAuthenticationFailed,
	"payment_method_not_available":           sdk.FailProviderUnavailable,
	"payment_method_provider_decline":        sdk.FailCardDeclined,
	"payment_method_provider_timeout":        sdk.FailProcessingError,
	"payment_intent_payment_attempt_expired": sdk.FailExpired,
	"payment_intent_payment_attempt_failed":  sdk.FailProcessingError,
	"amount_too_large":                       sdk.FailAmountLimitExceeded,
	"amount_too_small":                       sdk.FailAmountLimitExceeded,
	"balance_insufficient":                   sdk.FailInsufficientFunds,
	"account_closed":                         sdk.FailCardDeclined,
	"bank_account_declined":                  sdk.FailCardDeclined,
	"debit_not_authorized":                   sdk.FailCardDeclined,
	"payment_method_unactivated":             sdk.FailProviderConfiguration,
	"payment_method_unexpected_state":        sdk.FailProcessingError,
}

// apmSpec describes one international APM: the Stripe payment_method_type and the currencies
// Stripe documents for it (https://docs.stripe.com/payments/<method>, read 2026-12-08). Stripe
// documents no manual capture for any of them.
type apmSpec struct {
	stripeType string
	currencies []string
}

var apmTable = map[string]apmSpec{
	"ideal":      {"ideal", []string{"EUR"}},
	"bancontact": {"bancontact", []string{"EUR"}},
	"sepa_debit": {"sepa_debit", []string{"EUR"}},
	"eps":        {"eps", []string{"EUR"}},
	"p24":        {"p24", []string{"EUR", "PLN"}},
	"blik":       {"blik", []string{"PLN"}},
	"alipay":     {"alipay", []string{"AUD", "CAD", "CHF", "CNY", "EUR", "GBP", "HKD", "JPY", "MYR", "NZD", "SGD", "USD"}}, // and the account country
}

// apmOrder is the stable declaration order for capabilities.
var apmOrder = []string{"ideal", "bancontact", "sepa_debit", "eps", "p24", "blik", "alipay"}

// walletTable: Apple Pay and Google Pay are confirmed as card PaymentMethods by Stripe.js.
var walletTable = map[string]bool{"apple_pay": true, "google_pay": true}

// Webhook event handling.
const webhookTolerance = 300 * time.Second

type eventHandler int

const (
	evPaymentIntent eventHandler = iota + 1
	evCheckoutSession
	evRefund
	evChargeRefunded
	evDispute
	evSetupIntent
)

// eventTypes lists every subscribed event and how it is parsed. Unlisted types are Ignored.
var eventTypes = map[string]eventHandler{
	"payment_intent.created":                   evPaymentIntent,
	"payment_intent.requires_action":           evPaymentIntent,
	"payment_intent.processing":                evPaymentIntent,
	"payment_intent.amount_capturable_updated": evPaymentIntent,
	"payment_intent.succeeded":                 evPaymentIntent,
	"payment_intent.payment_failed":            evPaymentIntent,
	"payment_intent.canceled":                  evPaymentIntent,
	"checkout.session.completed":               evCheckoutSession,
	"checkout.session.expired":                 evCheckoutSession,
	"checkout.session.async_payment_succeeded": evCheckoutSession,
	"checkout.session.async_payment_failed":    evCheckoutSession,
	"setup_intent.succeeded":                   evSetupIntent,
	"refund.created":                           evRefund,
	"refund.updated":                           evRefund,
	"refund.failed":                            evRefund,
	"charge.refund.updated":                    evRefund,
	"charge.refunded":                          evChargeRefunded,
	"charge.dispute.created":                   evDispute,
	"charge.dispute.updated":                   evDispute,
	"charge.dispute.closed":                    evDispute,
	"charge.dispute.funds_withdrawn":           evDispute,
	"charge.dispute.funds_reinstated":          evDispute,
}

func subscribedEvents() []string {
	out := make([]string, 0, len(eventTypes))
	for k := range eventTypes {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// balanceCategories maps balance transaction reporting_category to reconciliation kinds
// (https://docs.stripe.com/reports/reporting-categories); others are adjustments.
var balanceCategories = map[string]sdk.TxnKind{
	"charge":                      sdk.TxnPayment,
	"refund":                      sdk.TxnRefund,
	"refund_failure":              sdk.TxnAdjustment,
	"dispute":                     sdk.TxnChargeback,
	"dispute_reversal":            sdk.TxnChargebackReversal,
	"payout":                      sdk.TxnPayout,
	"payout_reversal":             sdk.TxnAdjustment, // a failed payout comes back as an item of the next one
	"fee":                         sdk.TxnFee,
	"stripe_fee":                  sdk.TxnFee,
	"tax":                         sdk.TxnTax,
	"other_adjustment":            sdk.TxnAdjustment,
	"partial_capture_reversal":    sdk.TxnAdjustment,
	"platform_earning":            sdk.TxnAdjustment,
	"platform_earning_refund":     sdk.TxnAdjustment,
	"connect_collection_transfer": sdk.TxnAdjustment,
	"transfer":                    sdk.TxnAdjustment,
	"transfer_reversal":           sdk.TxnAdjustment,
	"topup":                       sdk.TxnAdjustment,
	"topup_reversal":              sdk.TxnAdjustment,
	"advance":                     sdk.TxnAdjustment,
	"advance_funding":             sdk.TxnAdjustment,
}
