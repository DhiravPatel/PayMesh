package cashfree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Recurring payments with Cashfree Subscriptions [Verified 2026-12-08, below
// https://www.cashfree.com/docs/: api-reference/payments/latest/subscription/*,
// payments/subscription/upi-autopay and the subscription FAQ].
//
// A mandate is an ON_DEMAND subscription (subscription_id = our mandate reference). The customer
// approves it in Cashfree's checkout with ₹1, which Cashfree sends back. A debit is a charge with
// payment_id = our attempt reference. Cashfree tells the customer the day before.

// subscriptionAPIVersion is the x-api-version of the documented subscription API. Orders keep the
// connection's api_version.
const subscriptionAPIVersion = "2026-01-01"

const (
	mandateTermYears = 10
	// maxScheduleAhead: "up to 14 days ahead", counted in days in India.
	maxScheduleAhead = 13 * 24 * time.Hour
)

var ist = time.FixedZone("IST", 5*3600+1800)

// subscriptionStatusMap maps subscription_status. ON_HOLD, PAUSED and CUSTOMER_PAUSED take no
// charges.
var subscriptionStatusMap = sdk.StatusMap[sdk.MandateState]{
	"INITIALIZED":           sdk.MandateRequiresCustomerAction,
	"BANK_APPROVAL_PENDING": sdk.MandatePendingConfirmation,
	"ACTIVE":                sdk.MandateActive,
	"ON_HOLD":               sdk.MandatePaused,
	"PAUSED":                sdk.MandatePaused,
	"CUSTOMER_PAUSED":       sdk.MandatePaused,
	"COMPLETED":             sdk.MandateExpired,
	"EXPIRED":               sdk.MandateExpired,
	"LINK_EXPIRED":          sdk.MandateExpired,
	"CARD_EXPIRED":          sdk.MandateExpired,
	"CUSTOMER_CANCELLED":    sdk.MandateRevoked,
	"CANCELLED":             sdk.MandateRevoked,
}

// chargeStatusMap maps the payment_status of a charge.
var chargeStatusMap = sdk.StatusMap[sdk.AttemptState]{
	"INITIALIZED":  sdk.AttemptProcessing,
	"PENDING":      sdk.AttemptProcessing,
	"SUCCESS":      sdk.AttemptSucceeded,
	"FAILED":       sdk.AttemptFailed,
	"USER_DROPPED": sdk.AttemptFailed,
	"CANCELLED":    sdk.AttemptCancelled,
}

// isMandate and isDebit tell PayMesh's own subscriptions and charges from others of the account.
func isMandate(reference string) bool { return strings.HasPrefix(reference, "mdt_") }
func isDebit(reference string) bool   { return strings.HasPrefix(reference, "att_") }

type subscription struct {
	CFSubscriptionID   flexID `json:"cf_subscription_id"`
	SubscriptionID     string `json:"subscription_id"`
	SubscriptionStatus string `json:"subscription_status"`
	SessionID          string `json:"subscription_session_id"`
}

func (s subscription) observation(conn sdk.Connection, src sdk.ObservationSource, at time.Time) sdk.MandateObservation {
	st, _ := subscriptionStatusMap.Lookup(s.SubscriptionStatus)
	obs := sdk.MandateObservation{State: st, ProviderMandateID: string(s.CFSubscriptionID), ProviderStatusRaw: s.SubscriptionStatus, Source: src, ObservedAt: at}
	if st == sdk.MandateRequiresCustomerAction && s.SessionID != "" {
		mode := "sandbox"
		if conn.Environment == sdk.EnvLive {
			mode = "production"
		}
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionSDKHandoff, SDKHandoff: &sdk.SDKHandoffAction{Provider: Code,
			ClientPayload: map[string]any{"subscription_session_id": s.SessionID, "mode": mode, "redirect_target": "_self"}}}
	}
	return obs
}

