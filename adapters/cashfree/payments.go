package cashfree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// orderIDRe is the documented order_id constraint: 3–45 chars of letters, digits, '_' and '-'
// [Verified 2026-12-08].
var orderIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,45}$`)

// customerIDRe: customer_id must be 3–50 alphanumeric characters [Verified 2026-12-08].
var customerIDRe = regexp.MustCompile(`^[A-Za-z0-9]{3,50}$`)

// maxURL is the longest return_url and notify_url [Verified 2026-12-08: OrderMeta].
const maxURL = 250

// fitURL is the return_url Cashfree gets for u. PayMesh's return link carries a signature in its
// query (?rt=…, about 45 characters) that can push a long base URL over maxURL: then the link goes
// without it, and the customer still comes back, to a page that opens for the browser holding its
// cookie. A link too long even so is left out (the page's own polling sees the result).
func fitURL(u string) string {
	if len(u) <= maxURL {
		return u
	}
	if base, _, ok := strings.Cut(u, "?"); ok && len(base) <= maxURL {
		return base
	}
	return ""
}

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
// the methods Cashfree checkout offers [Verified 2026-12-08: option names in OrderMeta of the
// 2023-08-01 spec].
var paymentMethodFilters = map[sdk.MethodType]string{
	sdk.MethodUPI:        "upi",
	sdk.MethodCard:       "cc,dc",
	sdk.MethodNetbanking: "nb",
	sdk.MethodWallet:     "app",
	sdk.MethodEMI:        "cardlessemi,ccemi,dcemi",
	sdk.MethodPaylater:   "paylater",
}

// paymentMethods narrows the filter to the chosen kind of EMI. Cashfree has no order field for
// the EMI bank or tenure in this API version; the customer picks them in the checkout.
func paymentMethods(m sdk.PaymentMethod) string {
	if m.Type == sdk.MethodEMI && m.EMI != nil {
		switch m.EMI.Kind {
		case "card":
			return "ccemi,dcemi"
		case "cardless":
			return "cardlessemi"
		}
	}
	return paymentMethodFilters[m.Type]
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

// text returns s without control characters, cut to limit characters, or "" when fewer than 3 are
// left: Cashfree rejects shorter values, and an optional field must not lose the sale.
func text(s string, limit int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s))
	if r := []rune(s); len(r) > limit {
		s = strings.TrimSpace(string(r[:limit]))
	}
	if utf8.RuneCountInString(s) < 3 {
		return ""
	}
	return s
}

// email returns a plain address Cashfree accepts (3 to 100 characters), else "".
func email(s string) string {
	if a, err := mail.ParseAddress(s); err != nil || a.Address != s || len(s) > 100 {
		return ""
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return ""
		}
	}
	return s
}

// phone returns a customer_phone Cashfree accepts, else "": 10 digits for India, or "+" and the
// full number for other countries [Verified 2026-12-08: CustomerDetails.customer_phone].
func phone(s string) string {
	s = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "").Replace(s)
	digits := strings.TrimPrefix(s, "+")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return ""
	}
	intl := len(digits) < len(s)
	switch {
	case len(digits) == 10 && !intl:
		return digits
	case len(digits) == 12 && strings.HasPrefix(digits, "91"):
		return digits[2:]
	case len(digits) == 11 && !intl && digits[0] == '0':
		return digits[1:]
	case intl && !strings.HasPrefix(digits, "91") && len(digits) >= 8 && len(digits) <= 15:
		return s
	}
	return ""
}

// minOrderAmount is INR 1.00 [Verified 2026-12-08: CreateOrderRequest.order_amount].
const minOrderAmount = 100

// expiryFallback is added to the expiry when Cashfree rejects it. The dashboard accepts 5 minutes
// to 30 days; limits for the API field are not documented.
const expiryFallback = 20 * time.Minute

// CreatePayment creates an order (order_id = ProviderReference) and returns the next action.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	body, err := orderBody(conn, req)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if body.OrderMeta.ReturnURL != req.ReturnURL && a.logger != nil {
		// Not the URL itself: its query is a signature.
		a.logger.WarnContext(ctx, "cashfree return_url too long: shortened or left out", slog.String("provider", Code),
			slog.Int("length", len(req.ReturnURL)), slog.Int("sent_length", len(body.OrderMeta.ReturnURL)), slog.Int("max", maxURL),
			slog.String("attempt_id", req.AttemptID))
	}
	key := req.IdempotencyKey
	if key == "" {
		key = req.OperationID
	}
	create := func(op string) (o order, err error) {
		headers := map[string]string{"x-idempotency-key": idempotencyKey(op, key, req.ProviderReference)}
		err = a.call(ctx, conn, "create_payment", "POST", "/orders", body, headers, &o)
		return o, err
	}
	o, err := create("create_payment")
	var ae *sdk.AdapterError
	if errors.As(err, &ae) && ae.Definitive() && ae.ProviderCode == "order_expiry_time_invalid" && body.OrderExpiryTime != "" {
		// Nothing was created. The new time depends only on the request, so a resend repeats it;
		// the core still closes the payment at its own expiry.
		body.OrderExpiryTime = req.ExpiresAt.Add(expiryFallback).UTC().Format(time.RFC3339)
		o, err = create("create_payment_later_expiry")
	}
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := checkOrder(o, req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	obs := sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderOrderID:   string(o.CFOrderID),
		ProviderStatusRaw: "order:" + o.OrderStatus,
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        conn.Now(),
	}
	if st, ok := orderStatusMap.Lookup(o.OrderStatus); !ok || st != sdk.AttemptRequiresAction {
		// Not a fresh ACTIVE order: do not hand off again; status inquiry decides.
		obs.State = sdk.AttemptProcessing
		return obs, nil
	}
	if o.PaymentSessionID == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("cashfree create_payment: payment_session_id missing"))
	}
	obs.NextAction = nextAction(conn, o.PaymentSessionID)
	return obs, nil
}

// checkOrder refuses to send the customer to an order with another amount.
func checkOrder(o order, want sdk.Money) error {
	if o.OrderAmount == "" || o.OrderCurrency == "" {
		return nil
	}
	if got, err := amountOf(o.OrderAmount, o.OrderCurrency); err != nil || got != want.Amount || o.OrderCurrency != want.Currency {
		return sdk.ProtocolError(200, errors.New("cashfree create_payment: the order has another amount or currency"))
	}
	return nil
}

// orderBody builds the create-order request. It depends only on req and the connection settings:
// a resend with the same idempotency key must carry the same bytes.
func orderBody(conn sdk.Connection, req sdk.CreatePaymentRequest) (createOrderBody, error) {
	if err := validateMoney(req.Amount); err != nil {
		return createOrderBody{}, err
	}
	if req.Amount.Currency == "INR" && req.Amount.Amount < minOrderAmount {
		return createOrderBody{}, badRequest("the smallest Cashfree order is INR 1.00")
	}
	if err := validateOrderID(req.ProviderReference); err != nil {
		return createOrderBody{}, err
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil {
		return createOrderBody{}, badRequest("%v", err)
	}
	cust := customerDetails{CustomerID: customerID(req.Customer, req.ProviderReference)}
	if c := req.Customer; c != nil {
		cust.CustomerPhone, cust.CustomerEmail, cust.CustomerName = phone(c.Phone), email(c.Email), text(c.Name, 100)
	}
	if cust.CustomerPhone == "" {
		cust.CustomerPhone = phone(conn.Setting("default_customer_phone", ""))
	}
	if cust.CustomerPhone == "" {
		return createOrderBody{}, badRequest("Cashfree needs a valid customer phone number (or set default_customer_phone)")
	}
	body := createOrderBody{
		OrderID:         req.ProviderReference,
		OrderAmount:     json.Number(amount),
		OrderCurrency:   req.Amount.Currency,
		CustomerDetails: cust,
		OrderMeta:       orderMeta{PaymentMethods: paymentMethods(req.Method)},
		OrderNote:       text(req.Description, 200),
	}
	if strings.EqualFold(body.OrderNote, "preauth_transaction") { // simulates a pre-authorisation in the sandbox
		body.OrderNote = ""
	}
	body.OrderMeta.ReturnURL = fitURL(req.ReturnURL)
	notify := req.NotifyURL
	if notify == "" {
		notify = conn.NotifyURL
	}
	if strings.HasPrefix(notify, "https://") && len(notify) <= maxURL {
		body.OrderMeta.NotifyURL = notify
	}
	if !req.ExpiresAt.IsZero() {
		body.OrderExpiryTime = req.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if req.AttemptID != "" {
		body.OrderTags = map[string]string{"paymesh_attempt": req.AttemptID}
	}
	return body, nil
}

// nextAction builds the client handoff. Cashfree documents no plain hosted-checkout URL: its
// hosted (redirect) checkout is opened by the JS SDK with redirectTarget "_self". A redirect is
// emitted only when the connection configures hosted_checkout_url on one of Cashfree's hosts
// (CheckHostedCheckoutURL; a stored URL elsewhere is ignored rather than followed).
func nextAction(conn sdk.Connection, sessionID string) *sdk.NextAction {
	mode := "sandbox"
	if conn.Environment == sdk.EnvLive {
		mode = "production"
	}
	payload := map[string]any{"payment_session_id": sessionID, "mode": mode}
	if conn.Setting("payment_session_mode", "hosted") == "hosted" {
		if tmpl := conn.Setting("hosted_checkout_url", ""); CheckHostedCheckoutURL(conn.Environment, tmpl) == nil {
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
	if ref.Mandate != nil {
		return a.getCharge(ctx, conn, ref)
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
	if err := a.call(ctx, conn, "get_payment", "GET", path+"/payments", nil, nil, &payments); err != nil && !isNotFound(err) {
		return sdk.PaymentObservation{}, err
	}
	obs, err := orderObservation(o, payments, sdk.SourceStatusInquiry, now)
	if err == nil && ref.ProviderOrderID == "" && len(payments) == 0 && o.OrderStatus == "ACTIVE" && o.PaymentSessionID != "" {
		// The create response was lost: hand the customer over now.
		obs.NextAction = nextAction(conn, o.PaymentSessionID)
	}
	return obs, err
}

// CancelPending terminates an ACTIVE order so a late payment cannot succeed [Verified 2026-12-08:
// https://www.cashfree.com/docs/api-reference/payments/latest/orders/terminate-order]. Cashfree
// terminates only when no payment is running any more, so the returned order decides: TERMINATED
// is cancelled, TERMINATION_REQUESTED is processing. When the order was paid, has expired or
// refuses the change, the status inquiry gives the answer.
func (a *Adapter) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if ref.ProviderReference == "" {
		return sdk.PaymentObservation{}, badRequest("payment ref has no provider reference")
	}
	if ref.Mandate != nil {
		return a.cancelCharge(ctx, conn, ref)
	}
	var o order
	err := a.call(ctx, conn, "cancel_pending", "PATCH", "/orders/"+url.PathEscape(ref.ProviderReference),
		map[string]string{"order_status": "TERMINATED"}, nil, &o)
	var ae *sdk.AdapterError
	switch refused := errors.As(err, &ae) && ae.Class == sdk.ErrBadRequest && ae.ReachedProvider != sdk.ReachNo; {
	case err != nil && !refused:
		return sdk.PaymentObservation{}, err
	case refused, o.OrderStatus != "TERMINATED" && o.OrderStatus != "TERMINATION_REQUESTED":
		obs, err := a.GetPayment(ctx, conn, ref)
		obs.NextAction = nil // the merchant is cancelling: do not send the customer to pay
		return obs, err
	}
	return orderObservation(o, nil, sdk.SourceSyncResponse, conn.Now())
}

func refundPath(orderID string) string {
	return fmt.Sprintf("/orders/%s/refunds", url.PathEscape(orderID))
}
