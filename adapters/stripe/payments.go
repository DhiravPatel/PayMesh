package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// paymentIntent is the subset of the Stripe PaymentIntent object the adapter reads.
type paymentIntent struct {
	ID               string            `json:"id"`
	Object           string            `json:"object"`
	Status           string            `json:"status"`
	Amount           int64             `json:"amount"`
	AmountCapturable int64             `json:"amount_capturable"`
	AmountReceived   int64             `json:"amount_received"`
	Currency         string            `json:"currency"`
	CaptureMethod    string            `json:"capture_method"`
	ClientSecret     string            `json:"client_secret"`
	Created          int64             `json:"created"`
	Livemode         bool              `json:"livemode"`
	Metadata         map[string]string `json:"metadata"`
	NextAction       *struct {
		Type          string `json:"type"`
		RedirectToURL *struct {
			URL string `json:"url"`
		} `json:"redirect_to_url"`
	} `json:"next_action"`
	LastPaymentError *struct {
		Type        string `json:"type"`
		Code        string `json:"code"`
		DeclineCode string `json:"decline_code"`
		Message     string `json:"message"`
	} `json:"last_payment_error"`
	LatestCharge       json.RawMessage `json:"latest_charge"` // string ID or expanded Charge
	CancellationReason string          `json:"cancellation_reason"`
	SetupFutureUsage   string          `json:"setup_future_usage"`
	PaymentMethod      json.RawMessage `json:"payment_method"`
	Customer           json.RawMessage `json:"customer"`
}

type charge struct {
	ID                   string `json:"id"`
	PaymentMethodDetails *struct {
		Type string      `json:"type"`
		Card *cardDetail `json:"card"`
	} `json:"payment_method_details"`
}

type cardDetail struct {
	Brand       string `json:"brand"`
	Last4       string `json:"last4"`
	ExpMonth    int    `json:"exp_month"`
	ExpYear     int    `json:"exp_year"`
	Country     string `json:"country"`
	Funding     string `json:"funding"`
	Fingerprint string `json:"fingerprint"`
	Network     string `json:"network"`
	Wallet      *struct {
		Type string `json:"type"`
	} `json:"wallet"`
}

type checkoutSession struct {
	ID            string            `json:"id"`
	Object        string            `json:"object"`
	Status        string            `json:"status"`
	PaymentStatus string            `json:"payment_status"`
	URL           string            `json:"url"`
	Metadata      map[string]string `json:"metadata"`
	ClientRefID   string            `json:"client_reference_id"`
	Mode          string            `json:"mode"`
	SetupIntent   json.RawMessage   `json:"setup_intent"` // setup mode: ID or expanded object
	Created       int64             `json:"created"`
	Livemode      bool              `json:"livemode"`
	PaymentIntent json.RawMessage   `json:"payment_intent"` // null, ID or expanded object
}

