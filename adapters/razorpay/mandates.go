package razorpay

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Recurring payments (UPI Autopay and card e-mandates) [Verified 2026-12-08, below
// https://razorpay.com/docs/api/payments/recurring-payments/: upi/create-authorization-transaction,
// upi/tokens, upi/subsequent-payments, cards/*, webhooks].
//
// A mandate is a Razorpay token. The customer pays a registration order of ₹1 in Checkout; the
// payment names the token. A debit is an order and a "recurring payment" on it. Without a
// `notification` on that order Razorpay tells the customer, debits a day later (UPI 25 hours,
// cards 36) and retries on its own.

// registrationAmount is what the customer pays to register: ₹1, kept by the merchant.
const registrationAmount = 100

const (
	// registrationTTL: the customer has to register on the day the order was created.
	registrationTTL = 24 * time.Hour
	// Without the `save_vpa` feature Razorpay does not show UPI tokens. token.confirmed normally
	// says that the mandate is active; if it has not arrived this long after the customer paid,
	// the paid registration counts. Later than tokenFallbackEnd the mandate may have been paused,
	// so nothing is concluded any more.
	tokenFallbackStart = 30 * time.Minute
	tokenFallbackEnd   = 24 * time.Hour
	// debitStartTTL: an order that still has no payment after this long was never debited.
	debitStartTTL = 15 * time.Minute
	// mandateTermYears is the validity when the merchant sets no end (Razorpay's default for UPI).
	mandateTermYears = 10
)

const noteCustomer = "paymesh_customer"

// reasonDummyPayment is on the failed payment of a successful registration: "Payment was a dummy
// payment for one time mandate registration."
const reasonDummyPayment = "upi_dummy_payment"

// isRegistration tells registration orders from payments: their reference is a mandate's.
func isRegistration(reference string) bool { return strings.HasPrefix(reference, "mdt_") }

// tokenStatusMap maps recurring_details.status. Razorpay also uses "cancelled" for tokens past
// their end date. While a cancellation runs nothing is concluded (no state).
var tokenStatusMap = sdk.StatusMap[sdk.MandateState]{
	"initiated":              sdk.MandatePendingConfirmation,
	"confirmed":              sdk.MandateActive,
	"rejected":               sdk.MandateFailed,
	"paused":                 sdk.MandatePaused,
	"cancellation_initiated": "",
	"cancelled":              sdk.MandateRevoked,
}

type token struct {
	ID               string `json:"id"`
	Method           string `json:"method"`
	Recurring        bool   `json:"recurring"`
	RecurringDetails *struct {
		Status        string `json:"status"`
		FailureReason string `json:"failure_reason"`
	} `json:"recurring_details"`
}

// observation maps a token. Card tokens may come without recurring_details.
func (t token) observation(src sdk.ObservationSource, at time.Time) sdk.MandateObservation {
	obs := sdk.MandateObservation{ProviderMandateID: t.ID, Source: src, ObservedAt: at}
	status := ""
	if t.RecurringDetails != nil {
		status = t.RecurringDetails.Status
	}
	if status == "" && t.Recurring {
		status = "confirmed"
	}
	obs.ProviderStatusRaw = "token:" + status
	obs.State, _ = tokenStatusMap.Lookup(status)
	if obs.State == sdk.MandateFailed {
		reason := "token_rejected"
		if t.RecurringDetails != nil && t.RecurringDetails.FailureReason != "" {
			reason = safeMessage(t.RecurringDetails.FailureReason)
		}
		obs.Failure = sdk.NewFailure(sdk.FailAuthenticationFailed, "token_rejected", reason)
	}
	return obs
}

type customerBody struct {
	Name         string `json:"name,omitempty"`
	Email        string `json:"email"`
	Contact      string `json:"contact"`
	FailExisting string `json:"fail_existing"` // "0": return the customer that already exists
}

type mandateOrderBody struct {
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	Receipt        string            `json:"receipt"`
	UniqueReceipt  bool              `json:"unique_receipt"`
	PaymentCapture bool              `json:"payment_capture"`
	Notes          map[string]string `json:"notes,omitempty"`
	CustomerID     string            `json:"customer_id,omitempty"` // registration only, with Method and Token
	Method         string            `json:"method,omitempty"`
	Token          *tokenTerms       `json:"token,omitempty"`
}

type tokenTerms struct {
	MaxAmount int64  `json:"max_amount"`
	ExpireAt  int64  `json:"expire_at"`
	Frequency string `json:"frequency"`
}

// CreateMandate creates the customer and the registration order and hands off to Checkout.
func (a *Adapter) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	if err := validateMoney(req.MaxAmount); err != nil {
		return sdk.MandateObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.MandateObservation{}, err
	}
	switch {
	case !isRegistration(req.ProviderReference):
		return sdk.MandateObservation{}, badRequest("not a mandate reference")
	case req.Method.Type != sdk.MethodUPI && req.Method.Type != sdk.MethodCard:
		return sdk.MandateObservation{}, badRequest("mandates need upi or card")
	case req.MaxAmount.Currency != "INR" || req.MaxAmount.Amount < registrationAmount:
		return sdk.MandateObservation{}, badRequest("a mandate needs a maximum of at least INR 1")
	case req.Customer == nil || req.Customer.Email == "" || req.Customer.Phone == "":
		return sdk.MandateObservation{}, badRequest("a mandate needs the customer's e-mail address and phone number")
	}
	var cu struct {
		ID string `json:"id"`
	}
	err := a.call(ctx, conn, "create_mandate", "POST", "/v1/customers", nil,
		customerBody{Name: truncate(noteText(req.Customer.Name), 50), Email: req.Customer.Email, Contact: req.Customer.Phone, FailExisting: "0"}, nil, &cu)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if cu.ID == "" {
		return sdk.MandateObservation{}, sdk.ProtocolError(200, errors.New("razorpay create_mandate: customer id missing"))
	}
	end := req.EndAt
	if end.IsZero() {
		end = conn.Now().AddDate(mandateTermYears, 0, 0)
	}
	var o order
	err = a.call(ctx, conn, "create_mandate", "POST", "/v1/orders", nil, mandateOrderBody{Amount: registrationAmount, Currency: req.MaxAmount.Currency,
		Receipt: req.ProviderReference, UniqueReceipt: true, PaymentCapture: true, CustomerID: cu.ID, Method: string(req.Method.Type),
		Notes: map[string]string{noteRef: req.ProviderReference, noteCustomer: cu.ID},
		Token: &tokenTerms{MaxAmount: req.MaxAmount.Amount, ExpireAt: end.Unix(), Frequency: req.Frequency}}, nil, &o)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if o.ID == "" {
		return sdk.MandateObservation{}, sdk.ProtocolError(200, errors.New("razorpay create_mandate: order id missing"))
	}
	return a.registration(ctx, conn, o, cu.ID, sdk.SourceSyncResponse)
}