type createSubscriptionBody struct {
	SubscriptionID  string `json:"subscription_id"`
	CustomerDetails struct {
		Name  string `json:"customer_name,omitempty"`
		Email string `json:"customer_email"`
		Phone string `json:"customer_phone"`
	} `json:"customer_details"`
	PlanDetails struct {
		Name      string      `json:"plan_name"`
		Type      string      `json:"plan_type"`
		Currency  string      `json:"plan_currency"`
		MaxAmount json.Number `json:"plan_max_amount"`
	} `json:"plan_details"`
	AuthorizationDetails struct {
		Amount         json.Number `json:"authorization_amount"`
		Refund         bool        `json:"authorization_amount_refund"`
		PaymentMethods []string    `json:"payment_methods"`
	} `json:"authorization_details"`
	Meta struct {
		ReturnURL string `json:"return_url,omitempty"`
	} `json:"subscription_meta"`
	ExpiryTime string `json:"subscription_expiry_time"`
}

func (a *Adapter) subscriptionCall(ctx context.Context, conn sdk.Connection, op, method, path string, body any, key string, out any) error {
	headers := map[string]string{"x-api-version": subscriptionAPIVersion}
	if key != "" {
		headers["x-idempotency-key"] = key
	}
	return a.call(ctx, conn, op, method, "/subscriptions"+path, body, headers, out)
}

// CreateMandate creates the subscription and hands off to Cashfree's checkout.
func (a *Adapter) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	if err := validateMoney(req.MaxAmount); err != nil {
		return sdk.MandateObservation{}, err
	}
	if err := validateOrderID(req.ProviderReference); err != nil {
		return sdk.MandateObservation{}, err
	}
	var b createSubscriptionBody
	if c := req.Customer; c != nil {
		b.CustomerDetails.Name, b.CustomerDetails.Email, b.CustomerDetails.Phone = text(c.Name, 100), email(c.Email), phone(c.Phone)
	}
	switch {
	case !isMandate(req.ProviderReference):
		return sdk.MandateObservation{}, badRequest("not a mandate reference")
	case req.Method.Type != sdk.MethodUPI && req.Method.Type != sdk.MethodCard:
		return sdk.MandateObservation{}, badRequest("mandates need upi or card")
	case req.MaxAmount.Currency != "INR" || req.MaxAmount.Amount < minOrderAmount:
		return sdk.MandateObservation{}, badRequest("a mandate needs a maximum of at least INR 1")
	case b.CustomerDetails.Email == "" || b.CustomerDetails.Phone == "":
		return sdk.MandateObservation{}, badRequest("a mandate needs the customer's e-mail address and phone number")
	case req.EndAt.IsZero() && req.Deadline.IsZero():
		return sdk.MandateObservation{}, badRequest("a mandate needs an end date")
	}
	maxAmount, err := sdk.FormatDecimal(req.MaxAmount.Amount, req.MaxAmount.Currency)
	if err != nil {
		return sdk.MandateObservation{}, badRequest("%v", err)
	}
	end := req.EndAt
	if end.IsZero() {
		// The day, not the second: a resend on the same day sends the same bytes.
		end = req.Deadline.UTC().Truncate(24*time.Hour).AddDate(mandateTermYears, 0, 0)
	}
	b.SubscriptionID = req.ProviderReference
	b.PlanDetails.Name, b.PlanDetails.Type, b.PlanDetails.Currency, b.PlanDetails.MaxAmount = "Recurring payments", "ON_DEMAND", "INR", json.Number(maxAmount)
	b.AuthorizationDetails.Amount, b.AuthorizationDetails.Refund = "1", true
	b.AuthorizationDetails.PaymentMethods = []string{string(req.Method.Type)}
	b.Meta.ReturnURL, b.ExpiryTime = req.ReturnURL, end.UTC().Format(time.RFC3339)
	var s subscription
	if err := a.subscriptionCall(ctx, conn, "create_mandate", "POST", "", b, idempotencyKey("create_mandate", req.OperationID, req.ProviderReference), &s); err != nil {
		return sdk.MandateObservation{}, err
	}
	obs := s.observation(conn, sdk.SourceSyncResponse, conn.Now())
	if obs.State == sdk.MandateRequiresCustomerAction && obs.NextAction == nil {
		return sdk.MandateObservation{}, sdk.ProtocolError(200, errors.New("cashfree create_mandate: subscription_session_id missing"))
	}
	return obs, nil
}

