package razorpay

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Note keys PayMesh writes on orders and (through Checkout / S2S) payments, so webhook
// payment entities can be correlated with our reference without another API call.
const (
	noteRef     = "paymesh_ref"
	noteAttempt = "paymesh_attempt"
	maxNotes    = 15  // [Verified 2026-12]
	maxNoteLen  = 256 // [Verified 2026-12]
	maxReceipt  = 40  // [Verified 2026-12]
)

type createOrderBody struct {
	Amount         int64             `json:"amount"`
	Currency       string            `json:"currency"`
	Receipt        string            `json:"receipt"`
	Notes          map[string]string `json:"notes,omitempty"`
	PaymentCapture *bool             `json:"payment_capture,omitempty"` // [Unverified] see README
}

// s2sUPIBody is the S2S UPI create-payment request [Unverified].
type s2sUPIBody struct {
	Amount      int64             `json:"amount"`
	Currency    string            `json:"currency"`
	OrderID     string            `json:"order_id"`
	Email       string            `json:"email"`
	Contact     string            `json:"contact"`
	Method      string            `json:"method"`
	IP          string            `json:"ip,omitempty"`
	UserAgent   string            `json:"user_agent,omitempty"`
	Referer     string            `json:"referer,omitempty"`
	Description string            `json:"description,omitempty"`
	CallbackURL string            `json:"callback_url,omitempty"`
	Notes       map[string]string `json:"notes,omitempty"`
	UPI         s2sUPI            `json:"upi"`
}

type s2sUPI struct {
	Flow       string `json:"flow"`
	VPA        string `json:"vpa,omitempty"`
	ExpiryTime int    `json:"expiry_time,omitempty"` // minutes, collect only
}

type s2sUPIResponse struct {
	PaymentID string `json:"razorpay_payment_id"`
	Link      string `json:"link"`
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

func validateReference(ref string) error {
	if ref == "" || len(ref) > maxReceipt {
		return badRequest("provider reference must be 1..%d characters", maxReceipt)
	}
	for i := 0; i < len(ref); i++ {
		if ref[i] < 0x20 || ref[i] > 0x7e { // receipt must be ASCII [Verified 2026-12]
			return badRequest("provider reference must be printable ASCII")
		}
	}
	return nil
}

func orderNotes(ref, attempt string, meta map[string]string) map[string]string {
	notes := map[string]string{noteRef: ref}
	if attempt != "" && attempt != ref {
		notes[noteAttempt] = attempt
	}
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(notes) >= maxNotes {
			break
		}
		if _, taken := notes[k]; taken {
			continue
		}
		notes[k] = truncate(meta[k], maxNoteLen)
	}
	return notes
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

// CreatePayment creates an order (receipt = ProviderReference) and returns the next action.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	s2s := req.Method.Type == sdk.MethodUPI && conn.Setting("upi_s2s", "false") == "true"
	flow := req.Method.Flow()
	if s2s && flow != "intent" && flow != "collect" {
		s2s = false // QR is rendered by Checkout
	}
	if s2s {
		if req.Customer == nil || req.Customer.Email == "" || req.Customer.Phone == "" {
			return sdk.PaymentObservation{}, badRequest("S2S UPI requires customer email and phone")
		}
		if flow == "collect" && (req.Method.UPI == nil || req.Method.UPI.VPA == "") {
			return sdk.PaymentObservation{}, badRequest("UPI collect requires a VPA")
		}
	}
	keyID, err := sdk.GetString(ctx, conn.Credentials, credKeyID)
	if err != nil {
		return sdk.PaymentObservation{}, credentialError(credKeyID)
	}

	notes := orderNotes(req.ProviderReference, req.AttemptID, req.Metadata)
	capture := req.CaptureMethod != sdk.CaptureManual
	body := createOrderBody{
		Amount: req.Amount.Amount, Currency: req.Amount.Currency, Receipt: req.ProviderReference,
		Notes: notes, PaymentCapture: &capture,
	}
	var o order
	if err := a.call(ctx, conn, "create_payment", "POST", "/v1/orders", nil, body, nil, &o); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if o.ID == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("razorpay create_payment: order id missing"))
	}
	now := conn.Now()
	obs := sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderOrderID:   o.ID,
		ProviderStatusRaw: "order:" + o.Status,
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        now,
	}
	if st, ok := orderStatusMap.Lookup(o.Status); ok && st != sdk.AttemptRequiresAction {
		// A freshly created order is "created"; anything else means the receipt collided with
		// an existing order. Do not hand off again; let status inquiry decide.
		obs.State = sdk.AttemptProcessing
		return obs, nil
	}

	if s2s {
		return a.createS2SUPI(ctx, conn, req, o, notes, obs)
	}

	payload := map[string]any{
		"key_id":   keyID, // public key id; never the secret (REQ-NA-001)
		"order_id": o.ID,
		"amount":   o.Amount,
		"currency": o.Currency,
		"notes":    map[string]string{noteRef: req.ProviderReference},
	}
	if m := checkoutMethod(req.Method.Type); m != "" {
		payload["method"] = m
	}
	if req.ReturnURL != "" {
		payload["callback_url"] = req.ReturnURL
	}
	if name := conn.Setting("checkout_name", ""); name != "" {
		payload["name"] = name
	}
	if req.Description != "" {
		payload["description"] = truncate(req.Description, 255)
	}
	obs.NextAction = &sdk.NextAction{
		Type:       sdk.NextActionSDKHandoff,
		SDKHandoff: &sdk.SDKHandoffAction{Provider: Code, ClientPayload: payload},
	}
	return obs, nil
}

