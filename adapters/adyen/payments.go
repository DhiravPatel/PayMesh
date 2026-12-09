package adyen

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

type sessionRequest struct {
	MerchantAccount       string            `json:"merchantAccount"`
	Amount                amount            `json:"amount"`
	Reference             string            `json:"reference"`
	ReturnURL             string            `json:"returnUrl"`
	CountryCode           string            `json:"countryCode,omitempty"`
	Mode                  string            `json:"mode,omitempty"`
	Channel               string            `json:"channel,omitempty"`
	AllowedPaymentMethods []string          `json:"allowedPaymentMethods,omitempty"`
	AdditionalData        map[string]string `json:"additionalData,omitempty"`
	Metadata              map[string]string `json:"metadata,omitempty"`
	AuthenticationData    *authData         `json:"authenticationData,omitempty"`
	ShopperStatement      string            `json:"shopperStatement,omitempty"`

	// Mandates only.
	ExpiresAt                string `json:"expiresAt,omitempty"`
	ShopperReference         string `json:"shopperReference,omitempty"`
	ShopperInteraction       string `json:"shopperInteraction,omitempty"`
	RecurringProcessingModel string `json:"recurringProcessingModel,omitempty"`
	StorePaymentMethodMode   string `json:"storePaymentMethodMode,omitempty"`

	// Cards only.
	BillingAddress     *address                     `json:"billingAddress,omitempty"`
	DeliveryAddress    *address                     `json:"deliveryAddress,omitempty"`
	InstallmentOptions map[string]installmentOption `json:"installmentOptions,omitempty"`
}

// authData is the Checkout API authenticationData object (only the field we set).
type authData struct {
	// AttemptAuthentication "always" attempts 3D Secure 2 regardless of Dynamic 3D Secure rules
	// ("This overrides your Dynamic 3D Secure settings", Adyen Checkout API reference). We send it
	// only for CreatePaymentRequest.RequestThreeDS (contract 2.1); otherwise the account's
	// Dynamic 3DS rules decide, as before.
	AttemptAuthentication string `json:"attemptAuthentication,omitempty"`
}

