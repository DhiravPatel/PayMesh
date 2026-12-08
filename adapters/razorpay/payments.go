package razorpay

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Note keys PayMesh writes on orders and (through Checkout / S2S) payments, so webhook
// payment entities can be correlated with our reference without another API call.
const (
	noteRef     = "paymesh_ref"
	noteAttempt = "paymesh_attempt"
	// noteCapture is "automatic" on payments Razorpay captures by itself: their `authorized`
	// status is a step on the way, not something the merchant can act on (see payment.state).
	noteCapture = "paymesh_capture"
	maxNotes    = 15  // [Verified 2026-12]
	maxNoteLen  = 256 // [Verified 2026-12]
	maxReceipt  = 40  // [Verified 2026-12]
)

// captureWindow is how long an authorized payment can be captured before Razorpay refunds it.
// The capture settings API allows 5 days, the dashboard page 3: the adapter uses 3.
const captureWindow = 72 * time.Hour

type createOrderBody struct {
	Amount   int64             `json:"amount"`
	Currency string            `json:"currency"`
	Receipt  string            `json:"receipt"`
	Notes    map[string]string `json:"notes,omitempty"`
	// UniqueReceipt makes the create idempotent: a receipt already used returns the existing
	// order. Without it Razorpay accepts the same receipt again [Verified 2026-12-08:
	// https://razorpay.com/docs/payments/payment-gateway/s2s-integration/test-s2s/orders, ORD-05].
	UniqueReceipt bool         `json:"unique_receipt"`
	Payment       orderCapture `json:"payment"`
}

// orderCapture overrides the account's capture settings for one order [Verified 2026-12-08:
// https://razorpay.com/docs/payments/payments/capture-settings/api].
type orderCapture struct {
	Capture string         `json:"capture"` // automatic | manual
	Options captureOptions `json:"capture_options"`
}

type captureOptions struct {
	AutomaticExpiry int    `json:"automatic_expiry_period,omitempty"` // minutes; only with automatic
	ManualExpiry    int    `json:"manual_expiry_period"`              // minutes
	RefundSpeed     string `json:"refund_speed"`
}

func captureSettings(m sdk.CaptureMethod) orderCapture {
	mins := int(captureWindow / time.Minute)
	if m == sdk.CaptureManual {
		return orderCapture{Capture: "manual", Options: captureOptions{ManualExpiry: mins, RefundSpeed: "normal"}}
	}
	return orderCapture{Capture: "automatic", Options: captureOptions{AutomaticExpiry: mins, ManualExpiry: mins, RefundSpeed: "normal"}}
}

// s2sUPIBody is the S2S UPI create-payment request [Verified 2026-12-08:
// https://razorpay.com/docs/payments/payment-gateway/s2s-integration/payment-methods/upi/intent].
// E-mail, contact, IP, user agent and referer are required.
type s2sUPIBody struct {
	Amount      int64             `json:"amount"`
	Currency    string            `json:"currency"`
	OrderID     string            `json:"order_id"`
	Email       string            `json:"email"`
	Contact     string            `json:"contact"`
	Method      string            `json:"method"`
	IP          string            `json:"ip"`
	UserAgent   string            `json:"user_agent"`
	Referer     string            `json:"referer"`
	Description string            `json:"description,omitempty"`
	Notes       map[string]string `json:"notes,omitempty"`
	UPI         s2sUPI            `json:"upi"`
}

type s2sUPI struct {
	Flow       string `json:"flow"`
	VPA        string `json:"vpa,omitempty"`
	ExpiryTime int    `json:"expiry_time,omitempty"` // minutes, 5 to 5760; default 10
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

func orderNotes(ref, attempt string, capture sdk.CaptureMethod, meta map[string]string) map[string]string {
	notes := map[string]string{noteRef: ref}
	if attempt != "" && attempt != ref {
		notes[noteAttempt] = attempt
	}
	if capture != sdk.CaptureManual {
		notes[noteCapture] = string(sdk.CaptureAutomatic)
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
		key, val := noteText(k), noteText(meta[k])
		if _, taken := notes[key]; taken || key == "" || val == "" {
			continue
		}
		notes[key] = val
	}
	return notes
}

// noteText makes text safe for notes: Razorpay rejects the whole order when a note holds an
// emoji or a script tag, and merchant metadata must not lose a sale.
func noteText(s string) string {
	if strings.Contains(strings.ToLower(s), "<script") {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r > 0xFFFF || r == utf8.RuneError || unicode.Is(unicode.So, r) || r == 0x200D || r == 0xFE0F {
			return -1
		}
		return r
	}, s)
	return truncate(strings.TrimSpace(s), maxNoteLen)
}