func subscriptionPath(ref sdk.MandateRef) (string, error) {
	if err := validateOrderID(ref.ProviderReference); err != nil {
		return "", err
	}
	return "/" + url.PathEscape(ref.ProviderReference), nil
}

// GetMandate fetches the subscription.
func (a *Adapter) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	path, err := subscriptionPath(ref)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	var s subscription
	err = a.subscriptionCall(ctx, conn, "get_mandate", "GET", path, nil, "", &s)
	if isNotFound(err) {
		return sdk.MandateObservation{NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
	}
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	return s.observation(conn, sdk.SourceStatusInquiry, conn.Now()), nil
}

// RevokeMandate cancels the subscription. The answer carries the new status; when Cashfree refuses
// (it ended already), the status inquiry decides.
func (a *Adapter) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	path, err := subscriptionPath(ref)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	var s subscription
	err = a.subscriptionCall(ctx, conn, "revoke_mandate", "POST", path+"/manage",
		map[string]string{"subscription_id": ref.ProviderReference, "action": "CANCEL"}, "", &s)
	if ae := sdk.AsAdapterError(err); err != nil && ae != nil && ae.Class == sdk.ErrBadRequest && ae.ReachedProvider != sdk.ReachNo {
		if obs, gerr := a.GetMandate(ctx, conn, ref); gerr == nil && (obs.State == sdk.MandateRevoked || obs.State == sdk.MandateExpired) {
			return obs, nil
		}
		return sdk.MandateObservation{}, err
	}
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	obs := s.observation(conn, sdk.SourceSyncResponse, conn.Now())
	if obs.State != sdk.MandateRevoked {
		obs.State = "" // accepted, not finished
	}
	return obs, nil
}

// charge is a subscription payment. failure_details is an object, "" or null.
type charge struct {
	PaymentID       string          `json:"payment_id"`
	CFTxnID         flexID          `json:"cf_txn_id"` // the payment id in Cashfree's payment reports [Unverified]
	CFOrderID       flexID          `json:"cf_order_id"`
	PaymentAmount   json.Number     `json:"payment_amount"`
	PaymentCurrency string          `json:"payment_currency"`
	PaymentStatus   string          `json:"payment_status"`
	FailureDetails  json.RawMessage `json:"failure_details"`
}

func (c charge) observation(src sdk.ObservationSource, at time.Time) (sdk.PaymentObservation, error) {
	st, ok := chargeStatusMap.Lookup(c.PaymentStatus)
	if !ok {
		st = sdk.AttemptUnknown
	}
	obs := sdk.PaymentObservation{State: st, ProviderPaymentID: string(c.CFTxnID), ProviderOrderID: string(c.CFOrderID),
		ProviderStatusRaw: "charge:" + c.PaymentStatus, Source: src, ObservedAt: at}
	switch st {
	case sdk.AttemptSucceeded:
		amt, err := amountOf(c.PaymentAmount, "INR")
		if err != nil {
			return obs, sdk.ProtocolError(200, fmt.Errorf("cashfree: payment_amount: %w", err))
		}
		obs.AmountAuthorized, obs.AmountCaptured = amt, amt
	case sdk.AttemptFailed:
		var d struct {
			Reason string `json:"failure_reason"`
		}
		_ = json.Unmarshal(c.FailureDetails, &d)
		code := sdk.FailProcessingError
		switch low := strings.ToLower(d.Reason); {
		case strings.Contains(low, "insufficient"):
			code = sdk.FailInsufficientFunds
		case strings.Contains(low, "limit"):
			code = sdk.FailAmountLimitExceeded
		case strings.Contains(low, "revoked"), strings.Contains(low, "paused"), strings.Contains(low, "cancel"):
			code = sdk.FailCancelled
		}
		obs.Failure = sdk.NewFailure(code, "charge_failed", safeMessage(d.Reason))
	}
	return obs, nil
}

