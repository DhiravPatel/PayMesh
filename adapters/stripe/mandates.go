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

// Recurring payments by card and SEPA Direct Debit [Verified 2026-12-08:
// https://docs.stripe.com/payments/save-and-reuse, https://docs.stripe.com/payments/sepa-debit,
// https://docs.stripe.com/api/checkout/sessions].
//
// The customer saves the card or bank account in a Checkout Session in setup mode. The mandate is
// then the PaymentMethod, and a debit is an off-session PaymentIntent. Stripe keeps no terms for
// these: the core enforces the amount and the dates. Until the customer approves, the mandate's
// provider id is the Checkout Session.

const flowSEPA = "sepa_debit"

func isMandate(reference string) bool { return strings.HasPrefix(reference, "mdt_") }

// mandateType returns Stripe's payment method type. Indian cards need an e-mandate, which
// PaymentIntents do not offer, so INR is left to other providers.
func mandateType(m sdk.PaymentMethod, currency string) (string, error) {
	switch {
	case m.Type == sdk.MethodCard && currency != "INR":
		return "card", nil
	case m.Type == sdk.MethodInternationalAPM && m.Flow() == flowSEPA && currency == "EUR":
		return flowSEPA, nil
	}
	return "", unsupported("mandates need a card (not in INR) or sepa_debit in EUR")
}

type setupIntent struct {
	ID            string            `json:"id"`
	Status        string            `json:"status"`
	Customer      json.RawMessage   `json:"customer"`
	PaymentMethod json.RawMessage   `json:"payment_method"`
	Metadata      map[string]string `json:"metadata"`
}

// observation reports a mandate only once it can be debited; a set-up that failed can be tried
// again on Stripe's page until the session expires.
func (s setupIntent) observation(src sdk.ObservationSource, at time.Time) sdk.MandateObservation {
	obs := sdk.MandateObservation{State: sdk.MandatePendingConfirmation, ProviderStatusRaw: "setup_intent:" + s.Status, Source: src, ObservedAt: at}
	if pm, cu := rawID(s.PaymentMethod), rawID(s.Customer); s.Status == "succeeded" && pm != "" && cu != "" {
		obs.State, obs.ProviderMandateID, obs.ProviderCustomerID = sdk.MandateActive, pm, cu
	}
	return obs
}

func decodeSession(body []byte) (checkoutSession, error) {
	var cs checkoutSession
	if err := json.Unmarshal(body, &cs); err != nil || cs.ID == "" {
		return cs, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable checkout session"))
	}
	return cs, nil
}

func mapSetupSession(cs checkoutSession, src sdk.ObservationSource, at time.Time) sdk.MandateObservation {
	obs := sdk.MandateObservation{ProviderStatusRaw: cs.Status, Source: src, ObservedAt: at}
	switch cs.Status {
	case "open":
		obs.State, obs.ProviderMandateID = sdk.MandateRequiresCustomerAction, cs.ID
		if cs.URL != "" {
			obs.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: cs.URL, Method: http.MethodGet}}
		}
	case "expired":
		obs.State = sdk.MandateExpired
	case "complete":
		var si setupIntent
		if len(cs.SetupIntent) > 0 && cs.SetupIntent[0] == '{' && json.Unmarshal(cs.SetupIntent, &si) == nil {
			return si.observation(src, at)
		}
		obs.State = sdk.MandatePendingConfirmation
	}
	return obs
}

// CreateMandate creates the Customer and the Checkout Session. A failure after the Customer leaves
// nothing anybody can approve, and a resend repeats both with the same keys.
func (a *Adapter) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	pmType, err := mandateType(req.Method, req.MaxAmount.Currency)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if !isMandate(req.ProviderReference) || len(req.ProviderReference) > referenceMaxLen || req.ReturnURL == "" {
		return sdk.MandateObservation{}, badRequest("a mandate needs a mandate reference and a return url")
	}
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	customer, err := a.createCustomer(ctx, conn, sdk.CreatePaymentRequest{OperationID: req.OperationID, Customer: req.Customer}, ":customer")
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	form := url.Values{}
	form.Set("mode", "setup")
	setMethodType(conn, form, pmType, checkoutTypesRemoved)
	form.Set("customer", customer)
	form.Set("success_url", req.ReturnURL)
	form.Set("cancel_url", req.ReturnURL)
	form.Set("client_reference_id", req.ProviderReference)
	setMetadata(form, "metadata", req.ProviderReference, nil)
	setMetadata(form, "setup_intent_data[metadata]", req.ProviderReference, nil)
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/checkout/sessions", form, idem)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	cs, err := decodeSession(body)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	obs := mapSetupSession(cs, sdk.SourceSyncResponse, conn.Now())
	obs.ProviderCustomerID = customer
	if obs.State == sdk.MandateRequiresCustomerAction && obs.NextAction == nil {
		return sdk.MandateObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: checkout session without url"))
	}
	return obs, nil
}

