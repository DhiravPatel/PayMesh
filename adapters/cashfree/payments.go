package cashfree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// orderIDRe is the documented order_id constraint: 3–45 chars of letters, digits, '_' and '-'
// [Verified 2026-12].
var orderIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,45}$`)

// customerIDRe: customer_id must be 3–50 alphanumeric characters [Verified 2026-12].
var customerIDRe = regexp.MustCompile(`^[A-Za-z0-9]{3,50}$`)

type customerDetails struct {
	CustomerID    string `json:"customer_id"`
	CustomerPhone string `json:"customer_phone"`
	CustomerEmail string `json:"customer_email,omitempty"`
	CustomerName  string `json:"customer_name,omitempty"`
}

type orderMeta struct {
	ReturnURL      string `json:"return_url,omitempty"`
	NotifyURL      string `json:"notify_url,omitempty"`
	PaymentMethods string `json:"payment_methods,omitempty"`
}

type createOrderBody struct {
	OrderID         string            `json:"order_id"`
	OrderAmount     json.Number       `json:"order_amount"`
	OrderCurrency   string            `json:"order_currency"`
	CustomerDetails customerDetails   `json:"customer_details"`
	OrderMeta       orderMeta         `json:"order_meta"`
	OrderExpiryTime string            `json:"order_expiry_time,omitempty"`
	OrderNote       string            `json:"order_note,omitempty"`
	OrderTags       map[string]string `json:"order_tags,omitempty"`
}

// paymentMethodFilters maps the normalized method to order_meta.payment_methods, which limits
// the methods Cashfree checkout offers [Verified 2026-12 option names; "app" for wallets and
// the EMI variants Unverified].
var paymentMethodFilters = map[sdk.MethodType]string{
	sdk.MethodUPI:          "upi",
	sdk.MethodCard:         "cc,dc",
	sdk.MethodNetbanking:   "nb",
	sdk.MethodWallet:       "app",
	sdk.MethodEMI:          "cardlessemi,ccemi,dcemi",
	sdk.MethodPaylater:     "paylater",
	sdk.MethodBankTransfer: "banktransfer",
}

func validateMoney(m sdk.Money) error {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return badRequest("%v", err)
	}
	if !sdk.ValidCurrency(m.Currency) {
		return badRequest("unsupported currency %q", m.Currency)
	}
	return nil
}

func validateOrderID(ref string) error {
	if !orderIDRe.MatchString(ref) {
		return badRequest("provider reference must match %s", orderIDRe)
	}
	return nil
}

func customerID(c *sdk.Customer, ref string) string {
	if c != nil {
		id := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return -1
		}, c.ID)
		if customerIDRe.MatchString(id) {
			return id
		}
	}
	h := sha256.Sum256([]byte(ref))
	return "pm" + hex.EncodeToString(h[:12])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// CreatePayment creates an order (order_id = ProviderReference) and returns the next action.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateOrderID(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	phone := ""
	if req.Customer != nil {
		phone = req.Customer.Phone
	}
	if phone == "" {
		phone = conn.Setting("default_customer_phone", "")
	}
	if phone == "" {
		return sdk.PaymentObservation{}, badRequest("customer_phone is required by Cashfree (set default_customer_phone)")
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("%v", err)
	}
	body := createOrderBody{
		OrderID:       req.ProviderReference,
		OrderAmount:   json.Number(amount),
		OrderCurrency: req.Amount.Currency,
		CustomerDetails: customerDetails{
			CustomerID:    customerID(req.Customer, req.ProviderReference),
			CustomerPhone: phone,
		},
		OrderMeta: orderMeta{
			ReturnURL:      truncate(req.ReturnURL, 250),
			PaymentMethods: paymentMethodFilters[req.Method.Type],
		},
		OrderNote: truncate(req.Description, 200),
	}
	if req.Customer != nil {
		body.CustomerDetails.CustomerEmail = req.Customer.Email
		body.CustomerDetails.CustomerName = req.Customer.Name
	}
	notify := req.NotifyURL
	if notify == "" {
		notify = conn.NotifyURL
	}
	if strings.HasPrefix(notify, "https://") && len(notify) <= 250 { // must be HTTPS, ≤ 250 [Verified 2026-12]
		body.OrderMeta.NotifyURL = notify
	}
	if !req.ExpiresAt.IsZero() {
		body.OrderExpiryTime = req.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if req.AttemptID != "" {
		body.OrderTags = map[string]string{"paymesh_attempt": req.AttemptID}
	}
	key := req.IdempotencyKey
	if key == "" {
		key = req.OperationID
	}
	headers := map[string]string{"x-idempotency-key": idempotencyKey("create_payment", key, req.ProviderReference)}

	var o order
	if err := a.call(ctx, conn, "create_payment", "POST", "/orders", body, headers, &o); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if o.PaymentSessionID == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("cashfree create_payment: payment_session_id missing"))
	}
	obs := sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderOrderID:   string(o.CFOrderID),
		ProviderStatusRaw: "order:" + o.OrderStatus,
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        conn.Now(),
	}
	if st, ok := orderStatusMap.Lookup(o.OrderStatus); ok && st != sdk.AttemptRequiresAction {
		// Not a fresh ACTIVE order: do not hand off again; status inquiry decides.
		obs.State = sdk.AttemptProcessing
		return obs, nil
	}
	obs.NextAction = nextAction(conn, o.PaymentSessionID)
	return obs, nil
}

// nextAction builds the client handoff. Cashfree documents no plain hosted-checkout URL: its
// hosted (redirect) checkout is opened by the JS SDK with redirectTarget "_self". A redirect is
// emitted only when the connection configures hosted_checkout_url.
func nextAction(conn sdk.Connection, sessionID string) *sdk.NextAction {
	mode := "sandbox"
	if conn.Environment == sdk.EnvLive {
		mode = "production"
	}
	payload := map[string]any{"payment_session_id": sessionID, "mode": mode}
	if conn.Setting("payment_session_mode", "hosted") == "hosted" {
		if tmpl := conn.Setting("hosted_checkout_url", ""); strings.Contains(tmpl, "{payment_session_id}") {
			u := strings.ReplaceAll(tmpl, "{payment_session_id}", url.QueryEscape(sessionID))
			return &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: u, Method: "GET"}}
		}
		payload["redirect_target"] = "_self"
	}
	return &sdk.NextAction{Type: sdk.NextActionSDKHandoff,
		SDKHandoff: &sdk.SDKHandoffAction{Provider: Code, ClientPayload: payload}}
}

// GetPayment fetches the order by our order_id (= ProviderReference) and its payments.
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	now := conn.Now()
	if ref.ProviderReference == "" {
		return sdk.PaymentObservation{}, badRequest("payment ref has no provider reference")
	}
	path := "/orders/" + url.PathEscape(ref.ProviderReference)
	var o order
	err := a.call(ctx, conn, "get_payment", "GET", path, nil, nil, &o)
	if isNotFound(err) {
		return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	var payments []payment
	if err := a.call(ctx, conn, "get_payment", "GET", path+"/payments", nil, nil, &payments); err != nil {
		return sdk.PaymentObservation{}, err
	}
	return orderObservation(o, payments, sdk.SourceStatusInquiry, now)
}

// CancelPending terminates an ACTIVE order so a late payment cannot succeed
// (PATCH /orders/{order_id} {"order_status":"TERMINATED"}) [Unverified].
func (a *Adapter) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if ref.ProviderReference == "" {
		return sdk.PaymentObservation{}, badRequest("payment ref has no provider reference")
	}
	var o order
	err := a.call(ctx, conn, "cancel_pending", "PATCH", "/orders/"+url.PathEscape(ref.ProviderReference),
		map[string]string{"order_status": "TERMINATED"}, nil, &o)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	// The returned order is mapped as-is: TERMINATED → cancelled, TERMINATION_REQUESTED →
	// processing, PAID → succeeded (the payment won the race), still ACTIVE → requires_action.
	return orderObservation(o, nil, sdk.SourceSyncResponse, conn.Now())
}

func refundPath(orderID string) string {
	return fmt.Sprintf("/orders/%s/refunds", url.PathEscape(orderID))
}