// checkoutMethod maps the normalized method type to the Razorpay Checkout method hint.
var checkoutMethods = map[sdk.MethodType]string{
	sdk.MethodUPI: "upi", sdk.MethodCard: "card", sdk.MethodNetbanking: "netbanking",
	sdk.MethodWallet: "wallet", sdk.MethodEMI: "emi", sdk.MethodPaylater: "paylater",
}

func checkoutMethod(t sdk.MethodType) string { return checkoutMethods[t] }

func (a *Adapter) createS2SUPI(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest, o order,
	notes map[string]string, obs sdk.PaymentObservation) (sdk.PaymentObservation, error) {
	flow := req.Method.Flow()
	b := s2sUPIBody{
		Amount: o.Amount, Currency: o.Currency, OrderID: o.ID,
		Email: req.Customer.Email, Contact: req.Customer.Phone, Method: "upi",
		Description: truncate(req.Description, 255), CallbackURL: req.ReturnURL, Notes: notes,
		UPI: s2sUPI{Flow: flow},
	}
	if req.BrowserInfo != nil {
		b.IP, b.UserAgent = req.BrowserInfo.IP, req.BrowserInfo.UserAgent
	}
	if flow == "collect" {
		b.UPI.VPA = req.Method.UPI.VPA
		if !req.ExpiresAt.IsZero() {
			if mins := int(req.ExpiresAt.Sub(conn.Now()).Minutes()); mins > 0 {
				b.UPI.ExpiryTime = mins
			}
		}
	}
	var r s2sUPIResponse
	if err := a.call(ctx, conn, "create_payment", "POST", "/v1/payments/create/upi", nil, b, nil, &r); err != nil {
		// The order exists but carries no money; a lost S2S response is resolved by status
		// inquiry on the order (which the core can find by receipt).
		return sdk.PaymentObservation{}, err
	}
	obs.ProviderPaymentID = r.PaymentID
	switch flow {
	case "intent":
		if r.Link == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("razorpay create_payment: intent link missing"))
		}
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionUPIIntent, UPIIntent: &sdk.UPIIntentAction{IntentURL: r.Link}}
	case "collect":
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionUPICollectPending,
			UPICollectPending: &sdk.UPICollectAction{VPAMasked: sdk.MaskVPA(req.Method.UPI.VPA), ExpiresAt: req.ExpiresAt}}
	}
	return obs, nil
}

