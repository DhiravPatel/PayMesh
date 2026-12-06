package phonepe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// merchantTransactionId constraints [Unverified]: ≤ 38 chars of letters, digits, '_' and '-'.
const (
	maxReference     = 38
	referenceCharset = `^[A-Za-z0-9_-]{1,38}$`
)

var referenceRe = regexp.MustCompile(referenceCharset)

const (
	apiPay    = "/pg/v1/pay"
	apiRefund = "/pg/v1/refund"
)

func statusPath(merchantID, mtid string) string {
	return "/pg/v1/status/" + url.PathEscape(merchantID) + "/" + url.PathEscape(mtid)
}

type payPayload struct {
	MerchantID            string         `json:"merchantId"`
	MerchantTransactionID string         `json:"merchantTransactionId"`
	MerchantUserID        string         `json:"merchantUserId"`
	Amount                int64          `json:"amount"`
	RedirectURL           string         `json:"redirectUrl,omitempty"`
	RedirectMode          string         `json:"redirectMode,omitempty"`
	CallbackURL           string         `json:"callbackUrl,omitempty"`
	MobileNumber          string         `json:"mobileNumber,omitempty"`
	PaymentInstrument     map[string]any `json:"paymentInstrument"`
}

func validateMoney(m sdk.Money) error {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return badRequest("%v", err)
	}
	if m.Currency != "INR" { // PhonePe PG settles INR only [Unverified]
		return badRequest("unsupported currency %q", m.Currency)
	}
	return nil
}

func validateReference(ref string) error {
	if !referenceRe.MatchString(ref) {
		return badRequest("provider reference must match %s", referenceCharset)
	}
	return nil
}

// merchantUserID derives the required merchantUserId deterministically from the payment
// reference ("pm" + 34 hex chars of SHA-256 = 36 chars). Refund requests carry no customer,
// so a value derivable from the payment reference keeps pay and refund consistent and avoids
// forwarding tenant customer IDs to the provider.
func merchantUserID(paymentRef string) string {
	return "pm" + sdk.SHA256Hex(paymentRef)[:34]
}

