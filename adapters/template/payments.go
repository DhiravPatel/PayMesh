package template

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

var referenceRe = regexp.MustCompile(referenceCharset)

// createPaymentBody is the provider's create-payment request.
// TEMPLATE: the provider's request shape.
type createPaymentBody struct {
	Reference   string `json:"reference"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	Method      string `json:"method"` // upi | card
	Flow        string `json:"flow"`   // intent | redirect
	Description string `json:"description,omitempty"`
	ReturnURL   string `json:"return_url,omitempty"`
	NotifyURL   string `json:"notify_url,omitempty"`
}

// methodFlows maps the normalized method and flow to the provider's method and flow names.
// TEMPLATE: one entry per method/flow declared in Capabilities.
var methodFlows = map[sdk.MethodType]map[string][2]string{
	sdk.MethodUPI:  {"intent": {"upi", "intent"}},
	sdk.MethodCard: {"hosted": {"card", "redirect"}},
}

func validateMoney(m sdk.Money) error {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return badRequest("%v", err)
	}
	if !slices.Contains(supportedCurrencies, m.Currency) {
		return badRequest("unsupported currency %q", m.Currency)
	}
	return nil
}

func validateReference(ref string) error {
	if !referenceRe.MatchString(ref) {
		return badRequest("reference must match %s", referenceCharset)
	}
	return nil
}

// CreatePayment creates a payment: UPI intent returns a upi_intent next action, card returns a
// redirect to the provider's hosted page. Everything is validated before any byte is sent, so
// a refusal here is ReachNo and the core may route elsewhere.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	mf, ok := methodFlows[req.Method.Type][req.Method.Flow()]
	if !ok {
		return sdk.PaymentObservation{}, unsupported("method %s flow %q not supported", req.Method.Type, req.Method.Flow())
	}
	if mf[1] == "redirect" && req.ReturnURL == "" {
		return sdk.PaymentObservation{}, badRequest("return URL required for redirect flows")
	}
	amount, err := formatAmount(req.Amount)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("%v", err)
	}
	notify := req.NotifyURL
	if notify == "" {
		notify = conn.NotifyURL
	}
	body := createPaymentBody{
		Reference: req.ProviderReference, Amount: amount, Currency: req.Amount.Currency,
		Method: mf[0], Flow: mf[1], Description: safeMessage(req.Description),
		ReturnURL: req.ReturnURL, NotifyURL: notify,
	}
	var p providerPayment
	if err := a.call(ctx, conn, "create_payment", http.MethodPost, "/v1/payments", body,
		idempotencyKey(req.OperationID, req.IdempotencyKey), &p); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if p.ID == "" || p.Reference != req.ProviderReference {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New(Code+": create response does not echo our reference"))
	}
	obs, err := paymentObservation(p, sdk.SourceSyncResponse, conn.Now())
	if err != nil {
		return sdk.PaymentObservation{}, sdk.AsAdapterError(err)
	}
	return obs, nil
}

// GetPayment is the status inquiry (CNF-STS): by provider ID when known, otherwise by our
// reference, which is what makes a lost create response recoverable (REQ-DOM-002). A 404 is a
// NotFound observation, not an error: the core applies the visibility delay.
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	var path string
	switch {
	case ref.ProviderPaymentID != "":
		path = "/v1/payments/" + url.PathEscape(ref.ProviderPaymentID)
	case ref.ProviderReference != "":
		if err := validateReference(ref.ProviderReference); err != nil {
			return sdk.PaymentObservation{}, err
		}
		path = "/v1/payments/by-reference/" + url.PathEscape(ref.ProviderReference)
	default:
		return sdk.PaymentObservation{}, badRequest("payment ref has neither a provider ID nor a reference")
	}
	var p providerPayment
	if err := a.call(ctx, conn, "get_payment", http.MethodGet, path, nil, "", &p); err != nil {
		if isNotFound(err) {
			return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
		}
		return sdk.PaymentObservation{}, err
	}
	obs, err := paymentObservation(p, sdk.SourceStatusInquiry, conn.Now())
	if err != nil {
		return sdk.PaymentObservation{}, sdk.AsAdapterError(err)
	}
	return obs, nil
}

// isNotFound reports whether err says the referenced object does not exist.
func isNotFound(err error) bool {
	var ae *sdk.AdapterError
	return errors.As(err, &ae) && ae.Class == sdk.ErrNotFound
}
