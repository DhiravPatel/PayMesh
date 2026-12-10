package adyen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Saved cards (setup_future_usage, contract 2.2) [Verified 2026-12-09, below https://docs.adyen.com/:
// online-payments/tokenization/create-tokens, online-payments/tokenization/make-token-payments,
// online-payments/tokenization/managing-tokens and the Checkout API v71 specification].
//
// Saving: the /sessions payment (Drop-in or hosted page) carries storePaymentMethodMode=enabled,
// a shopperReference, shopperInteraction=Ecommerce and the recurringProcessingModel the merchant
// asked for. The shopperReference is the attempt's provider reference without its -manual or
// -direct ending, so every saved card has its own shopper, as every mandate has (mandate
// references start with mdt_, attempt references never do). A lookup by shopper is then
// unambiguous, and deleting the card touches no other.
//
// The token: AUTHORISATION webhooks carry additionalData.tokenization.storedPaymentMethodId "for
// some payment methods", outside the HMAC signature. It is never taken from there: the adapter
// reads the shopper's stored card with GET /storedPaymentMethods, as for mandates. The legacy
// RECURRING_CONTRACT webhook is not used. The calls need the roles "API tokenise payment
// details" and Merchant Recurring.
//
// Paying: /payments with paymentMethod.storedPaymentMethodId, the card's shopperReference and
// shopperInteraction=ContAuth. Off-session: recurringProcessingModel UnscheduledCardOnFile, no
// security code. On-session (one-click): CardOnFile, which Adyen refuses without the security code
// unless Adyen Support enabled skipCvcForOneClick for the account. PayMesh never handles the
// security code, so on-session payments are offered only when the connection setting
// one_click_without_cvc says that Support enabled it.
//
// INR: Indian cards fall under RBI's card-on-file tokenisation rules, and recurring debits need an
// e-mandate with a notice before each debit (see mandates.go). Saving for off_session and paying
// off-session are refused in INR.

const (
	// metaSave asks the webhook to look up the stored card. It is unsigned: it may only start a
	// lookup, never make a token by itself.
	metaSave = "paymesh_save"
	// cardOnFile: the shopper is present and uses a stored card (one-click).
	cardOnFile = "CardOnFile"
	// settingOneClick says that Adyen Support enabled skipCvcForOneClick for the merchant account.
	settingOneClick = "one_click_without_cvc"
	// tokenWait bounds how long a webhook is retried because the stored card it announces is not
	// visible yet, or the lookup failed for a reason that may pass. The whole webhook waits, its
	// payment state included, and the Checkout API has no other way to learn that state, so after
	// this the payment state is applied without the token. The core retries these like other
	// passing failures (10 s, 20 s, 40 s, ...), so the try after about five minutes applies it; an
	// eventDate up to five minutes ahead of our clock can stretch that to about ten.
	tokenWait = 5 * time.Minute
)

// savesCard reports a card payment that asks to save the card.
func savesCard(req sdk.CreatePaymentRequest) bool {
	return req.Method.Type == sdk.MethodCard && req.SavedMethodToken == "" &&
		(req.SetupFutureUsage == "on_session" || req.SetupFutureUsage == "off_session")
}

// saveCard adds what stores the card to a /sessions request. req.ProviderCustomerID (the shopper
// of an earlier card of the same customer) is not used: every card gets its own shopper.
func saveCard(s *sessionRequest, req sdk.CreatePaymentRequest) error {
	model := cardOnFile
	if req.SetupFutureUsage == "off_session" {
		if req.Amount.Currency == "INR" {
			return unsupported("saving an Indian card for off-session payments needs an e-mandate: use a mandate on another connection")
		}
		model = onDemand
	}
	if len(req.ProviderReference) < 3 { // shopperReference: 3 to 256 characters
		return badRequest("provider reference too short for a shopper reference")
	}
	s.ShopperReference, s.ShopperInteraction = req.ProviderReference, "Ecommerce"
	s.RecurringProcessingModel, s.StorePaymentMethodMode = model, "enabled"
	return nil
}

// payWithSavedCard charges a saved card with /payments. pr carries the amount, reference, capture
// and metadata of a normal payment, so manual capture works as for any other card.
func (a *Adapter) payWithSavedCard(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest, pr paymentRequest, idem string) (sdk.PaymentObservation, error) {
	switch {
	case req.SavedMethodToken == "":
		return sdk.PaymentObservation{}, badRequest("token flow needs the saved card's storedPaymentMethodId")
	case req.ProviderCustomerID == "" || isMandate(req.ProviderCustomerID):
		return sdk.PaymentObservation{}, badRequest("a saved card is charged with its own shopperReference")
	case req.OffSession && req.Amount.Currency == "INR":
		return sdk.PaymentObservation{}, unsupported("off-session payments with Indian cards need an e-mandate: use a mandate on another connection")
	case !req.OffSession && conn.Setting(settingOneClick, "false") != "true":
		return sdk.PaymentObservation{}, unsupported("Adyen needs the security code to charge a saved card while the customer is present: " +
			"ask Adyen Support to enable skipCvcForOneClick and set the connection setting " + settingOneClick + " to true, or charge off_session")
	}
	if req.OffSession {
		if err := a.offSessionAllowed(ctx, conn, req.ProviderCustomerID, req.SavedMethodToken); err != nil {
			return sdk.PaymentObservation{}, err
		}
	}
	pr.PaymentMethod = map[string]string{"type": "scheme", "storedPaymentMethodId": req.SavedMethodToken}
	pr.ShopperReference, pr.ShopperInteraction = req.ProviderCustomerID, contAuth
	if req.OffSession {
		pr.RecurringProcessingModel = onDemand
	} else {
		pr.RecurringProcessingModel, pr.ReturnURL, pr.Channel = cardOnFile, req.ReturnURL, "Web"
		if req.RequestThreeDS {
			pr.AuthenticationData = &authData{AttemptAuthentication: "always"}
		}
	}
	obs, err := a.createPayment(ctx, conn, pr, idem, req.Amount)
	if err != nil {
		return obs, err
	}
	if req.OffSession && obs.State == sdk.AttemptRequiresAction { // nobody is there to complete it
		obs.State, obs.NextAction = sdk.AttemptFailed, nil
		obs.Failure = sdk.NewFailure(sdk.FailAuthenticationRequired, obs.ProviderStatusRaw, "the customer has to authenticate")
	}
	return obs, nil
}

// offSessionAllowed refuses an off-session charge of a card that Adyen stored for one-click
// payments only. supportedRecurringProcessingModels "defines the type of recurring payment that
// the stored payment details can be used for" (managing-tokens): a card saved with on_session
// (CardOnFile) was never agreed for merchant-initiated debits. The shopper has this one card, so
// the lookup is one short list. Nothing is sent when the lookup fails: the error says so, and the
// payment may be tried again. A card the list does not show, or without models, is left to Adyen.
func (a *Adapter) offSessionAllowed(ctx context.Context, conn sdk.Connection, shopper, token string) error {
	cards, err := a.storedCards(ctx, conn, shopper)
	if err != nil {
		ae := *sdk.AsAdapterError(err)
		ae.ReachedProvider, ae.NotProcessed, ae.RetryableSameOp = sdk.ReachNo, true, false
		return &ae
	}
	for _, c := range cards {
		if c.ID == token && len(c.Models) > 0 && !slices.Contains(c.Models, onDemand) {
			return unsupported("the saved card was stored for payments with the customer present (on_session): " +
				"Adyen does not allow charging it off-session; save the card again with setup_future_usage off_session")
		}
	}
	return nil
}

// storedCard is one entry of GET /storedPaymentMethods.
type storedCard struct {
	ID          string          `json:"id"`
	Brand       string          `json:"brand"`
	LastFour    string          `json:"lastFour"`
	ExpiryMonth json.RawMessage `json:"expiryMonth"`
	ExpiryYear  json.RawMessage `json:"expiryYear"`
	Models      []string        `json:"supportedRecurringProcessingModels"`
}

// storedCards lists the shopper's stored payment methods.
func (a *Adapter) storedCards(ctx context.Context, conn sdk.Connection, shopper string) ([]storedCard, error) {
	q, err := shopperQuery(conn, shopper)
	if err != nil {
		return nil, err
	}
	_, b, err := a.request(ctx, conn, http.MethodGet, "/storedPaymentMethods"+q, nil, "")
	if err != nil {
		return nil, err
	}
	var r struct {
		ShopperReference     string       `json:"shopperReference"`
		StoredPaymentMethods []storedCard `json:"storedPaymentMethods"`
	}
	if err := json.Unmarshal(b, &r); err != nil || (r.ShopperReference != "" && r.ShopperReference != shopper) {
		return nil, sdk.ProtocolError(http.StatusOK, errors.New("adyen: unexpected stored payment methods"))
	}
	return r.StoredPaymentMethods, nil
}

func shopperQuery(conn sdk.Connection, shopper string) (string, error) {
	ma, err := merchantAccount(conn)
	if err != nil {
		return "", err
	}
	return "?" + url.Values{"merchantAccount": {ma}, "shopperReference": {shopper}}.Encode(), nil
}

// savedToken returns the shopper's stored card, preferring the id the webhook named (it only
// picks among the shopper's own cards), or nil.
func savedToken(cards []storedCard, shopper, hint string) *sdk.SavedToken {
	var c *storedCard
	for i := range cards {
		if cards[i].ID != "" && (c == nil || cards[i].ID == hint) {
			c = &cards[i]
		}
	}
	if c == nil {
		return nil
	}
	return &sdk.SavedToken{Token: c.ID, Kind: "provider_token", ProviderCustomerID: shopper,
		Display: sdk.TokenDisplay{Brand: cardBrand(c.Brand), Last4: last4(c.LastFour),
			ExpMonth: number(c.ExpiryMonth), ExpYear: number(c.ExpiryYear)}}
}

// cardBrand names Adyen's card variants as PayMesh does elsewhere ("mc" is Mastercard).
func cardBrand(b string) string {
	switch b = strings.ToLower(b); b {
	case "mc":
		return "mastercard"
	case "cup":
		return "unionpay"
	}
	return b
}

// number reads "03", 3 or "2030" (the specification has strings; tolerate numbers).
func number(raw json.RawMessage) int {
	s := strings.Trim(string(raw), `"`)
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 9999 {
		return 0
	}
	return n
}

// attachSavedCard adds the stored card to the observation of a successful AUTHORISATION of a
// payment that saved its card. It returns an error, so that the webhook is processed again, only
// while the event is younger than tokenWait and either the lookup failed for a reason that may
// pass or the webhook announced a stored card that the lookup does not show yet.
func (a *Adapter) attachSavedCard(ctx context.Context, conn sdk.Connection, kind eventKind, it notificationItem, o *sdk.Observation) error {
	if kind != evAuthorisation || it.Success != "true" || o.Payment == nil ||
		(o.Payment.State != sdk.AttemptAuthorized && o.Payment.State != sdk.AttemptSucceeded) {
		return nil
	}
	shopper, _ := splitReference(it.MerchantReference)
	tokShopper, addShopper := it.data("tokenization.shopperReference"), it.data("shopperReference")
	if (tokShopper != "" && tokShopper != shopper) || (addShopper != "" && addShopper != shopper) {
		return nil // a payment with a saved card or a mandate: its card has another shopper
	}
	hinted := it.data("metadata."+metaSave) == "1" || tokShopper == shopper || addShopper == shopper
	storedID := it.data("tokenization.storedPaymentMethodId")
	if !hinted && storedID == "" {
		return nil
	}
	retry := tokenWaitOpen(conn, it)
	cards, err := a.storedCards(ctx, conn, shopper)
	if err != nil {
		if retry && transient(err) {
			return notYet(fmt.Errorf("adyen webhook: look up the saved card: %w", err))
		}
		a.warn(ctx, "adyen: saved card not looked up; the payment is applied without it", err)
		return nil
	}
	tok := savedToken(cards, shopper, storedID)
	if tok == nil {
		if retry && hinted && storedID != "" {
			return notYet(errors.New("adyen webhook: the stored card is not visible yet"))
		}
		return nil
	}
	o.Payment.SavedMethodToken = tok
	return nil
}

// notYet marks a webhook that must be parsed again because Adyen could not show its card yet. The
// class tells the core that this may pass (internal/webhooks parseFailure), so the retries share
// nothing with the few a malformed payload gets; tokenWait still bounds them.
func notYet(err error) error {
	return &sdk.AdapterError{Class: sdk.ErrProviderUnavailable, ReachedProvider: sdk.ReachMaybe, Err: err}
}

// tokenWaitOpen reports whether the event is young enough to wait for its card. eventDate is
// unsigned, but it only decides whether to try again. A date further ahead than tokenWait (a
// clock that is far off) is not waited for: the webhook's last parse try must apply the payment.
func tokenWaitOpen(conn sdk.Connection, it notificationItem) bool {
	t, err := time.Parse(time.RFC3339, it.EventDate)
	age := conn.Now().Sub(t)
	return err == nil && age > -tokenWait && age < tokenWait
}

// transient reports a lookup failure that may pass. A missing role or a refused request will not.
func transient(err error) bool {
	switch sdk.AsAdapterError(err).Class {
	case sdk.ErrAuthentication, sdk.ErrBadRequest, sdk.ErrNotFound, sdk.ErrUnsupported:
		return false
	}
	return true
}

func (a *Adapter) warn(ctx context.Context, msg string, err error) {
	if a.logger != nil {
		a.logger.WarnContext(ctx, msg, "error_class", sdk.AsAdapterError(err).Class.String())
	}
}

// RemoveMethod implements sdk.MethodRemover: DELETE /storedPaymentMethods/{id}. Adyen keeps no
// customer record apart from the stored card, so EraseCustomer needs nothing more. Adyen does not
// document its answer for a card that is already gone [Unverified], so a refusal is checked by
// listing the shopper's cards, as RevokeMandate does.
func (a *Adapter) RemoveMethod(ctx context.Context, conn sdk.Connection, ref sdk.SavedMethodRef) error {
	if ref.Token == "" {
		return nil
	}
	if ref.ProviderCustomerID == "" || isMandate(ref.ProviderCustomerID) {
		return badRequest("removing a saved card needs its own shopperReference")
	}
	q, err := shopperQuery(conn, ref.ProviderCustomerID)
	if err != nil {
		return err
	}
	_, _, err = a.request(ctx, conn, http.MethodDelete, "/storedPaymentMethods/"+url.PathEscape(ref.Token)+q, nil, "")
	if ae := sdk.AsAdapterError(err); err != nil {
		if ae.Class != sdk.ErrBadRequest && ae.Class != sdk.ErrNotFound || ae.ReachedProvider == sdk.ReachNo {
			return err
		}
		cards, lerr := a.storedCards(ctx, conn, ref.ProviderCustomerID)
		if lerr != nil {
			return err
		}
		for _, c := range cards {
			if c.ID == ref.Token {
				return err
			}
		}
	}
	return nil
}