// GetPayment resolves the attempt: by payment ID, by order ID, or — when the create response
// was lost — by receipt (our reference).
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	now := conn.Now()
	orderID := ref.ProviderOrderID
	if orderID == "" && ref.ProviderPaymentID != "" {
		var p payment
		err := a.call(ctx, conn, "get_payment", "GET", "/v1/payments/"+url.PathEscape(ref.ProviderPaymentID), nil, nil, nil, &p)
		if isNotFound(err) {
			return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
		}
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
		if p.OrderID == "" {
			return paymentObservation(p, sdk.SourceStatusInquiry, now), nil
		}
		orderID = p.OrderID
	}
	var o order
	if orderID == "" {
		if ref.ProviderReference == "" {
			return sdk.PaymentObservation{}, badRequest("payment ref has no reference or provider id")
		}
		found, ok, err := a.findOrderByReceipt(ctx, conn, ref.ProviderReference)
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
		if !ok {
			return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
		}
		o = found
	} else {
		err := a.call(ctx, conn, "get_payment", "GET", "/v1/orders/"+url.PathEscape(orderID), nil, nil, nil, &o)
		if isNotFound(err) {
			return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
		}
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
	}
	payments, err := a.orderPayments(ctx, conn, o.ID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return orderObservation(o, payments, sdk.SourceStatusInquiry, now), nil
}

func (a *Adapter) findOrderByReceipt(ctx context.Context, conn sdk.Connection, receipt string) (order, bool, error) {
	var c collection
	if err := a.call(ctx, conn, "get_payment", "GET", "/v1/orders", map[string]string{"receipt": receipt, "count": "10"}, nil, nil, &c); err != nil {
		return order{}, false, err
	}
	orders, err := decodeItems[order](&c)
	if err != nil {
		return order{}, false, sdk.ProtocolError(200, fmt.Errorf("razorpay get_payment: decode orders: %w", err))
	}
	for _, o := range orders {
		if o.Receipt == receipt { // defensive: never trust a filter we cannot see
			return o, true, nil
		}
	}
	return order{}, false, nil
}

func (a *Adapter) orderPayments(ctx context.Context, conn sdk.Connection, orderID string) ([]payment, error) {
	var c collection
	if err := a.call(ctx, conn, "get_payment", "GET", "/v1/orders/"+url.PathEscape(orderID)+"/payments", nil, nil, nil, &c); err != nil {
		return nil, err
	}
	ps, err := decodeItems[payment](&c)
	if err != nil {
		return nil, sdk.ProtocolError(200, fmt.Errorf("razorpay get_payment: decode payments: %w", err))
	}
	return ps, nil
}

type captureBody struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// Capture captures an authorized payment. Razorpay requires the full authorized amount.
func (a *Adapter) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	pid := req.Payment.ProviderPaymentID
	if pid == "" {
		cur, err := a.GetPayment(ctx, conn, req.Payment)
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
		if cur.State != sdk.AttemptAuthorized || cur.ProviderPaymentID == "" {
			return sdk.PaymentObservation{}, badRequest("no authorized payment to capture (state %s)", cur.State)
		}
		pid = cur.ProviderPaymentID
	}
	if req.Payment.Amount.Amount > 0 && req.Amount.Amount != req.Payment.Amount.Amount {
		return sdk.PaymentObservation{}, &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo,
			NotProcessed: true, Err: errors.New("razorpay: partial capture is not supported")}
	}
	var p payment
	err := a.call(ctx, conn, "capture", "POST", "/v1/payments/"+url.PathEscape(pid)+"/capture", nil,
		captureBody{Amount: req.Amount.Amount, Currency: req.Amount.Currency}, nil, &p)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return paymentObservation(p, sdk.SourceSyncResponse, conn.Now()), nil
}

func itoa(n int) string { return strconv.Itoa(n) }