// CreatePayment implements sdk.Provider.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.ProviderReference == "" || len(req.ProviderReference) > referenceMaxLen {
		return sdk.PaymentObservation{}, badRequest("provider reference empty or longer than %d", referenceMaxLen)
	}
	amount, err := toStripeAmount(req.Amount)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("amount: %v", err)
	}
	form := url.Values{}
	form.Set("amount", strconv.FormatInt(amount, 10))
	form.Set("currency", strings.ToLower(req.Amount.Currency))
	form.Set("capture_method", captureMethod(req.CaptureMethod))
	setMetadata(form, "metadata", req.ProviderReference, req.Metadata)
	if req.Description != "" {
		form.Set("description", truncate(req.Description, 1000))
	}
	form.Add("expand[]", "latest_charge")

	flow := req.Method.Flow()
	switch req.Method.Type {
	case sdk.MethodCard:
		switch flow {
		case "hosted":
			return a.createCheckoutSession(ctx, conn, req, amount, idem)
		case "sdk":
			setMethodType(conn, form, "card", piTypesRemoved)
			setRequestThreeDS(form, req)
			setCardFields(form, "", req)
			if savesMethod(req) {
				return a.createForSDKSaving(ctx, conn, req, form, idem)
			}
			return a.createForSDK(ctx, conn, form, idem, "card", "")
		case "token":
			if !strings.HasPrefix(req.SavedMethodToken, "pm_") {
				return sdk.PaymentObservation{}, badRequest("token flow needs a Stripe PaymentMethod ID")
			}
			if req.ReturnURL == "" && !req.OffSession {
				return sdk.PaymentObservation{}, badRequest("return url required for confirmation")
			}
			setMethodType(conn, form, "card", piTypesRemoved)
			form.Set("payment_method", req.SavedMethodToken)
			form.Set("confirm", "true")
			if req.ReturnURL != "" {
				form.Set("return_url", req.ReturnURL)
			}
			if req.ProviderCustomerID != "" { // a saved card can only be charged with its Customer
				form.Set("customer", req.ProviderCustomerID)
			}
			if req.OffSession {
				// The customer cannot authenticate: an issuer that asks for it declines the payment
				// with authentication_required instead of leaving it in requires_action.
				form.Set("off_session", "true")
			} else {
				setRequestThreeDS(form, req)
			}
			setCardFields(form, "", req)
			return a.createConfirmed(ctx, conn, form, idem)
		}
		return sdk.PaymentObservation{}, unsupported("card flow %q", flow)
	case sdk.MethodWallet:
		w := ""
		if req.Method.Wallet != nil {
			w = req.Method.Wallet.Provider
		}
		if !walletTable[w] {
			return sdk.PaymentObservation{}, unsupported("wallet %q", w)
		}
		setMethodType(conn, form, "card", piTypesRemoved)
		setCardFields(form, "", req)
		return a.createForSDK(ctx, conn, form, idem, "card", w)
	case sdk.MethodInternationalAPM:
		spec, ok := apmTable[flow]
		if !ok {
			return sdk.PaymentObservation{}, unsupported("apm %q", flow)
		}
		if spec.currencies != nil && !contains(spec.currencies, req.Amount.Currency) {
			return sdk.PaymentObservation{}, unsupported("apm %s does not support %s", flow, req.Amount.Currency)
		}
		if req.CaptureMethod == sdk.CaptureManual { // none of these methods can hold funds
			return sdk.PaymentObservation{}, unsupported("apm %s does not support manual capture", flow)
		}
		setMethodType(conn, form, spec.stripeType, piTypesRemoved)
		if s := statementText(req.StatementDescriptor, 5); s != "" {
			form.Set("statement_descriptor", s) // non-card payments only: Stripe refuses it for cards
		}
		return a.createForSDK(ctx, conn, form, idem, spec.stripeType, "")
	}
	return sdk.PaymentObservation{}, unsupported("method %q", req.Method.Type)
}

// setRequestThreeDS maps CreatePaymentRequest.RequestThreeDS (card only) to
// payment_method_options[card][request_three_d_secure], accepted on both PaymentIntent and
// Checkout Session create. We send "any", not "challenge": per Stripe's 3DS docs "any" manually
// requests 3DS with a preference for a frictionless flow, while "challenge" asks for a flow where
// the customer must respond to a prompt. The core requests 3DS only to satisfy an issuer's
// authentication_required soft decline, so any successful authentication (frictionless or
// challenge, the issuer decides either way) is enough and forcing friction would only lower
// conversion. Without the flag Stripe's default ("automatic") applies.
func setRequestThreeDS(form url.Values, req sdk.CreatePaymentRequest) {
	if req.RequestThreeDS && req.Method.Type == sdk.MethodCard {
		form.Set("payment_method_options[card][request_three_d_secure]", "any")
	}
}

// setCardFields sends the optional fields Stripe documents for card payments. A billing address
// has no field of its own: Stripe takes it from the PaymentMethod, which Stripe.js or Checkout
// collects.
func setCardFields(form url.Values, prefix string, req sdk.CreatePaymentRequest) {
	key := func(k string) string {
		if prefix == "" {
			return k
		}
		return prefix + "[" + k + "]"
	}
	if s := statementText(req.StatementDescriptor, 1); s != "" {
		form.Set(key("statement_descriptor_suffix"), s)
	}
	setShipping(form, key("shipping"), req)
}

