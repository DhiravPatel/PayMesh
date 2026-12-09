package adyen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Recurring card payments [Verified 2026-12-08, below https://docs.adyen.com/: online-payments/
// tokenization (create-tokens, make-token-payments, managing-tokens), online-payments/auto-rescue
// and the Checkout API v71 specification].
//
// The customer saves a card on Adyen's hosted page with a payment of zero. The mandate is then the
// stored payment method, and a debit is a payment with it. The shopperReference is our mandate
// reference: a token belongs to one mandate, and revoking it touches no other. Adyen keeps no
// terms: the core enforces the amount and the dates.
//
// Not offered: INR (Indian cards need a mandate and a notice before each debit) and SEPA (Adyen does
// not check the account, and an unpaid debit arrives as a chargeback weeks later).

const (
	contAuth = "ContAuth"
	// onDemand: "non-fixed schedule and/or variable amounts".
	onDemand = "UnscheduledCardOnFile"
	// setupPage is how long Adyen's page works, its longest (minus a margin for clocks).
	setupPage = 24*time.Hour - 10*time.Minute
	// setupGrace: after the page closes, a result that was under way can still arrive.
	setupGrace = time.Hour
)

var mandateCurrencies = slices.DeleteFunc(slices.Clone(currencies), func(c string) bool { return c == "INR" })

func isMandate(reference string) bool { return strings.HasPrefix(reference, "mdt_") }

// rescued reports a refused payment that Adyen tries again by itself (Auto Rescue). It is not
// over: a retry of ours could charge the customer twice.
func rescued(additional map[string]any) bool {
	s, _ := additional["retry.rescueScheduled"].(string)
	return strings.EqualFold(s, "true")
}

// captures reports whether the account captures by itself. Otherwise nobody would capture a debit.
func captures(conn sdk.Connection) error {
	if conn.Setting("capture_mode", "automatic") == "manual" {
		return unsupported("recurring payments need an account that captures automatically")
	}
	return nil
}

func mandateCaps(conn sdk.Connection) *sdk.MandateCaps {
	mc := &sdk.MandateCaps{Methods: []sdk.MethodType{sdk.MethodCard}, Currencies: map[sdk.MethodType][]string{sdk.MethodCard: mandateCurrencies},
		DebitWindow: 3 * 24 * time.Hour}
	if captures(conn) != nil {
		mc.Methods = nil
	}
	return mc
}

// CreateMandate opens Adyen's page with a zero-value authorisation that stores the card.
func (a *Adapter) CreateMandate(ctx context.Context, conn sdk.Connection, req sdk.CreateMandateRequest) (sdk.MandateObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	ma, err := merchantAccount(conn)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if err := captures(conn); err != nil {
		return sdk.MandateObservation{}, err
	}
	switch {
	case req.Method.Type != sdk.MethodCard || !slices.Contains(mandateCurrencies, req.MaxAmount.Currency):
		return sdk.MandateObservation{}, unsupported("mandates need a card and a currency other than INR")
	case !isMandate(req.ProviderReference) || len(req.ProviderReference) > referenceMaxLen || req.ReturnURL == "":
		return sdk.MandateObservation{}, badRequest("a mandate needs a mandate reference and a return url")
	}
	s := sessionRequest{MerchantAccount: ma, Amount: amount{Currency: req.MaxAmount.Currency}, Reference: req.ProviderReference,
		ReturnURL: req.ReturnURL, Mode: "hosted", Channel: "Web", AllowedPaymentMethods: []string{"scheme"},
		// The bank authenticates the customer now, because it cannot later.
		AuthenticationData: &authData{AttemptAuthentication: "always"},
		ShopperReference:   req.ProviderReference, ShopperInteraction: "Ecommerce", RecurringProcessingModel: onDemand, StorePaymentMethodMode: "enabled"}
	if created, ok := sdk.ReferenceTime(req.ProviderReference); ok { // same bytes on a resend
		s.ExpiresAt = created.Add(setupPage).UTC().Format(time.RFC3339)
	}
	obs, err := a.createSession(ctx, conn, s, idem)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	return sdk.MandateObservation{State: sdk.MandateRequiresCustomerAction, ProviderStatusRaw: obs.ProviderStatusRaw, NextAction: obs.NextAction,
		Source: sdk.SourceSyncResponse, ObservedAt: obs.ObservedAt}, nil
}

// tokenQuery names the mandate's shopper. The calls need the role "API tokenise payment details".
func tokenQuery(conn sdk.Connection, ref sdk.MandateRef) (string, error) {
	ma, err := merchantAccount(conn)
	if err != nil {
		return "", err
	}
	if !isMandate(ref.ProviderReference) {
		return "", badRequest("not a mandate reference")
	}
	return "?" + url.Values{"merchantAccount": {ma}, "shopperReference": {ref.ProviderReference}}.Encode(), nil
}

// token returns the mandate's stored card, or "".
func (a *Adapter) token(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (string, error) {
	q, err := tokenQuery(conn, ref)
	if err != nil {
		return "", err
	}
	_, b, err := a.request(ctx, conn, http.MethodGet, "/storedPaymentMethods"+q, nil, "")
	if err != nil {
		return "", err
	}
	var r struct {
		ShopperReference     string `json:"shopperReference"`
		StoredPaymentMethods []struct {
			ID string `json:"id"`
		} `json:"storedPaymentMethods"`
	}
	if err := json.Unmarshal(b, &r); err != nil || (r.ShopperReference != "" && r.ShopperReference != ref.ProviderReference) {
		return "", sdk.ProtocolError(http.StatusOK, errors.New("adyen: unexpected stored payment methods"))
	}
	id := ""
	for _, m := range r.StoredPaymentMethods {
		if m.ID == ref.ProviderMandateID || id == "" {
			id = m.ID
		}
	}
	return id, nil
}

// GetMandate looks for the stored card. Once the mandate is active, no card says nothing: the
// connection may have moved to another merchant account. A debit then fails.
func (a *Adapter) GetMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	obs := sdk.MandateObservation{Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}
	id, err := a.token(ctx, conn, ref)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	created, ok := sdk.ReferenceTime(ref.ProviderReference)
	switch {
	case id != "":
		obs.State, obs.ProviderMandateID, obs.ProviderStatusRaw = sdk.MandateActive, id, "stored"
	case ref.ProviderMandateID == "" && ok && conn.Now().After(created.Add(setupPage+setupGrace)):
		obs.State, obs.ProviderStatusRaw = sdk.MandateExpired, "session_expired"
	default:
		obs.NotFound = true
	}
	return obs, nil
}

// RevokeMandate deletes the stored card. Adyen does not document its answer for a card that is
// already gone, so a refusal is checked.
func (a *Adapter) RevokeMandate(ctx context.Context, conn sdk.Connection, ref sdk.MandateRef) (sdk.MandateObservation, error) {
	q, err := tokenQuery(conn, ref)
	if err != nil {
		return sdk.MandateObservation{}, err
	}
	if ref.ProviderMandateID == "" {
		return sdk.MandateObservation{}, badRequest("revoking needs the stored payment method")
	}
	_, _, err = a.request(ctx, conn, http.MethodDelete, "/storedPaymentMethods/"+url.PathEscape(ref.ProviderMandateID)+q, nil, "")
	if ae := sdk.AsAdapterError(err); err != nil {
		if ae.Class != sdk.ErrBadRequest && ae.Class != sdk.ErrNotFound || ae.ReachedProvider == sdk.ReachNo {
			return sdk.MandateObservation{}, err
		}
		if id, terr := a.token(ctx, conn, ref); terr != nil || id != "" {
			return sdk.MandateObservation{}, err
		}
	}
	return sdk.MandateObservation{State: sdk.MandateRevoked, ProviderStatusRaw: "deleted", Source: sdk.SourceSyncResponse, ObservedAt: conn.Now()}, nil
}

// ExecuteMandate charges the stored card now. The customer is absent: an issuer that asks for
// authentication declines the debit.
func (a *Adapter) ExecuteMandate(ctx context.Context, conn sdk.Connection, req sdk.ExecuteMandateRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	ma, err := merchantAccount(conn)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := captures(conn); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if !isMandate(req.Mandate.ProviderReference) || req.Mandate.ProviderMandateID == "" {
		return sdk.PaymentObservation{}, badRequest("a debit needs the stored payment method")
	}
	if req.ProviderReference == "" || len(req.ProviderReference) > referenceMaxLen {
		return sdk.PaymentObservation{}, badRequest("provider reference empty or longer than %d", referenceMaxLen)
	}
	amt, err := toAdyenAmount(req.Amount)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("amount: %v", err)
	}
	obs, err := a.createPayment(ctx, conn, paymentRequest{MerchantAccount: ma, Amount: amt, Reference: req.ProviderReference,
		PaymentMethod:    map[string]string{"type": "scheme", "storedPaymentMethodId": req.Mandate.ProviderMandateID},
		Metadata:         metadata(req.ProviderReference, sdk.CaptureAutomatic, false, nil),
		ShopperReference: req.Mandate.ProviderReference, ShopperInteraction: contAuth, RecurringProcessingModel: onDemand}, idem, req.Amount)
	if err != nil {
		return obs, err
	}
	if obs.State == sdk.AttemptRequiresAction { // nobody is there to complete it
		obs.State, obs.NextAction = sdk.AttemptFailed, nil
		obs.Failure = sdk.NewFailure(sdk.FailAuthenticationRequired, obs.ProviderStatusRaw, "the customer has to authenticate")
	}
	return obs, nil
}

// mandateEvent handles the event of a set-up. The customer can try again on Adyen's page, so a
// refusal is not the end. After an approval the card is looked up: the event does not sign its id.
func (a *Adapter) mandateEvent(ctx context.Context, conn sdk.Connection, kind eventKind, it notificationItem) (sdk.Observation, error) {
	if kind != evAuthorisation || it.Success != "true" {
		return sdk.Observation{Kind: sdk.ObsMandate, EventType: it.EventCode, Ignored: true}, nil
	}
	ref := sdk.MandateRef{ProviderReference: it.MerchantReference}
	id, err := a.token(ctx, conn, ref)
	if err != nil {
		return sdk.Observation{}, fmt.Errorf("adyen webhook: confirm the stored card: %w", err)
	}
	obs := sdk.MandateObservation{State: sdk.MandateActive, ProviderMandateID: id, ProviderStatusRaw: it.EventCode + ":" + it.Success,
		Source: sdk.SourceWebhook, ObservedAt: conn.Now()}
	if id == "" {
		obs.State = sdk.MandatePendingConfirmation
	}
	return sdk.Observation{Kind: sdk.ObsMandate, EventType: it.EventCode, Mandate: &obs, MandateRef: &ref}, nil
}