type paymentRequest struct {
	MerchantAccount string            `json:"merchantAccount"`
	Amount          amount            `json:"amount"`
	Reference       string            `json:"reference"`
	ReturnURL       string            `json:"returnUrl,omitempty"`
	CountryCode     string            `json:"countryCode,omitempty"`
	Channel         string            `json:"channel,omitempty"`
	PaymentMethod   map[string]string `json:"paymentMethod"`
	AdditionalData  map[string]string `json:"additionalData,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	// ShopperStatement: at most 22 characters on the customer's bank statement.
	ShopperStatement string `json:"shopperStatement,omitempty"`

	// Mandate debits and saved cards only.
	ShopperReference         string    `json:"shopperReference,omitempty"`
	ShopperInteraction       string    `json:"shopperInteraction,omitempty"`
	RecurringProcessingModel string    `json:"recurringProcessingModel,omitempty"`
	AuthenticationData       *authData `json:"authenticationData,omitempty"`
}

var shopperStatementRe = regexp.MustCompile(`^[A-Za-z0-9.,'_?+*/ -]{1,22}$`)

// shopperStatement returns the descriptor if Adyen accepts its characters, "" otherwise (the
// account's own statement then applies: a descriptor must not fail the payment).
func shopperStatement(s string) string {
	if !shopperStatementRe.MatchString(s) {
		return ""
	}
	return s
}

type sessionResponse struct {
	ID          string `json:"id"`
	SessionData string `json:"sessionData"`
	URL         string `json:"url"`
	ExpiresAt   string `json:"expiresAt"`
}

type paymentResponse struct {
	ResultCode        string          `json:"resultCode"`
	PSPReference      string          `json:"pspReference"`
	MerchantReference string          `json:"merchantReference"`
	RefusalReason     string          `json:"refusalReason"`
	RefusalReasonCode string          `json:"refusalReasonCode"`
	AdditionalData    map[string]any  `json:"additionalData"`
	Action            json.RawMessage `json:"action"`
}

type action struct {
	Type   string            `json:"type"`
	URL    string            `json:"url"`
	Method string            `json:"method"`
	Data   map[string]string `json:"data"`
}

type modificationRequest struct {
	MerchantAccount      string  `json:"merchantAccount"`
	Amount               *amount `json:"amount,omitempty"`
	Reference            string  `json:"reference,omitempty"`
	MerchantRefundReason string  `json:"merchantRefundReason,omitempty"`
}

type modificationResponse struct {
	PSPReference        string `json:"pspReference"`
	PaymentPSPReference string `json:"paymentPspReference"`
	Reference           string `json:"reference"`
	Status              string `json:"status"`
}

// CreatePayment implements sdk.Provider.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	ma, err := merchantAccount(conn)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.ProviderReference == "" || len(req.ProviderReference) > referenceMaxLen {
		return sdk.PaymentObservation{}, badRequest("provider reference empty or longer than %d", referenceMaxLen)
	}
	if req.ReturnURL == "" {
		return sdk.PaymentObservation{}, badRequest("return url required")
	}
	amt, err := toAdyenAmount(req.Amount)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("amount: %v", err)
	}
	var additional map[string]string
	if req.CaptureMethod == sdk.CaptureManual {
		// Overrides the account's capture setting for this payment
		// (https://docs.adyen.com/online-payments/capture, 2026-12-08).
		additional = map[string]string{"manualCapture": "true"}
	}
	meta := metadata(req.ProviderReference, req.CaptureMethod, savesCard(req), req.Metadata)
	reference := req.ProviderReference
	if req.CaptureMethod == sdk.CaptureManual {
		reference += refManual
	}
	session := sessionRequest{MerchantAccount: ma, Amount: amt, Reference: reference,
		ReturnURL: req.ReturnURL, Channel: "Web", AdditionalData: additional, Metadata: meta,
		ShopperStatement: shopperStatement(req.StatementDescriptor)}

	flow := req.Method.Flow()
	switch req.Method.Type {
	case sdk.MethodCard:
		session.AllowedPaymentMethods = []string{"scheme"}
		session.BillingAddress, session.DeliveryAddress = toAddress(req.BillingAddress), toAddress(req.ShippingAddress)
		session.InstallmentOptions = installments(req)
		if req.RequestThreeDS {
			// 3DS re-attempt after an authentication_required soft decline (06 §6.9.5).
			session.AuthenticationData = &authData{AttemptAuthentication: "always"}
		}
		if flow == "token" {
			pr := paymentRequest{MerchantAccount: ma, Amount: amt, Reference: reference, AdditionalData: additional,
				Metadata: meta, ShopperStatement: session.ShopperStatement}
			return a.payWithSavedCard(ctx, conn, req, pr, idem)
		}
		if savesCard(req) {
			if err := saveCard(&session, req); err != nil {
				return sdk.PaymentObservation{}, err
			}
		}
		switch flow {
		case "sdk":
			return a.createSession(ctx, conn, session, idem)
		case "hosted":
			session.Mode = "hosted"
			return a.createSession(ctx, conn, session, idem)
		}
		return sdk.PaymentObservation{}, unsupported("card flow %q", flow)
	case sdk.MethodWallet:
		w := ""
		if req.Method.Wallet != nil {
			w = req.Method.Wallet.Provider
		}
		t, ok := walletTypes[w]
		if !ok {
			return sdk.PaymentObservation{}, unsupported("wallet %q", w)
		}
		session.AllowedPaymentMethods = []string{t}
		return a.createSession(ctx, conn, session, idem)
	case sdk.MethodInternationalAPM:
		spec, ok := apmTable[flow]
		if !ok {
			return sdk.PaymentObservation{}, unsupported("apm %q", flow)
		}
		if spec.currencies != nil && !slices.Contains(spec.currencies, req.Amount.Currency) {
			return sdk.PaymentObservation{}, unsupported("apm %s does not support %s", flow, req.Amount.Currency)
		}
		if spec.direct {
			if req.CaptureMethod == sdk.CaptureManual {
				return sdk.PaymentObservation{}, unsupported("apm %s does not support manual capture", flow)
			}
			session.Reference += refDirect
		}
		if !spec.redirect {
			session.AllowedPaymentMethods = []string{spec.adyenType}
			session.CountryCode = spec.country
			return a.createSession(ctx, conn, session, idem)
		}
		pr := paymentRequest{MerchantAccount: ma, Amount: amt, Reference: session.Reference,
			ReturnURL: req.ReturnURL, CountryCode: spec.country, Channel: "Web",
			PaymentMethod: map[string]string{"type": spec.adyenType}, AdditionalData: additional, Metadata: meta,
			ShopperStatement: shopperStatement(req.StatementDescriptor)}
		return a.createPayment(ctx, conn, pr, idem, req.Amount)
	}
	return sdk.PaymentObservation{}, unsupported("method %q", req.Method.Type)
}