// createForSDKSaving is createForSDK for a card that is saved: the PaymentIntent needs a
// Customer. A stored Customer that was deleted at Stripe is replaced, under its own idempotency
// keys: the first request was refused, so it created nothing.
func (a *Adapter) createForSDKSaving(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest, form url.Values, idem string) (sdk.PaymentObservation, error) {
	if _, err := publishableKey(ctx, conn); err != nil { // checked before the first call
		return sdk.PaymentObservation{}, err
	}
	form.Set("setup_future_usage", req.SetupFutureUsage)
	step := ":customer"
	if req.ProviderCustomerID != "" {
		form.Set("customer", req.ProviderCustomerID)
		obs, err := a.createForSDK(ctx, conn, form, idem, "card", "")
		if !errors.Is(err, errCustomerGone) {
			return obs, err
		}
		step = ":customer2"
		if idem, err = idempotencyKey(req.OperationID + ":payment2"); err != nil {
			return sdk.PaymentObservation{}, err
		}
	}
	customer, err := a.createCustomer(ctx, conn, req, step)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	form.Set("customer", customer)
	return a.createForSDK(ctx, conn, form, idem, "card", "")
}

// createForSDK creates an unconfirmed PaymentIntent and hands the client_secret to Stripe.js.
func (a *Adapter) createForSDK(ctx context.Context, conn sdk.Connection, form url.Values, idem, pmType, wallet string) (sdk.PaymentObservation, error) {
	pk, err := publishableKey(ctx, conn) // checked before the call: never create an orphan intent
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/payment_intents", form, idem)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	pi, err := decodePI(body)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	obs := a.mapPaymentIntent(conn, pi, sdk.SourceSyncResponse, time.Time{})
	if obs.State == sdk.AttemptRequiresAction && obs.NextAction == nil {
		obs.NextAction = handoff(pi, pk, pmType, wallet)
	}
	return obs, nil
}

// createConfirmed creates and confirms server-side (token flow). A 402 card_error carries the
// PaymentIntent: that is a decline (observation, nil error), not a transport error.
func (a *Adapter) createConfirmed(ctx context.Context, conn sdk.Connection, form url.Values, idem string) (sdk.PaymentObservation, error) {
	status, body, err := a.call(ctx, conn, http.MethodPost, "/v1/payment_intents", form, idem)
	if err != nil {
		if status == http.StatusPaymentRequired {
			if obs, ok := a.declineFromError(conn, body); ok {
				return obs, nil
			}
		}
		return sdk.PaymentObservation{}, err
	}
	pi, err := decodePI(body)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	obs := a.mapPaymentIntent(conn, pi, sdk.SourceSyncResponse, time.Time{})
	if obs.State == sdk.AttemptRequiresAction && obs.NextAction == nil {
		pk, _ := publishableKey(ctx, conn) // optional here: needed only for use_stripe_sdk actions
		obs.NextAction = handoff(pi, pk, "card", "")
	}
	return obs, nil
}

func (a *Adapter) declineFromError(conn sdk.Connection, body []byte) (sdk.PaymentObservation, bool) {
	var e apiError
	if json.Unmarshal(body, &e) != nil || e.Error.Type != "card_error" {
		return sdk.PaymentObservation{}, false
	}
	if len(e.Error.PaymentIntent) > 0 && string(e.Error.PaymentIntent) != "null" {
		if pi, err := decodePI(e.Error.PaymentIntent); err == nil {
			obs := a.mapPaymentIntent(conn, pi, sdk.SourceSyncResponse, time.Time{})
			if obs.State != sdk.AttemptFailed {
				// The error says declined even if the embedded status is ambiguous.
				obs.State = sdk.AttemptFailed
				obs.Failure = mapDecline(e.Error.DeclineCode, e.Error.Code, e.Error.Message)
			}
			return obs, true
		}
	}
	return sdk.PaymentObservation{State: sdk.AttemptFailed, ProviderStatusRaw: "card_error",
		Failure:    mapDecline(e.Error.DeclineCode, e.Error.Code, e.Error.Message),
		ObservedAt: conn.Now(), Source: sdk.SourceSyncResponse}, true
}

