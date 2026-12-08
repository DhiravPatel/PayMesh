package phonepe

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// UPI AutoPay on PhonePe's page [Verified 2026-12-08, below https://developer.phonepe.com/
// payment-gateway/autopay/standard-checkout/: setup-subscription, subscription-status,
// redemption-notify, redemption-order-status, subscription-cancel, webhook-handling].
//
// A mandate is an ON_DEMAND subscription. Its merchantSubscriptionId and the merchantOrderId of the
// set-up are our mandate reference [Unverified: the characters of a merchantSubscriptionId]. The
// customer approves with a penny drop of Rs. 2, which PhonePe sends back. A debit is one order with
// autoDebit: PhonePe tells the customer, debits 24 hours later and tries again by itself. PhonePe
// does not describe how to take a notified debit back, and repeats no answer, so a lost answer is
// only ever looked up.
//
// PhonePe's pages disagree about the set-up request: one adds paymentModeConfig, PhonePe's own code
// samples add productType. This sends the complete sample of the standard-checkout page, without both.

const (
	pathSubscriptions = "/checkout/v2/subscriptions"
	pennyDrop         = 200     // paise
	maxMandate        = 1500000 // paise
	mandateTermYears  = 10
	// debitWindow: 24 hours of notice, then up to 72 hours of tries (the samples; the text says 48).
	debitWindow = 5 * 24 * time.Hour
)

var (
	debitEvents   = []string{"subscription.redemption.order.completed", "subscription.redemption.order.failed", "subscription.notification.failed"}
	mandateEvents = []string{"subscription.paused", "subscription.unpaused", "subscription.revoked", "subscription.cancelled"}
)

func isMandate(reference string) bool { return strings.HasPrefix(reference, "mdt_") }

// isDebit tells a mandate debit from a payment on PhonePe's page: nobody has to act on it.
func isDebit(o order) bool { return strings.Contains(o.PaymentFlow.Type, "REDEMPTION") }

// subscriptionStateMap leaves out the states of a set-up (also FAILED): the set-up order decides those. A
// revocation under way changes nothing until it is done.
var subscriptionStateMap = sdk.StatusMap[sdk.MandateState]{
	"ACTIVE":              sdk.MandateActive,
	"PAUSE_IN_PROGRESS":   sdk.MandatePaused,
	"PAUSED":              sdk.MandatePaused,
	"UNPAUSE_IN_PROGRESS": sdk.MandatePaused,
	"CANCEL_IN_PROGRESS":  "",
	"REVOKE_IN_PROGRESS":  "",
	"CANCELLED":           sdk.MandateRevoked,
	"REVOKED":             sdk.MandateRevoked,
	"EXPIRED":             sdk.MandateExpired,
}

type subscriptionDetails struct {
	SubscriptionType       string `json:"subscriptionType"`
	MerchantSubscriptionID string `json:"merchantSubscriptionId"`
	AuthWorkflowType       string `json:"authWorkflowType"`
	AmountType             string `json:"amountType"`
	MaxAmount              int64  `json:"maxAmount"`
	Frequency              string `json:"frequency"`
	ExpireAt               int64  `json:"expireAt"`
}

// CreateMandate opens PhonePe's approval page, which works for an hour.
func (a *Adapter) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	if err := validateMoney(req.MaxAmount); err != nil {
		return sdk.MandateObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.MandateObservation{}, err
	}
	end := req.EndAt
	if end.IsZero() && !req.Deadline.IsZero() {
		end = req.Deadline.UTC().Truncate(24*time.Hour).AddDate(mandateTermYears, 0, 0)
	}
	switch {
	case !isMandate(req.ProviderReference):
		return sdk.MandateObservation{}, badRequest("not a mandate reference")
	case req.Method.Type != sdk.MethodUPI:
		return sdk.MandateObservation{}, badRequest("mandates need upi")
	case req.MaxAmount.Amount > maxMandate:
		return sdk.MandateObservation{}, badRequest("a mandate is at most Rs. 15,000")
	case req.ReturnURL == "" || end.IsZero():
		return sdk.MandateObservation{}, badRequest("a mandate needs a return url and an end date")
	}
	p := payRequest{MerchantOrderID: req.ProviderReference, Amount: pennyDrop, ExpireAfter: int64(maxExpiry / time.Second),
		PaymentFlow: paymentFlow{Type: "SUBSCRIPTION_CHECKOUT_SETUP", MerchantURLs: merchantURLs{RedirectURL: req.ReturnURL},
			SubscriptionDetails: &subscriptionDetails{SubscriptionType: "RECURRING", MerchantSubscriptionID: req.ProviderReference,
				AuthWorkflowType: "PENNY_DROP", AmountType: "VARIABLE", MaxAmount: req.MaxAmount.Amount, Frequency: "ON_DEMAND", ExpireAt: end.UnixMilli()}}}
	var r struct {
		State       string `json:"state"`
		RedirectURL string `json:"redirectUrl"`
	}
	if err := a.call(ctx, conn, "create_mandate", "POST", pathPay, p, &r); err != nil {
		if rejected(err) {
			err = a.explainRejectedOrder(ctx, conn, req.ProviderReference, sdk.AsAdapterError(err))
		}
		return sdk.MandateObservation{}, err
	}
	action, err := pageAction("create_mandate", r.RedirectURL)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	return sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, ProviderStatusRaw: safeCode(r.State), NextAction: action,
		Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}, nil
}