// createSession starts a Drop-in (embedded) or hosted checkout session.
func (a *Adapter) createSession(ctx context.Context, conn sdk.Connection, s sessionRequest, idem string) (sdk.PaymentObservation, error) {
	var ck string
	if s.Mode != "hosted" {
		var err error
		if ck, err = clientKey(ctx, conn); err != nil { // before the call: no orphan sessions
			return sdk.PaymentObservation{}, err
		}
	}
	_, body, err := a.call(ctx, conn, "/sessions", s, idem)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	var r sessionResponse
	if err := json.Unmarshal(body, &r); err != nil || r.ID == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusCreated, errors.New("adyen: unparseable session"))
	}
	obs := sdk.PaymentObservation{State: sdk.AttemptRequiresAction, ProviderOrderID: r.ID,
		ProviderStatusRaw: "session_created", ObservedAt: conn.Now(), Source: sdk.SourceSyncResponse}
	if s.Mode == "hosted" {
		if r.URL == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusCreated, errors.New("adyen: hosted session without url"))
		}
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect,
			Redirect: &sdk.RedirectAction{URL: r.URL, Method: http.MethodGet}}
		return obs, nil
	}
	if r.SessionData == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusCreated, errors.New("adyen: session without sessionData"))
	}
	payload := map[string]any{
		"session_id": r.ID, "session_data": r.SessionData, "client_key": ck,
		"environment": clientEnvironment(conn),
	}
	if len(s.AllowedPaymentMethods) == 1 {
		payload["payment_method_type"] = s.AllowedPaymentMethods[0]
	}
	obs.NextAction = &sdk.NextAction{Type: sdk.NextActionSDKHandoff,
		SDKHandoff: &sdk.SDKHandoffAction{Provider: Code, ClientPayload: payload}}
	return obs, nil
}

// createPayment calls /payments for redirect APMs. A refusal is an observation, not an error.
func (a *Adapter) createPayment(ctx context.Context, conn sdk.Connection, pr paymentRequest, idem string, m sdk.Money) (sdk.PaymentObservation, error) {
	_, body, err := a.call(ctx, conn, "/payments", pr, idem)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	var r paymentResponse
	if err := json.Unmarshal(body, &r); err != nil || r.ResultCode == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("adyen: unparseable payment response"))
	}
	obs := mapPaymentResult(conn, r, captureFor(conn, pr.Reference), m)
	if obs.State == sdk.AttemptRequiresAction && len(r.Action) > 0 && string(r.Action) != "null" {
		var act action
		if json.Unmarshal(r.Action, &act) == nil && act.Type == "redirect" && act.URL != "" {
			method := strings.ToUpper(act.Method)
			if method != http.MethodPost {
				method = http.MethodGet
			}
			obs.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect,
				Redirect: &sdk.RedirectAction{URL: act.URL, Method: method, FormFields: act.Data}}
		} else {
			var raw map[string]any
			_ = json.Unmarshal(r.Action, &raw)
			ck, _ := clientKey(ctx, conn) // optional: only needed by Components to handle the action
			obs.NextAction = &sdk.NextAction{Type: sdk.NextActionSDKHandoff, SDKHandoff: &sdk.SDKHandoffAction{
				Provider: Code, ClientPayload: map[string]any{"action": raw, "client_key": ck,
					"environment": clientEnvironment(conn)}}}
		}
	}
	return obs, nil
}

// mapPaymentResult maps a synchronous /payments result.
func mapPaymentResult(conn sdk.Connection, r paymentResponse, cm sdk.CaptureMethod, m sdk.Money) sdk.PaymentObservation {
	state, ok := resultCodes.Lookup(r.ResultCode)
	if !ok {
		state = sdk.AttemptUnknown
	}
	if r.ResultCode == "Authorised" {
		state = authorisedState(cm)
	}
	obs := sdk.PaymentObservation{State: state, ProviderPaymentID: r.PSPReference, ProviderStatusRaw: r.ResultCode,
		ObservedAt: conn.Now(), Source: sdk.SourceSyncResponse}
	if state == sdk.AttemptFailed && rescued(r.AdditionalData) {
		state, obs.State = sdk.AttemptProcessing, sdk.AttemptProcessing
	}
	switch state {
	case sdk.AttemptAuthorized:
		obs.AmountAuthorized = m.Amount
	case sdk.AttemptSucceeded:
		obs.AmountAuthorized, obs.AmountCaptured = m.Amount, m.Amount
	case sdk.AttemptFailed:
		obs.Failure = refusal(r.RefusalReasonCode, r.RefusalReason, r.ResultCode)
	case sdk.AttemptCancelled:
		obs.Failure = sdk.NewFailure(sdk.FailCancelled, r.ResultCode, "payment cancelled")
	}
	return obs
}