// createCheckoutSession implements the hosted card flow with a Stripe Checkout Session.
func (a *Adapter) createCheckoutSession(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest, amount int64, idem string) (sdk.PaymentObservation, error) {
	if req.ReturnURL == "" {
		return sdk.PaymentObservation{}, badRequest("return url required for hosted flow")
	}
	name := req.Description
	if name == "" {
		name = "Payment " + req.ProviderReference
	}
	form := url.Values{}
	form.Set("mode", "payment")
	setMethodType(conn, form, "card", checkoutTypesRemoved)
	form.Set("line_items[0][quantity]", "1")
	form.Set("line_items[0][price_data][currency]", strings.ToLower(req.Amount.Currency))
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(amount, 10))
	form.Set("line_items[0][price_data][product_data][name]", truncate(name, 250))
	form.Set("success_url", req.ReturnURL)
	form.Set("cancel_url", req.ReturnURL)
	form.Set("client_reference_id", truncate(req.ProviderReference, 200))
	form.Set("payment_intent_data[capture_method]", captureMethod(req.CaptureMethod))
	setMetadata(form, "metadata", req.ProviderReference, nil)
	setMetadata(form, "payment_intent_data[metadata]", req.ProviderReference, req.Metadata)
	setRequestThreeDS(form, req)
	setCardFields(form, "payment_intent_data", req)
	if savesMethod(req) {
		form.Set("payment_intent_data[setup_future_usage]", req.SetupFutureUsage)
		if req.ProviderCustomerID != "" {
			form.Set("customer", req.ProviderCustomerID)
		} else {
			form.Set("customer_creation", "always") // exclusive with customer
		}
	}
	// expires_at is deliberately not sent: it would make the body depend on the clock and break
	// idempotent replay. Stripe's default session lifetime applies; the core enforces expiry.
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/checkout/sessions", form, idem)
	if errors.Is(err, errCustomerGone) && form.Get("customer") != "" {
		// The stored Customer was deleted at Stripe. The request was refused, so it created
		// nothing: let Checkout make a new Customer, under another key.
		form.Del("customer")
		form.Set("customer_creation", "always")
		if idem, err = idempotencyKey(req.OperationID + ":payment2"); err != nil {
			return sdk.PaymentObservation{}, err
		}
		_, body, err = a.call(ctx, conn, http.MethodPost, "/v1/checkout/sessions", form, idem)
	}
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	var cs checkoutSession
	if err := json.Unmarshal(body, &cs); err != nil || cs.ID == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable checkout session"))
	}
	return a.mapCheckoutSession(conn, cs, sdk.SourceSyncResponse, time.Time{}), nil
}

// GetPayment implements sdk.Provider: by PaymentIntent ID, or by Checkout Session ID (hosted
// flow before the intent is known). Lookup by our reference is not offered (eventually
// consistent Search API); without a provider ID it returns ErrUnsupported.
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	switch {
	case ref.ProviderPaymentID != "":
		q := url.Values{"expand[]": {"latest_charge"}}
		status, body, err := a.call(ctx, conn, http.MethodGet, "/v1/payment_intents/"+pathID(ref.ProviderPaymentID), q, "")
		if err != nil {
			if status == http.StatusNotFound {
				return sdk.PaymentObservation{NotFound: true, State: sdk.AttemptUnknown,
					ObservedAt: conn.Now(), Source: sdk.SourceStatusInquiry}, nil
			}
			return sdk.PaymentObservation{}, err
		}
		pi, err := decodePI(body)
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
		obs := a.mapPaymentIntent(conn, pi, sdk.SourceStatusInquiry, time.Time{})
		obs.ProviderOrderID = ref.ProviderOrderID
		return obs, nil
	case strings.HasPrefix(ref.ProviderOrderID, "cs_"):
		q := url.Values{"expand[]": {"payment_intent", "payment_intent.latest_charge"}}
		status, body, err := a.call(ctx, conn, http.MethodGet, "/v1/checkout/sessions/"+pathID(ref.ProviderOrderID), q, "")
		if err != nil {
			if status == http.StatusNotFound {
				return sdk.PaymentObservation{NotFound: true, State: sdk.AttemptUnknown,
					ObservedAt: conn.Now(), Source: sdk.SourceStatusInquiry}, nil
			}
			return sdk.PaymentObservation{}, err
		}
		var cs checkoutSession
		if err := json.Unmarshal(body, &cs); err != nil || cs.ID == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable checkout session"))
		}
		return a.mapCheckoutSession(conn, cs, sdk.SourceStatusInquiry, time.Time{}), nil
	}
	return sdk.PaymentObservation{}, unsupported("status inquiry by reference is not supported; use idempotent replay")
}