// upiDescription keeps the text of a UPI payment under 50 characters without special characters.
func upiDescription(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return r > 0x7e || (!unicode.IsLetter(r) && !unicode.IsDigit(r))
	}), " ")
	return strings.TrimSpace(truncate(s, 49))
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
// The order request depends only on the stored payment, so a resend sends the same bytes.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	s2s, err := useS2S(conn, req)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	keyID, err := sdk.GetString(ctx, conn.Credentials, credKeyID)
	if err != nil {
		return sdk.PaymentObservation{}, credentialError(credKeyID)
	}

	notes := orderNotes(req.ProviderReference, req.AttemptID, req.CaptureMethod, req.Metadata)
	body := createOrderBody{
		Amount: req.Amount.Amount, Currency: req.Amount.Currency, Receipt: req.ProviderReference,
		Notes: notes, UniqueReceipt: true, Payment: captureSettings(req.CaptureMethod),
	}
	var o order
	if err := a.call(ctx, conn, "create_payment", "POST", "/v1/orders", nil, body, nil, &o); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if o.ID == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("razorpay create_payment: order id missing"))
	}
	if o.Amount != req.Amount.Amount || o.Currency != req.Amount.Currency {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("razorpay create_payment: the order has another amount or currency"))
	}
	obs := sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderOrderID:   o.ID,
		ProviderStatusRaw: "order:" + o.Status,
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        conn.Now(),
	}
	if st, ok := orderStatusMap.Lookup(o.Status); !ok || st != sdk.AttemptRequiresAction {
		// A fresh order is "created"; anything else is the existing order of this receipt, and
		// somebody already paid or tried to. Do not hand off again; let status inquiry decide.
		obs.State = sdk.AttemptProcessing
		return obs, nil
	}

	if s2s {
		return a.createS2SUPI(ctx, conn, req, o, notes, obs)
	}
	obs.NextAction = handoff(checkoutOptions(conn, keyID, o, checkoutNotes(notes), req.Method, req.Description, req.ExpiresAt))
	return obs, nil
}

// checkoutNotes are the notes the browser sets on the payment: only PayMesh's own.
func checkoutNotes(notes map[string]string) map[string]string {
	out := map[string]string{noteRef: notes[noteRef]}
	if c := notes[noteCapture]; c != "" {
		out[noteCapture] = c
	}
	return out
}

func handoff(opts map[string]any) *sdk.NextAction {
	return &sdk.NextAction{Type: sdk.NextActionSDKHandoff, SDKHandoff: &sdk.SDKHandoffAction{Provider: Code, ClientPayload: opts}}
}

// useS2S decides whether a UPI payment is created server-to-server. An intent payment without
// the fields Razorpay requires there goes through Checkout instead, which collects them itself;
// collect needs the customer's UPI ID at the API, so it has no such way out.
func useS2S(conn sdk.Connection, req sdk.CreatePaymentRequest) (bool, error) {
	flow := req.Method.Flow()
	if req.Method.Type != sdk.MethodUPI || conn.Setting("upi_s2s", "false") != "true" || (flow != "intent" && flow != "collect") {
		return false, nil // QR is rendered by Checkout
	}
	complete := req.Customer != nil && req.Customer.Email != "" && req.Customer.Phone != "" &&
		req.BrowserInfo != nil && req.BrowserInfo.IP != "" && req.BrowserInfo.UserAgent != "" && referer(req.ReturnURL) != ""
	if flow == "intent" {
		return complete, nil
	}
	if req.Method.UPI == nil || req.Method.UPI.VPA == "" {
		return false, badRequest("UPI collect requires a VPA")
	}
	if !complete {
		return false, badRequest("S2S UPI collect requires the customer's e-mail, phone, IP address and user agent")
	}
	return true, nil
}