// registration is a mandate whose customer still has to approve.
func (a *Adapter) registration(ctx context.Context, conn sdk.Connection, o order, customerID string, src sdk.ObservationSource) (sdk.MandateObservation, error) {
	keyID, err := sdk.GetString(ctx, conn.Credentials, credKeyID)
	if err != nil {
		return sdk.MandateObservation{}, credentialError(credKeyID)
	}
	opts := checkoutOptions(conn, keyID, o, map[string]string{noteRef: o.Receipt}, sdk.PaymentMethod{}, "", time.Time{})
	opts["customer_id"], opts["recurring"] = customerID, true
	return sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, ProviderCustomerID: customerID, ProviderStatusRaw: "order:" + o.Status,
		NextAction: handoff(opts), Source: src, ObservedAt: conn.Now()}, nil
}

// registered reports what a registration payment says about its mandate. A failed try says
// nothing: the customer can try again.
func registered(p payment, src sdk.ObservationSource, at time.Time) (sdk.MandateObservation, bool) {
	paid := p.Status == "authorized" || p.Status == "captured" || p.Status == "refunded" || p.ErrorReason == reasonDummyPayment
	return sdk.MandateObservation{State: sdk.MandatePendingConfirmation, ProviderMandateID: p.TokenID, ProviderCustomerID: p.CustomerID,
		ProviderStatusRaw: "payment:" + p.Status, Source: src, ObservedAt: at}, paid
}