func subscriptionPath(ref string) string { return pathSubscriptions + "/" + url.PathEscape(ref) }

// GetMandate asks for the subscription. Until the customer has approved, the set-up order says more:
// PhonePe documents neither the subscription's state nor its answer for that time.
func (a *Adapter) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	if err := validateReference(ref.ProviderReference); err != nil {
		return sdk.MandateObservation{}, err
	}
	obs := sdk.MandateObservation{Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}
	var s struct {
		MerchantSubscriptionID string `json:"merchantSubscriptionId"`
		SubscriptionID         string `json:"subscriptionId"`
		State                  string `json:"state"`
	}
	serr := a.call(ctx, conn, "get_mandate", "GET", subscriptionPath(ref.ProviderReference)+"/status", nil, &s)
	if serr != nil && !rejected(serr) {
		return sdk.MandateObservation{}, serr
	}
	if serr == nil {
		if s.State == "" || (s.MerchantSubscriptionID != "" && s.MerchantSubscriptionID != ref.ProviderReference) {
			return sdk.MandateObservation{}, sdk.ProtocolError(200, fmt.Errorf("phonepe get_mandate: response is not about this subscription"))
		}
		obs.ProviderMandateID, obs.ProviderStatusRaw = s.SubscriptionID, safeCode(s.State)
		if st, ok := subscriptionStateMap.Lookup(s.State); ok {
			obs.State = st
			return obs, nil
		}
	}
	o, found, err := a.orderStatus(ctx, conn, "get_mandate", ref.ProviderReference)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if !found {
		obs.NotFound = true
		return obs, nil
	}
	setOnce(&obs.ProviderStatusRaw, "setup:"+safeCode(o.State))
	switch o.State {
	case "PENDING":
		obs.State = sdk.MandateRequiresCustomerAction
	case "COMPLETED":
		if serr != nil {
			return sdk.MandateObservation{}, serr
		}
		obs.State = sdk.MandatePendingConfirmation
		if s.State == "FAILED" {
			obs.State = sdk.MandateFailed
		}
	case "FAILED":
		obs.State, obs.Failure = sdk.MandateFailed, mapFailure(o)
	}
	return obs, nil
}

// RevokeMandate cancels the subscription. The status decides, also when PhonePe refuses because it
// ended already.
func (a *Adapter) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	if err := validateReference(ref.ProviderReference); err != nil {
		return sdk.MandateObservation{}, err
	}
	err := a.call(ctx, conn, "revoke_mandate", "POST", subscriptionPath(ref.ProviderReference)+"/cancel", nil, nil)
	if err != nil && !rejected(err) {
		return sdk.MandateObservation{}, err
	}
	obs, gerr := a.GetMandate(ctx, conn, ref)
	if gerr == nil && (obs.State == sdk.MandateRevoked || obs.State == sdk.MandateExpired) {
		return obs, nil
	}
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	return sdk.MandateObservation{Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}, nil // accepted, not finished
}

// ExecuteMandate sends the customer PhonePe's notice of the debit, which follows by itself.
func (a *Adapter) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if !isMandate(req.Mandate.ProviderReference) {
		return sdk.PaymentObservation{}, badRequest("not a mandate reference")
	}
	var o order
	err := a.call(ctx, conn, "execute_mandate", "POST", pathSubscriptions+"/notify", map[string]any{
		"merchantOrderId": req.ProviderReference, "amount": req.Amount.Amount,
		"paymentFlow": map[string]any{"type": "SUBSCRIPTION_CHECKOUT_REDEMPTION", "merchantSubscriptionId": req.Mandate.ProviderReference,
			"redemptionRetryStrategy": "STANDARD", "autoDebit": true}}, &o)
	if rejected(err) {
		err = a.explainRejectedOrder(ctx, conn, req.ProviderReference, sdk.AsAdapterError(err))
	}
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if o.OrderID == "" || o.State == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, fmt.Errorf("phonepe execute_mandate: order missing"))
	}
	// Only the status API reports a result.
	return sdk.PaymentObservation{State: sdk.AttemptProcessing, ProviderOrderID: o.OrderID, ProviderStatusRaw: safeCode(o.State),
		Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}, nil
}

// mandateEvent reports what PhonePe says about the mandate now; the event itself is not signed.
func (a *Adapter) mandateEvent(ctx context.Context, conn sdk.Connection, event, ref string) ([]sdk.Observation, error) {
	obs, err := a.GetMandate(ctx, conn, sdk.MandateRef{ProviderReference: ref})
	if err != nil {
		return nil, fmt.Errorf("phonepe webhook: confirm mandate: %w", err)
	}
	if obs.State == "" || obs.State == sdk.MandateRequiresCustomerAction {
		return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: event, Ignored: true}}, nil
	}
	obs.Source = sdk.SourceWebhook
	return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: event, Mandate: &obs, MandateRef: &sdk.MandateRef{ProviderReference: ref}}}, nil
}