// Capture implements sdk.Capturer. Amount 0 captures the full capturable amount; a smaller
// amount is a partial capture and Stripe releases the remainder (single capture only).
func (a *Adapter) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.Payment.ProviderPaymentID == "" {
		return sdk.PaymentObservation{}, badRequest("capture needs the PaymentIntent ID")
	}
	form := url.Values{"expand[]": {"latest_charge"}}
	if req.Amount.Amount > 0 {
		amt, err := toStripeAmount(req.Amount)
		if err != nil {
			return sdk.PaymentObservation{}, badRequest("amount: %v", err)
		}
		form.Set("amount_to_capture", strconv.FormatInt(amt, 10))
	}
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/payment_intents/"+pathID(req.Payment.ProviderPaymentID)+"/capture", form, idem)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	pi, err := decodePI(body)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return a.mapPaymentIntent(conn, pi, sdk.SourceSyncResponse, time.Time{}), nil
}

// Void implements sdk.Voider by cancelling the PaymentIntent (releases an authorization).
func (a *Adapter) Void(ctx context.Context, conn sdk.Connection, req sdk.VoidRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.Payment.ProviderPaymentID == "" {
		return sdk.PaymentObservation{}, badRequest("void needs the PaymentIntent ID")
	}
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/payment_intents/"+pathID(req.Payment.ProviderPaymentID)+"/cancel", url.Values{}, idem)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	pi, err := decodePI(body)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return a.mapPaymentIntent(conn, pi, sdk.SourceSyncResponse, time.Time{}), nil
}

// CancelPending implements sdk.Canceller: it closes a payment the customer has not completed. A
// hosted payment is closed by expiring its Checkout Session (only an open one can be expired, and
// its PaymentIntent cannot be cancelled directly), any other by cancelling the PaymentIntent
// [Verified 2026-12-08: https://docs.stripe.com/api/checkout/sessions/expire,
// https://docs.stripe.com/api/payment_intents/cancel]. When Stripe refuses because the payment has
// moved on, the status inquiry gives the answer.
func (a *Adapter) CancelPending(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	session := strings.HasPrefix(ref.ProviderOrderID, "cs_")
	var path string
	switch {
	case session:
		path = "/v1/checkout/sessions/" + pathID(ref.ProviderOrderID) + "/expire"
	case ref.ProviderPaymentID != "":
		path = "/v1/payment_intents/" + pathID(ref.ProviderPaymentID) + "/cancel"
	default:
		return sdk.PaymentObservation{}, badRequest("cancel needs the PaymentIntent or Checkout Session ID")
	}
	_, body, err := a.call(ctx, conn, http.MethodPost, path, url.Values{}, "")
	if ae := sdk.AsAdapterError(err); ae != nil {
		if ae.Class != sdk.ErrBadRequest || ae.ReachedProvider == sdk.ReachNo {
			return sdk.PaymentObservation{}, err
		}
		if session { // ask about the session: it is what decides whether the page is closed
			ref.ProviderPaymentID = ""
		}
		obs, err := a.GetPayment(ctx, conn, ref)
		obs.NextAction = nil // the payment is being closed: do not send the customer to pay
		return obs, err
	}
	if session {
		var cs checkoutSession
		if err := json.Unmarshal(body, &cs); err != nil || cs.ID == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable checkout session"))
		}
		obs := a.mapCheckoutSession(conn, cs, sdk.SourceSyncResponse, time.Time{})
		obs.NextAction = nil
		return obs, nil
	}
	pi, err := decodePI(body)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return a.mapPaymentIntent(conn, pi, sdk.SourceSyncResponse, time.Time{}), nil
}