// referer is the origin of the PayMesh page the customer pays on.
func referer(returnURL string) string {
	u, err := url.Parse(returnURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/"
}

func (a *Adapter) createS2SUPI(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest, o order,
	notes map[string]string, obs sdk.PaymentObservation) (sdk.PaymentObservation, error) {
	flow := req.Method.Flow()
	b := s2sUPIBody{
		Amount: o.Amount, Currency: o.Currency, OrderID: o.ID,
		Email: req.Customer.Email, Contact: req.Customer.Phone, Method: "upi",
		IP: req.BrowserInfo.IP, UserAgent: req.BrowserInfo.UserAgent, Referer: referer(req.ReturnURL),
		Description: upiDescription(req.Description), Notes: notes,
		UPI: s2sUPI{Flow: flow},
	}
	if flow == "collect" {
		b.UPI.VPA = req.Method.UPI.VPA
	}
	if !req.ExpiresAt.IsZero() {
		b.UPI.ExpiryTime = min(max(int(req.ExpiresAt.Sub(conn.Now()).Minutes()), 5), 5760)
	}
	var r s2sUPIResponse
	if err := a.call(ctx, conn, "create_payment", "POST", "/v1/payments/create/upi", nil, b, nil, &r); err != nil {
		// A refusal with a customer or bank reason (an unknown UPI ID, a limit) is a decline,
		// not a problem of this connection. Otherwise: the order carries no money, and a lost
		// response is resolved by status inquiry, which finds the order by receipt.
		if f := declineOf(err); f != nil {
			obs.State, obs.Failure = sdk.AttemptFailed, f
			return obs, nil
		}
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

// declineOf returns the normalized failure when Razorpay definitely refused a UPI payment for a
// reason on the customer's, the bank's or the risk engine's side, else nil.
func declineOf(err error) *sdk.Failure {
	ae := sdk.AsAdapterError(err)
	if ae == nil || !ae.Definitive() || ae.Class != sdk.ErrBadRequest {
		return nil
	}
	f := mapFailure(payment{Method: "upi", ErrorReason: ae.ProviderCode})
	switch f.Category {
	case sdk.CatDeclined, sdk.CatCustomerAbandoned, sdk.CatAuthenticationFailed, sdk.CatRiskRejected, sdk.CatExpired:
		f.Message = "Razorpay refused the UPI payment"
		return f
	}
	return nil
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
	if ref.Mandate != nil {
		return debitObservation(o, payments, now), nil
	}
	obs := orderObservation(o, payments, sdk.SourceStatusInquiry, now)
	if orderID == "" && o.Status == "created" && len(payments) == 0 {
		// The create response was lost, so nobody saw the next action. The order is still
		// payable: hand it to Checkout now instead of letting the payment expire.
		keyID, err := sdk.GetString(ctx, conn.Credentials, credKeyID)
		if err != nil {
			return sdk.PaymentObservation{}, credentialError(credKeyID)
		}
		notes := notesMap(o.Notes)
		if notes[noteRef] == "" {
			notes = map[string]string{noteRef: o.Receipt}
		}
		obs.NextAction = handoff(checkoutOptions(conn, keyID, o, checkoutNotes(notes), sdk.PaymentMethod{}, "", time.Time{}))
	}
	return obs, nil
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
	// Receipts are unique for orders created with unique_receipt; older ones may repeat. The
	// order somebody paid or tried to pay wins.
	best, rank := order{}, 0
	ranks := map[string]int{"paid": 3, "attempted": 2}
	for _, o := range orders {
		if o.Receipt != receipt { // defensive: never trust a filter we cannot see
			continue
		}
		if r := max(ranks[o.Status], 1); r > rank {
			best, rank = o, r
		}
	}
	return best, rank > 0, nil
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