// GetMandate reads the Checkout Session, or after approval the PaymentMethod. A PaymentMethod that
// is not found says nothing: the connection may have moved to another Stripe account.
func (a *Adapter) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	missing := sdk.MandateObservation{NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}
	id := ref.ProviderMandateID
	if id == "" { // the set-up answer was lost, and with it the only link to Stripe's page
		return missing, nil
	}
	path, q := "/v1/payment_methods/"+pathID(id), url.Values(nil)
	if strings.HasPrefix(id, "cs_") {
		path, q = "/v1/checkout/sessions/"+pathID(id), url.Values{"expand[]": {"setup_intent"}}
	}
	status, body, err := a.call(ctx, conn, http.MethodGet, path, q, "")
	if status == http.StatusNotFound {
		return missing, nil
	}
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if q != nil {
		cs, err := decodeSession(body)
		if err != nil {
			return sdk.MandateObservation{}, err
		}
		return mapSetupSession(cs, sdk.SourceStatusInquiry, conn.Now()), nil
	}
	var pm struct {
		ID       string          `json:"id"`
		Customer json.RawMessage `json:"customer"`
	}
	if err := json.Unmarshal(body, &pm); err != nil || pm.ID == "" {
		return sdk.MandateObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable payment method"))
	}
	obs := sdk.MandateObservation{State: sdk.MandateActive, ProviderStatusRaw: "attached", Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}
	if rawID(pm.Customer) == "" {
		obs.State, obs.ProviderStatusRaw = sdk.MandateRevoked, "detached"
	}
	return obs, nil
}

// RevokeMandate detaches the PaymentMethod, which is permanent.
func (a *Adapter) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	if !strings.HasPrefix(ref.ProviderMandateID, "pm_") {
		return sdk.MandateObservation{}, badRequest("revoking needs the PaymentMethod ID")
	}
	if err := a.detach(ctx, conn, "/v1/payment_methods/"+pathID(ref.ProviderMandateID)); err != nil {
		return sdk.MandateObservation{}, err
	}
	return sdk.MandateObservation{State: sdk.MandateRevoked, ProviderStatusRaw: "detached", Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}, nil
}

// ExecuteMandate charges the PaymentMethod now. SEPA debits stay in processing for days. The
// customer is absent: an issuer that asks for authentication declines the debit.
func (a *Adapter) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if !strings.HasPrefix(req.Mandate.ProviderMandateID, "pm_") || req.Mandate.ProviderCustomerID == "" {
		return sdk.PaymentObservation{}, badRequest("a debit needs the PaymentMethod and Customer IDs")
	}
	if req.ProviderReference == "" || len(req.ProviderReference) > referenceMaxLen {
		return sdk.PaymentObservation{}, badRequest("provider reference empty or longer than %d", referenceMaxLen)
	}
	amount, err := toStripeAmount(req.Amount)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("amount: %v", err)
	}
	pmType := "card"
	if req.Mandate.Method == sdk.MethodInternationalAPM {
		pmType = flowSEPA
	}
	form := url.Values{}
	form.Set("amount", strconv.FormatInt(amount, 10))
	form.Set("currency", strings.ToLower(req.Amount.Currency))
	form.Set("customer", req.Mandate.ProviderCustomerID)
	form.Set("payment_method", req.Mandate.ProviderMandateID)
	setMethodType(conn, form, pmType, piTypesRemoved)
	form.Set("off_session", "true")
	form.Set("confirm", "true")
	if req.Description != "" {
		form.Set("description", truncate(req.Description, 1000))
	}
	setMetadata(form, "metadata", req.ProviderReference, nil)
	form.Add("expand[]", "latest_charge")
	obs, err := a.createConfirmed(ctx, conn, form, idem)
	obs.NextAction = nil // nobody is there to complete it
	return obs, err
}

// parseSetup maps the events of a mandate's set-up. Sessions and SetupIntents that are not
// PayMesh mandates are ignored.
func parseSetup(typ, reference string, obs sdk.MandateObservation) []sdk.Observation {
	if !isMandate(reference) || obs.State == "" || obs.State == sdk.MandateRequiresCustomerAction {
		return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: typ, Ignored: true}}
	}
	return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: typ, Mandate: &obs, MandateRef: &sdk.MandateRef{ProviderReference: reference}}}
}

func mandateCaps() *sdk.MandateCaps {
	return &sdk.MandateCaps{
		Methods: []sdk.MethodType{sdk.MethodCard, sdk.MethodInternationalAPM},
		Flows:   map[sdk.MethodType][]string{sdk.MethodInternationalAPM: {flowSEPA}},
		Currencies: map[sdk.MethodType][]string{
			sdk.MethodCard:             slices.DeleteFunc(slices.Clone(currencies), func(c string) bool { return c == "INR" }),
			sdk.MethodInternationalAPM: {"EUR"},
		},
		DebitWindow: 22 * 24 * time.Hour, // SEPA: up to 14 business days
	}
}