// ---- mapping helpers ----

func decodePI(b []byte) (paymentIntent, error) {
	var pi paymentIntent
	if err := json.Unmarshal(b, &pi); err != nil || pi.ID == "" || pi.Status == "" {
		return pi, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable payment intent"))
	}
	return pi, nil
}

// mapPaymentIntent converts a PaymentIntent to an observation. observedAt zero → conn.Now().
func (a *Adapter) mapPaymentIntent(conn sdk.Connection, pi paymentIntent, src sdk.ObservationSource, observedAt time.Time) sdk.PaymentObservation {
	if observedAt.IsZero() {
		observedAt = conn.Now()
	}
	state, ok := paymentIntentStatuses.Lookup(pi.Status)
	if !ok {
		state = sdk.AttemptUnknown
	}
	obs := sdk.PaymentObservation{
		State: state, ProviderPaymentID: pi.ID, ProviderStatusRaw: pi.Status,
		ObservedAt: observedAt, Source: src,
	}
	if pi.Status == "requires_payment_method" && pi.LastPaymentError != nil {
		obs.State = sdk.AttemptFailed
	}
	if obs.State == sdk.AttemptFailed {
		code, decline, msg := "", "", ""
		if e := pi.LastPaymentError; e != nil {
			code, decline, msg = e.Code, e.DeclineCode, e.Message
		}
		obs.Failure = mapDecline(decline, code, msg)
	}
	if obs.State == sdk.AttemptCancelled {
		obs.Failure = sdk.NewFailure(sdk.FailCancelled, pi.CancellationReason, "payment intent canceled")
	}
	switch obs.State {
	case sdk.AttemptAuthorized:
		obs.AmountAuthorized = minorOrZero(pi.AmountCapturable, pi.Currency)
	case sdk.AttemptSucceeded:
		obs.AmountAuthorized = minorOrZero(pi.Amount, pi.Currency)
		obs.AmountCaptured = minorOrZero(pi.AmountReceived, pi.Currency)
	}
	if na := pi.NextAction; na != nil && obs.State == sdk.AttemptRequiresAction {
		if na.Type == "redirect_to_url" && na.RedirectToURL != nil && na.RedirectToURL.URL != "" {
			obs.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect,
				Redirect: &sdk.RedirectAction{URL: na.RedirectToURL.URL, Method: http.MethodGet}}
		}
	}
	obs.MethodDetails = chargeDetails(pi.LatestCharge)
	if obs.State == sdk.AttemptAuthorized || obs.State == sdk.AttemptSucceeded {
		obs.SavedMethodToken = savedToken(pi)
	}
	return obs
}

func (a *Adapter) mapCheckoutSession(conn sdk.Connection, cs checkoutSession, src sdk.ObservationSource, observedAt time.Time) sdk.PaymentObservation {
	if observedAt.IsZero() {
		observedAt = conn.Now()
	}
	// Expanded PaymentIntent wins: it is the authoritative payment object.
	if raw := cs.PaymentIntent; len(raw) > 0 && raw[0] == '{' {
		if pi, err := decodePI(raw); err == nil {
			obs := a.mapPaymentIntent(conn, pi, src, observedAt)
			obs.ProviderOrderID = cs.ID
			return obs
		}
	}
	state, ok := checkoutSessionStatuses.Lookup(cs.Status)
	if !ok {
		state = sdk.AttemptUnknown
	}
	raw := cs.Status
	if cs.Status == "complete" {
		raw += "/" + cs.PaymentStatus
		if s, ok := checkoutPaymentStatuses.Lookup(cs.PaymentStatus); ok {
			state = s
		}
	}
	obs := sdk.PaymentObservation{State: state, ProviderOrderID: cs.ID, ProviderStatusRaw: raw,
		ObservedAt: observedAt, Source: src}
	if id := rawID(cs.PaymentIntent); id != "" {
		obs.ProviderPaymentID = id
	}
	switch state {
	case sdk.AttemptRequiresAction:
		if cs.URL != "" {
			obs.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect,
				Redirect: &sdk.RedirectAction{URL: cs.URL, Method: http.MethodGet}}
		}
	case sdk.AttemptExpired:
		obs.Failure = sdk.NewFailure(sdk.FailExpired, "expired", "checkout session expired")
	}
	return obs
}