// mobileDigits returns a 10-digit Indian mobile number, or "" when the phone does not look
// like one (the field is optional) [Unverified format].
func mobileDigits(phone string) string {
	var b strings.Builder
	for _, r := range phone {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	d := b.String()
	if len(d) == 12 && strings.HasPrefix(d, "91") {
		d = d[2:]
	}
	if len(d) != 10 {
		return ""
	}
	return d
}

func instrumentFor(conn sdk.Connection, m sdk.PaymentMethod) (map[string]any, error) {
	if m.Type != sdk.MethodUPI {
		return map[string]any{"type": "PAY_PAGE"}, nil
	}
	switch m.Flow() {
	case "intent":
		in := map[string]any{"type": "UPI_INTENT"}
		if app := conn.Setting("upi_target_app", ""); app != "" {
			in["targetApp"] = app
		}
		return in, nil
	case "qr":
		return map[string]any{"type": "UPI_QR"}, nil
	case "collect":
		if m.UPI == nil || m.UPI.VPA == "" {
			return nil, badRequest("UPI collect requires a VPA")
		}
		return map[string]any{"type": "UPI_COLLECT", "vpa": m.UPI.VPA}, nil
	}
	return nil, badRequest("unsupported UPI flow %q", m.Flow())
}

// CreatePayment calls /pg/v1/pay with merchantTransactionId = ProviderReference.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	instr, err := instrumentFor(conn, req.Method)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	c, err := loadCreds(ctx, conn)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	notify := req.NotifyURL
	if notify == "" {
		notify = conn.NotifyURL
	}
	p := payPayload{
		MerchantID: c.merchantID, MerchantTransactionID: req.ProviderReference,
		MerchantUserID: merchantUserID(req.ProviderReference), Amount: req.Amount.Amount,
		RedirectURL: req.ReturnURL, RedirectMode: conn.Setting("redirect_mode", "REDIRECT"),
		CallbackURL: notify, PaymentInstrument: instr,
	}
	if req.Customer != nil {
		p.MobileNumber = mobileDigits(req.Customer.Phone)
	}
	env, err := a.call(ctx, conn, c, "create_payment", "POST", apiPay, p)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	now := conn.Now()
	if !env.Success {
		// A state code instead of PAYMENT_INITIATED: a definitive business outcome is reported
		// as an observation; anything else is a protocol surprise (ReachMaybe).
		if st, ok := paymentCodeMap.Lookup(env.Code); ok && st == sdk.AttemptFailed {
			d, _ := decodeData(env.Data)
			return paymentObservation(env, d, sdk.SourceSyncResponse, now), nil
		}
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, fmt.Errorf("phonepe create_payment: unexpected code %q", env.Code))
	}
	var d payData
	if len(env.Data) == 0 || json.Unmarshal(env.Data, &d) != nil {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("phonepe create_payment: missing or invalid data"))
	}
	obs := sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderStatusRaw: env.Code,
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        now,
	}
	ir := d.InstrumentResponse
	switch instr["type"] {
	case "PAY_PAGE":
		if ir.RedirectInfo.URL == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("phonepe create_payment: redirect url missing"))
		}
		method := strings.ToUpper(ir.RedirectInfo.Method)
		if method != "POST" {
			method = "GET"
		}
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionRedirect, Redirect: &sdk.RedirectAction{URL: ir.RedirectInfo.URL, Method: method}}
	case "UPI_INTENT":
		if ir.IntentURL == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("phonepe create_payment: intent url missing"))
		}
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionUPIIntent, UPIIntent: &sdk.UPIIntentAction{IntentURL: ir.IntentURL}}
	case "UPI_QR":
		if ir.QRData == "" {
			return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("phonepe create_payment: qr data missing"))
		}
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionUPIQR, UPIQR: &sdk.UPIQRAction{QRPayload: ir.QRData, ExpiresAt: req.ExpiresAt}}
	case "UPI_COLLECT":
		obs.NextAction = &sdk.NextAction{Type: sdk.NextActionUPICollectPending,
			UPICollectPending: &sdk.UPICollectAction{VPAMasked: sdk.MaskVPA(req.Method.UPI.VPA), ExpiresAt: req.ExpiresAt}}
	}
	return obs, nil
}

// status queries /pg/v1/status for a merchantTransactionId. TRANSACTION_NOT_FOUND — whether
// returned as a 2xx envelope or a 4xx — yields env.Code == codeNotFound and no error.
func (a *Adapter) status(ctx context.Context, conn sdk.Connection, op, mtid string) (apiResponse, txnData, error) {
	c, err := loadCreds(ctx, conn)
	if err != nil {
		return apiResponse{}, txnData{}, err
	}
	env, err := a.call(ctx, conn, c, op, "GET", statusPath(c.merchantID, mtid), nil)
	if isNotFound(err) {
		return apiResponse{Code: codeNotFound}, txnData{}, nil
	}
	if err != nil {
		return apiResponse{}, txnData{}, err
	}
	d, err := decodeData(env.Data)
	if err != nil {
		return apiResponse{}, txnData{}, sdk.ProtocolError(200, fmt.Errorf("phonepe %s: decode data: %w", op, err))
	}
	if d.MerchantTransactionID != "" && d.MerchantTransactionID != mtid {
		return apiResponse{}, txnData{}, sdk.ProtocolError(200, errors.New("phonepe "+op+": response for a different transaction"))
	}
	return env, d, nil
}

// GetPayment resolves the attempt by merchantTransactionId (our reference), so lost create
// responses need nothing else.
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if err := validateReference(ref.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	env, d, err := a.status(ctx, conn, "get_payment", ref.ProviderReference)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	return paymentObservation(env, d, sdk.SourceStatusInquiry, conn.Now()), nil
}