// chargeDate is the day of a debit in India: not before tomorrow, after 21:00 not before the day
// after, and never in the past of want.
func chargeDate(now, want time.Time) time.Time {
	n := now.In(ist)
	day := time.Date(n.Year(), n.Month(), n.Day()+1, 0, 0, 0, 0, ist)
	if n.Hour() >= 21 || n.Hour() == 20 && n.Minute() >= 55 { // a little early: the request takes time
		day = day.AddDate(0, 0, 1)
	}
	if want.IsZero() {
		return day
	}
	w := want.In(ist)
	if d := time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, ist); d.After(day) {
		return d
	}
	return day
}

// ExecuteMandate raises a charge for the next possible day, or for DebitAt.
func (a *Adapter) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateOrderID(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateOrderID(req.Mandate.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil || req.Amount.Currency != "INR" {
		return sdk.PaymentObservation{}, badRequest("debits are in INR")
	}
	body := map[string]any{"subscription_id": req.Mandate.ProviderReference, "payment_id": req.ProviderReference, "payment_type": "CHARGE",
		"payment_amount": json.Number(amount), "payment_schedule_date": chargeDate(conn.Now(), req.DebitAt).Format(time.RFC3339)}
	if d := text(req.Description, 100); d != "" {
		body["payment_remarks"] = d
	}
	var c charge
	if err := a.subscriptionCall(ctx, conn, "execute_mandate", "POST", "/pay", body, idempotencyKey("execute_mandate", req.OperationID, req.ProviderReference), &c); err != nil {
		return sdk.PaymentObservation{}, err
	}
	return c.observation(sdk.SourceSyncResponse, conn.Now())
}

func chargePath(ref sdk.PaymentRef) (string, error) {
	path, err := subscriptionPath(*ref.Mandate)
	if err == nil {
		err = validateOrderID(ref.ProviderReference)
	}
	return path + "/payments/" + url.PathEscape(ref.ProviderReference), err
}

func (a *Adapter) getCharge(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	path, err := chargePath(ref)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	var c charge
	err = a.subscriptionCall(ctx, conn, "get_payment", "GET", path, nil, "", &c)
	if isNotFound(err) {
		return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
	}
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return c.observation(sdk.SourceStatusInquiry, conn.Now())
}

// cancelCharge cancels a charge Cashfree has not started; its status decides.
func (a *Adapter) cancelCharge(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	path, err := chargePath(ref)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	err = a.subscriptionCall(ctx, conn, "cancel_pending", "POST", path+"/manage",
		map[string]string{"subscription_id": ref.Mandate.ProviderReference, "payment_id": ref.ProviderReference, "action": "CANCEL"}, "", nil)
	if ae := sdk.AsAdapterError(err); err != nil && (ae == nil || ae.Class != sdk.ErrBadRequest || ae.ReachedProvider == sdk.ReachNo) {
		return sdk.PaymentObservation{}, err
	}
	return a.getCharge(ctx, conn, ref)
}

// chargeRefund has the refund statuses of subscriptions: INITIALIZED, PENDING, SUCCESS, FAILED and
// CANCEL. It has no currency: subscriptions are in INR.
type chargeRefund struct {
	PaymentID    string      `json:"payment_id"`
	CFRefundID   flexID      `json:"cf_refund_id"`
	RefundID     string      `json:"refund_id"`
	RefundAmount json.Number `json:"refund_amount"`
	RefundStatus string      `json:"refund_status"`
}

func (r chargeRefund) refund() refund {
	status := r.RefundStatus
	switch status {
	case "INITIALIZED":
		status = "PENDING"
	case "CANCEL":
		status = "CANCELLED"
	}
	return refund{CFRefundID: r.CFRefundID, RefundID: r.RefundID, RefundAmount: r.RefundAmount, RefundCurrency: "INR", RefundStatus: status}
}

func (a *Adapter) refundCharge(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest, b createRefundBody, key string) (sdk.RefundObservation, error) {
	path, err := subscriptionPath(*req.Payment.Mandate)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	if req.Payment.Mandate.Method == sdk.MethodUPI {
		b.RefundSpeed = "STANDARD" // the only speed for UPI
	}
	body := struct {
		createRefundBody
		SubscriptionID string `json:"subscription_id"`
		PaymentID      string `json:"payment_id"`
	}{b, req.Payment.Mandate.ProviderReference, req.Payment.ProviderReference}
	var r chargeRefund
	if err := a.subscriptionCall(ctx, conn, "create_refund", "POST", path+"/refunds", body, key, &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r.refund(), sdk.SourceSyncResponse, conn.Now())
}

func (a *Adapter) getChargeRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	path, err := subscriptionPath(*ref.Payment.Mandate)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	var r chargeRefund
	err = a.subscriptionCall(ctx, conn, "get_refund", "GET", path+"/refunds/"+url.PathEscape(ref.ProviderReference), nil, "", &r)
	if isNotFound(err) {
		return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
	}
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r.refund(), sdk.SourceStatusInquiry, conn.Now())
}