func refusal(code, reason, fallback string) *sdk.Failure {
	msg := sdk.RedactPANs(truncate(reason, 200))
	if code != "" && code != "0" { // 0: Adyen has no code, only the text
		f, _ := refusalReasonCodes.Map(code, msg)
		return f
	}
	if reason != "" {
		f, _ := refusalReasons.Map(reason, msg)
		return f
	}
	if fallback == "Error" {
		return sdk.NewFailure(sdk.FailProcessingError, fallback, "payment error")
	}
	f, _ := refusalReasons.Map(fallback, "")
	return f
}

// authorisedState: with automatic capture an Authorised payment is treated as succeeded
// (Adyen captures it without further action); with manual capture it is authorized.
func authorisedState(cm sdk.CaptureMethod) sdk.AttemptState {
	if cm == sdk.CaptureManual {
		return sdk.AttemptAuthorized
	}
	return sdk.AttemptSucceeded
}

// Reference suffixes. The merchant reference is the only field of ours that a webhook returns
// under its signature, so it carries what decides whether an AUTHORISATION means authorized or
// succeeded. Metadata cannot: for 3D Secure payments Adyen includes it only when a webhook
// setting is on (https://docs.adyen.com/development-resources/webhooks/webhook-types/additional-settings,
// 2026-12-08), and without it an uncaptured payment would be reported as paid.
const (
	refManual = "-manual" // manual capture was requested for this payment
	refDirect = "-direct" // the method captures at once, whatever the account setting
)

// splitReference returns the PayMesh reference and the suffix of a merchantReference.
func splitReference(s string) (ref, suffix string) {
	for _, x := range []string{refManual, refDirect} {
		if r, ok := strings.CutSuffix(s, x); ok {
			return r, x
		}
	}
	return s, ""
}

// captureFor returns the effective capture mode of a payment: from its reference, else the
// merchant account's configured mode (setting capture_mode).
func captureFor(conn sdk.Connection, merchantReference string) sdk.CaptureMethod {
	switch _, suffix := splitReference(merchantReference); {
	case suffix == refDirect:
		return sdk.CaptureAutomatic
	case suffix == refManual || conn.Setting("capture_mode", "automatic") == "manual":
		return sdk.CaptureManual
	}
	return sdk.CaptureAutomatic
}

// GetPayment implements sdk.Provider. The Checkout API has no general payment lookup, so this
// always returns ErrUnsupported (ReachNo); the core resolves via idempotent replay and webhooks.
func (a *Adapter) GetPayment(_ context.Context, _ sdk.Connection, _ sdk.PaymentRef) (sdk.PaymentObservation, error) {
	return sdk.PaymentObservation{}, unsupported("no payment status inquiry in Checkout API")
}

// GetRefund implements sdk.Provider; unsupported for the same reason as GetPayment.
func (a *Adapter) GetRefund(_ context.Context, _ sdk.Connection, _ sdk.RefundRef) (sdk.RefundObservation, error) {
	return sdk.RefundObservation{}, unsupported("no refund status inquiry in Checkout API")
}

// Capture implements sdk.Capturer: POST /payments/{pspReference}/captures. Asynchronous: the
// observation is processing; CAPTURE webhooks carry the result.
func (a *Adapter) Capture(ctx context.Context, conn sdk.Connection, req sdk.CaptureRequest) (sdk.PaymentObservation, error) {
	m := req.Amount
	if m.Amount == 0 {
		m = req.Payment.Amount // Adyen requires an explicit amount; default to the full payment
	}
	amt, err := toAdyenAmount(m)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("capture amount: %v", err)
	}
	return a.modify(ctx, conn, req.OperationID, req.Payment, "captures",
		modificationRequest{Amount: &amt, Reference: req.Payment.ProviderReference})
}

// Void implements sdk.Voider: POST /payments/{pspReference}/cancels (asynchronous).
func (a *Adapter) Void(ctx context.Context, conn sdk.Connection, req sdk.VoidRequest) (sdk.PaymentObservation, error) {
	return a.modify(ctx, conn, req.OperationID, req.Payment, "cancels",
		modificationRequest{Reference: req.Payment.ProviderReference})
}