// handoff builds the sdk_handoff action. client_secret is a client-side credential scoped to
// this PaymentIntent (Stripe.js requires it); it is not the account secret key.
func handoff(pi paymentIntent, pk, pmType, wallet string) *sdk.NextAction {
	payload := map[string]any{
		"client_secret":       pi.ClientSecret,
		"publishable_key":     pk,
		"payment_intent_id":   pi.ID,
		"payment_method_type": pmType,
	}
	if pi.NextAction != nil && pi.NextAction.Type != "" {
		payload["next_action_type"] = pi.NextAction.Type
	}
	if wallet != "" {
		payload["wallet"] = wallet
	}
	return &sdk.NextAction{Type: sdk.NextActionSDKHandoff,
		SDKHandoff: &sdk.SDKHandoffAction{Provider: Code, ClientPayload: payload}}
}

func mapDecline(declineCode, code, msg string) *sdk.Failure {
	if declineCode != "" {
		if f, ok := declineCodes.Map(declineCode, safeMessage(msg)); ok {
			return f
		}
	}
	if code == "" {
		code = declineCode
	}
	f, _ := declineCodes.Map(code, safeMessage(msg))
	return f
}

// safeMessage keeps provider decline messages short and PAN-free.
func safeMessage(msg string) string { return sdk.RedactPANs(truncate(msg, 200)) }

func chargeDetails(raw json.RawMessage) sdk.MethodDetails {
	var md sdk.MethodDetails
	c := chargeCard(raw)
	if c == nil {
		return md
	}
	md.CardBrand, md.CardLast4, md.CardIssuerCountry = c.Brand, c.Last4, c.Country
	md.CardType, md.CardFingerprint, md.CardNetwork = c.Funding, c.Fingerprint, c.Network
	if c.Wallet != nil {
		md.Wallet = c.Wallet.Type
	}
	return md
}

// chargeCard returns the card of an expanded Charge, or nil.
func chargeCard(raw json.RawMessage) *cardDetail {
	var ch charge
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &ch) != nil || ch.PaymentMethodDetails == nil {
		return nil
	}
	return ch.PaymentMethodDetails.Card
}

// rawID returns the ID of an expandable field (string or object with "id").
func rawID(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.ID
	}
	return ""
}

func captureMethod(c sdk.CaptureMethod) string {
	if c == sdk.CaptureManual {
		return "manual"
	}
	return "automatic"
}

// setMetadata writes metadata[paymesh_ref] and forwarded metadata. Stripe allows 50 keys of 40
// characters without brackets, and values of 500 characters
// (https://docs.stripe.com/metadata, 2026-12-08); other entries are skipped rather than failing the payment, and paymesh_ref can never be overridden.
func setMetadata(form url.Values, prefix, ref string, extra map[string]string) {
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	slices.Sort(keys) // deterministic body: same operation → same request (idempotent replay)
	n := 1
	for _, k := range keys {
		v := extra[k]
		if k == metaRef || k == "" || len(k) > 40 || len(v) > metaValueMaxLen || n >= 50 || strings.ContainsAny(k, "[]") {
			continue
		}
		form.Set(prefix+"["+k+"]", v)
		n++
	}
	form.Set(prefix+"["+metaRef+"]", ref)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// keep valid UTF-8
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

func contains(list []string, s string) bool { return slices.Contains(list, s) }