// parseSubscription maps the SUBSCRIPTION_* webhooks. Approval payments, other subscriptions of
// the account and events without a fact are ignored.
func parseSubscription(conn sdk.Connection, typ string, raw []byte, at time.Time) ([]sdk.Observation, error) {
	var ev struct {
		Data struct {
			charge
			SubscriptionDetails *subscription `json:"subscription_details"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, fmt.Errorf("cashfree webhook: decode: %w", err)
	}
	ignored := []sdk.Observation{{EventType: typ, Ignored: true}}
	switch typ {
	case "SUBSCRIPTION_STATUS_CHANGED", "SUBSCRIPTION_AUTH_STATUS":
		s := ev.Data.SubscriptionDetails
		if s == nil || !isMandate(s.SubscriptionID) {
			return ignored, nil
		}
		obs := s.observation(conn, sdk.SourceWebhook, at)
		if obs.State == "" || obs.State == sdk.MandateRequiresCustomerAction {
			return ignored, nil
		}
		return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: typ, Mandate: &obs, MandateRef: &sdk.MandateRef{ProviderReference: s.SubscriptionID}}}, nil
	case "SUBSCRIPTION_PAYMENT_SUCCESS", "SUBSCRIPTION_PAYMENT_FAILED", "SUBSCRIPTION_PAYMENT_CANCELLED":
		c := ev.Data.charge
		if !isDebit(c.PaymentID) {
			return ignored, nil
		}
		obs, err := c.observation(sdk.SourceWebhook, at)
		if err != nil {
			return nil, err
		}
		ref := &sdk.PaymentRef{ProviderReference: c.PaymentID, ProviderPaymentID: string(c.CFTxnID)}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: typ, Payment: &obs, PaymentRef: ref}}, nil
	case "SUBSCRIPTION_REFUND_STATUS":
		var rv struct {
			Data chargeRefund `json:"data"`
		}
		if err := json.Unmarshal(raw, &rv); err != nil {
			return nil, fmt.Errorf("cashfree webhook: decode: %w", err)
		}
		r := rv.Data
		if !isDebit(r.PaymentID) || r.RefundID == "" {
			return ignored, nil
		}
		obs, err := refundObservation(r.refund(), sdk.SourceWebhook, at)
		if err != nil {
			return nil, err
		}
		ref := &sdk.RefundRef{ProviderReference: r.RefundID, ProviderRefundID: string(r.CFRefundID), Payment: sdk.PaymentRef{ProviderReference: r.PaymentID}}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: typ, Refund: &obs, RefundRef: ref}}, nil
	}
	return ignored, nil
}

func mandateCaps() *sdk.MandateCaps {
	return &sdk.MandateCaps{
		Methods:          []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard},
		PreDebitLeadTime: 24 * time.Hour,
		Currencies:       map[sdk.MethodType][]string{sdk.MethodUPI: {"INR"}, sdk.MethodCard: {"INR"}},
		NeedsContact:     true,
		ScheduleAhead:    maxScheduleAhead,
		DebitWindow:      5 * 24 * time.Hour,
	}
}