func (a *Adapter) modify(ctx context.Context, conn sdk.Connection, op string, ref sdk.PaymentRef, kind string, body modificationRequest) (sdk.PaymentObservation, error) {
	idem, err := idempotencyKey(op)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if ref.ProviderPaymentID == "" {
		return sdk.PaymentObservation{}, badRequest("%s needs the payment pspReference", kind)
	}
	if body.MerchantAccount, err = merchantAccount(conn); err != nil {
		return sdk.PaymentObservation{}, err
	}
	_, b, err := a.call(ctx, conn, "/payments/"+url.PathEscape(ref.ProviderPaymentID)+"/"+kind, body, idem)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	var r modificationResponse
	if err := json.Unmarshal(b, &r); err != nil || r.Status == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(http.StatusCreated, errors.New("adyen: unparseable modification response"))
	}
	state, ok := modificationStatuses.Lookup(r.Status)
	if !ok {
		state = sdk.AttemptUnknown
	}
	return sdk.PaymentObservation{State: state, ProviderPaymentID: ref.ProviderPaymentID,
		ProviderStatusRaw: strings.TrimSuffix(kind, "s") + ":" + r.Status,
		ObservedAt:        conn.Now(), Source: sdk.SourceSyncResponse}, nil
}

// merchantRefundReasons maps PayMesh refund reasons to Adyen merchantRefundReason.
var merchantRefundReasons = map[string]string{
	"duplicate": "DUPLICATE", "fraudulent": "FRAUD", "requested_by_customer": "CUSTOMER REQUEST",
}

// CreateRefund implements sdk.Provider: POST /payments/{pspReference}/refunds (asynchronous;
// REFUND webhooks carry the result).
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	ma, err := merchantAccount(conn)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	if req.Payment.ProviderPaymentID == "" {
		return sdk.RefundObservation{}, badRequest("refund needs the payment pspReference")
	}
	if req.ProviderReference == "" || len(req.ProviderReference) > referenceMaxLen {
		return sdk.RefundObservation{}, badRequest("refund reference empty or too long")
	}
	amt, err := toAdyenAmount(req.Amount)
	if err != nil {
		return sdk.RefundObservation{}, badRequest("amount: %v", err)
	}
	body := modificationRequest{MerchantAccount: ma, Amount: &amt, Reference: req.ProviderReference,
		MerchantRefundReason: merchantRefundReasons[req.Reason]}
	_, b, err := a.call(ctx, conn, "/payments/"+url.PathEscape(req.Payment.ProviderPaymentID)+"/refunds", body, idem)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	var r modificationResponse
	if err := json.Unmarshal(b, &r); err != nil || r.Status == "" || r.PSPReference == "" {
		return sdk.RefundObservation{}, sdk.ProtocolError(http.StatusCreated, errors.New("adyen: unparseable refund response"))
	}
	state := sdk.RefundUnknown
	if r.Status == "received" {
		state = sdk.RefundProcessing
	}
	return sdk.RefundObservation{State: state, ProviderRefundID: r.PSPReference, ProviderStatusRaw: r.Status,
		Amount: req.Amount, ObservedAt: conn.Now(), Source: sdk.SourceSyncResponse}, nil
}

// ---- helpers ----

func clientKey(ctx context.Context, conn sdk.Connection) (string, error) {
	k, err := sdk.GetString(ctx, conn.Credentials, credClientKey)
	if err != nil || k == "" {
		return "", badRequest("client_key credential required for Drop-in")
	}
	return k, nil
}

func clientEnvironment(conn sdk.Connection) string {
	def := "test"
	if conn.Environment == sdk.EnvLive {
		def = "live"
	}
	return conn.Setting("client_environment", def)
}

// metadata builds Adyen metadata: paymesh_ref, the requested capture mode, the saved-card hint
// (see saved.go), and forwarded keys. Adyen limits metadata to 20 keys, keys to 20 and values to
// 80 characters; oversize entries are skipped (JSON map encoding sorts keys, so the body is
// deterministic).
func metadata(ref string, cm sdk.CaptureMethod, save bool, extra map[string]string) map[string]string {
	out := map[string]string{metaRef: ref}
	if cm == sdk.CaptureManual {
		out[metaCapture] = "manual"
	}
	if save {
		out[metaSave] = "1"
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := extra[k]
		if k == "" || k == metaRef || k == metaCapture || k == metaSave || len(k) > 20 || len(v) > 80 || len(out) >= 20 {
			continue
		}
		out[k] = v
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