// GetMandate reads the token, or finds it through the registration order.
func (a *Adapter) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	now := conn.Now()
	if ref.ProviderMandateID != "" && ref.ProviderCustomerID != "" {
		t, found, err := a.findToken(ctx, conn, ref.ProviderCustomerID, ref.ProviderMandateID)
		if err != nil {
			return sdk.MandateObservation{}, err
		}
		if found {
			return t.observation(sdk.SourceStatusInquiry, now), nil
		}
	}
	if ref.ProviderReference == "" {
		return sdk.MandateObservation{}, badRequest("mandate ref has no reference")
	}
	o, ok, err := a.findOrderByReceipt(ctx, conn, ref.ProviderReference)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if !ok {
		return sdk.MandateObservation{NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	payments, err := a.orderPayments(ctx, conn, o.ID)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	for _, p := range payments {
		obs, paid := registered(p, sdk.SourceStatusInquiry, now)
		if !paid {
			continue
		}
		if ref.ProviderMandateID == "" && p.TokenID != "" && p.CustomerID != "" {
			t, found, err := a.findToken(ctx, conn, p.CustomerID, p.TokenID)
			if err != nil {
				return sdk.MandateObservation{}, err
			}
			if found {
				obs := t.observation(sdk.SourceStatusInquiry, now)
				obs.ProviderCustomerID = p.CustomerID
				return obs, nil
			}
		}
		if age := now.Sub(unixTime(p.CreatedAt)); p.TokenID != "" && age >= tokenFallbackStart {
			obs.State = ""
			if age < tokenFallbackEnd {
				obs.State = sdk.MandateActive
			}
		}
		return obs, nil
	}
	if o.Status == "paid" { // the payment is not listed yet
		return sdk.MandateObservation{State: sdk.MandatePendingConfirmation, ProviderStatusRaw: "order:paid", Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	if now.Sub(unixTime(o.CreatedAt)) > registrationTTL {
		return sdk.MandateObservation{State: sdk.MandateExpired, ProviderStatusRaw: "order:" + o.Status, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	customerID := notesMap(o.Notes)[noteCustomer]
	if customerID == "" {
		return sdk.MandateObservation{ProviderStatusRaw: "order:" + o.Status, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	return a.registration(ctx, conn, o, customerID, sdk.SourceStatusInquiry)
}

// findToken looks a token up in the customer's list: UPI tokens have no endpoint of their own.
// Razorpay leaves out expired tokens, and all UPI tokens without `save_vpa`.
func (a *Adapter) findToken(ctx context.Context, conn sdk.Connection, customerID, tokenID string) (token, bool, error) {
	var c collection
	if err := a.call(ctx, conn, "get_mandate", "GET", "/v1/customers/"+url.PathEscape(customerID)+"/tokens", nil, nil, nil, &c); err != nil {
		if isNotFound(err) {
			return token{}, false, nil
		}
		return token{}, false, err
	}
	tokens, err := decodeItems[token](&c)
	if err != nil {
		return token{}, false, sdk.ProtocolError(200, fmt.Errorf("razorpay get_mandate: decode tokens: %w", err))
	}
	for _, t := range tokens {
		if t.ID == tokenID {
			return t, true, nil
		}
	}
	return token{}, false, nil
}

// RevokeMandate cancels a UPI mandate (confirmed later by token.cancelled) or deletes a card token.
func (a *Adapter) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	if ref.ProviderMandateID == "" || ref.ProviderCustomerID == "" {
		return sdk.MandateObservation{}, badRequest("the mandate has no token")
	}
	path := "/v1/customers/" + url.PathEscape(ref.ProviderCustomerID) + "/tokens/" + url.PathEscape(ref.ProviderMandateID)
	obs := sdk.MandateObservation{Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}
	if ref.Method == sdk.MethodCard {
		var r struct {
			Deleted bool `json:"deleted"`
		}
		err := a.call(ctx, conn, "revoke_mandate", "DELETE", path, nil, nil, nil, &r)
		if err != nil && !isNotFound(err) {
			return sdk.MandateObservation{}, err
		}
		if err == nil && !r.Deleted {
			return sdk.MandateObservation{}, sdk.ProtocolError(200, errors.New("razorpay revoke_mandate: the token was not deleted"))
		}
		obs.State, obs.ProviderStatusRaw = sdk.MandateRevoked, "token:deleted"
		return obs, nil
	}
	var r struct {
		Status string `json:"status"`
	}
	if err := a.call(ctx, conn, "revoke_mandate", "PUT", path+"/cancel", nil, nil, nil, &r); err != nil {
		return sdk.MandateObservation{}, err
	}
	if r.Status == "cancelled" {
		obs.State = sdk.MandateRevoked
	}
	obs.ProviderStatusRaw = "token:" + r.Status
	return obs, nil
}

type recurringBody struct {
	Email       string            `json:"email"`
	Contact     string            `json:"contact"`
	Amount      int64             `json:"amount"`
	Currency    string            `json:"currency"`
	OrderID     string            `json:"order_id"`
	CustomerID  string            `json:"customer_id"`
	Token       string            `json:"token"`
	Recurring   bool              `json:"recurring"`
	Method      string            `json:"method"`
	Description string            `json:"description,omitempty"`
	Notes       map[string]string `json:"notes,omitempty"`
}

// ExecuteMandate creates the order and the recurring payment of one debit. The order is
// idempotent (unique_receipt), the payment is not: an order somebody already tried is left to
// status inquiry.
func (a *Adapter) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.Mandate.ProviderMandateID == "" || req.Mandate.ProviderCustomerID == "" {
		return sdk.PaymentObservation{}, badRequest("the mandate has no token")
	}
	if req.Customer == nil || req.Customer.Email == "" || req.Customer.Phone == "" {
		return sdk.PaymentObservation{}, badRequest("a debit needs the customer's e-mail address and phone number")
	}
	notes := orderNotes(req.ProviderReference, req.AttemptID, sdk.CaptureAutomatic, nil)
	var o order
	if err := a.call(ctx, conn, "execute_mandate", "POST", "/v1/orders", nil, mandateOrderBody{Amount: req.Amount.Amount, Currency: req.Amount.Currency,
		Receipt: req.ProviderReference, UniqueReceipt: true, PaymentCapture: true, Notes: notes}, nil, &o); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if o.ID == "" || o.Amount != req.Amount.Amount || o.Currency != req.Amount.Currency {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("razorpay execute_mandate: unexpected order"))
	}
	obs := sdk.PaymentObservation{State: sdk.AttemptProcessing, ProviderOrderID: o.ID, ProviderStatusRaw: "order:" + o.Status,
		Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}
	if o.Status != "created" || o.Attempts > 0 {
		return obs, nil
	}
	var r struct {
		PaymentID string `json:"razorpay_payment_id"`
	}
	if err := a.call(ctx, conn, "execute_mandate", "POST", "/v1/payments/create/recurring", nil, recurringBody{Email: req.Customer.Email,
		Contact: req.Customer.Phone, Amount: o.Amount, Currency: o.Currency, OrderID: o.ID, CustomerID: req.Mandate.ProviderCustomerID,
		Token: req.Mandate.ProviderMandateID, Recurring: true, Method: string(req.Mandate.Method),
		Description: upiDescription(req.Description), Notes: notes}, nil, &r); err != nil {
		if f := declineOf(err); f != nil {
			f.Message = "Razorpay refused the debit"
			obs.State, obs.Failure = sdk.AttemptFailed, f
			return obs, nil
		}
		return sdk.PaymentObservation{}, err
	}
	obs.ProviderPaymentID = r.PaymentID
	return obs, nil
}

// debitObservation is the state of a debit: there is nothing for the customer to open, so an
// order or payment that is only "created" is on its way.
func debitObservation(o order, payments []payment, now time.Time) sdk.PaymentObservation {
	obs := orderObservation(o, payments, sdk.SourceStatusInquiry, now)
	if obs.State != sdk.AttemptRequiresAction {
		return obs
	}
	obs.State = sdk.AttemptProcessing
	if len(payments) == 0 && now.Sub(unixTime(o.CreatedAt)) > debitStartTTL {
		obs.State = sdk.AttemptFailed
		obs.Failure = sdk.NewFailure(sdk.FailProviderUnavailable, "debit_not_started", "Razorpay did not receive the debit")
	}
	return obs
}

// noAuthLimit is the largest debit without the customer's approval, in paise.
func noAuthLimit(conn sdk.Connection) int64 {
	n, err := strconv.ParseInt(conn.Setting("mandate_debit_limit", ""), 10, 64)
	if err != nil || n <= 0 || n > 1_000_000 {
		n = 15_000
	}
	return n * 100
}

func mandateCaps(conn sdk.Connection) *sdk.MandateCaps {
	return &sdk.MandateCaps{
		Methods: []sdk.MethodType{sdk.MethodUPI, sdk.MethodCard},
		Frequencies: map[sdk.MethodType][]string{
			sdk.MethodCard: {"weekly", "monthly", "yearly", "as_presented"},
		},
		Currencies:      map[sdk.MethodType][]string{sdk.MethodUPI: {"INR"}, sdk.MethodCard: {"INR"}},
		NeedsContact:    true,
		MaxAmountNoAuth: map[string]int64{"INR": noAuthLimit(conn)},
		DebitWindow:     7 * 24 * time.Hour,
	}
}
