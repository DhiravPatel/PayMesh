package phonepe

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Request limits [Verified 2026-12-08, api-reference/create-payment/initiate-payment and
// api-reference/refund].
const (
	maxReference     = 63 // merchantOrderId, merchantRefundId
	referenceCharset = `^[A-Za-z0-9_-]{1,63}$`
	minAmount        = 100 // paise; orders and refunds
	minExpiry        = 300 * time.Second
	maxExpiry        = 3600 * time.Second
)

var referenceRe = regexp.MustCompile(referenceCharset)

const (
	pathPay    = "/checkout/v2/pay"
	pathRefund = "/payments/v2/refund"
)

type payRequest struct {
	MerchantOrderID string       `json:"merchantOrderId"`
	Amount          int64        `json:"amount"`
	ExpireAfter     int64        `json:"expireAfter,omitempty"`
	PaymentFlow     paymentFlow  `json:"paymentFlow"`
	Prefill         *prefillUser `json:"prefillUserLoginDetails,omitempty"`
}

type paymentFlow struct {
	Type              string       `json:"type"`
	MerchantURLs      merchantURLs `json:"merchantUrls"`
	PaymentModeConfig *modeConfig  `json:"paymentModeConfig,omitempty"`
}

type merchantURLs struct {
	RedirectURL string `json:"redirectUrl"`
}

type modeConfig struct {
	Version string        `json:"version"`
	Enabled []paymentMode `json:"enabledPaymentModes"`
}

type paymentMode struct {
	Type  string   `json:"type"`
	Banks []string `json:"banks,omitempty"`
}

type prefillUser struct {
	PhoneNumber string `json:"phoneNumber"`
}

// modeTypes are the payment mode types of the V2 configuration [Verified 2026-12-08,
// api-reference/create-payment/configure-payment-modes]. UPI is not narrowed to a flow: PhonePe
// shows QR only on desktop and apps only on phones, so one flow alone can leave an empty page.
var modeTypes = map[sdk.MethodType]string{
	sdk.MethodUPI:        "UPI",
	sdk.MethodCard:       "CARD",
	sdk.MethodNetbanking: "NET_BANKING",
	sdk.MethodWallet:     "WALLET",
	sdk.MethodEMI:        "EMI",
}

// netbankingBanks are the bank codes PhonePe accepts [Verified 2026-12-08,
// api-reference/create-payment/supported-values]. They equal PayMesh's, except UCO Bank.
var netbankingBanks = strings.Fields(`HDFC ICIC SBIN UTIB KKBK PUNB BKID CNRB FDRL IOBA ORBC SIBL UBIN VIJB YESB BARB
	CBIN INDB IDFB JAKA KVBL NKGS SRCB TMBL ALLA ANDB CORP DCBL ESFB IBKL LAVB MAHB MSNU NICB RATN RNSB SCBL SYNB TBSB
	TJSB TNSC UTKS WBSC PSIB`)

func modeFor(m sdk.PaymentMethod) (paymentMode, error) {
	mode := paymentMode{Type: modeTypes[m.Type]}
	switch {
	case mode.Type == "":
		return mode, badRequest("unsupported payment method %q", m.Type)
	case m.Type == sdk.MethodUPI && m.Flow() == "collect":
		return mode, badRequest("UPI collect is not supported")
	case m.Type == sdk.MethodEMI && m.Flow() != "card":
		return mode, badRequest("only EMI on a card is supported")
	case m.Type == sdk.MethodWallet && m.Wallet != nil && m.Wallet.Provider != "" && m.Wallet.Provider != "phonepe":
		return mode, badRequest("only the PhonePe wallet is supported")
	case m.Type == sdk.MethodNetbanking && m.Netbanking != nil:
		// An unlisted bank would match nothing: let the customer choose instead.
		if code := m.Netbanking.BankCode; code == "UCBA" {
			mode.Banks = []string{"UCOBANK"}
		} else if slices.Contains(netbankingBanks, code) {
			mode.Banks = []string{code}
		}
	}
	return mode, nil
}

func validateMoney(m sdk.Money) error {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return badRequest("%v", err)
	}
	if m.Currency != "INR" {
		return badRequest("unsupported currency %q", m.Currency)
	}
	if m.Amount < minAmount {
		return badRequest("PhonePe takes amounts from %d paise", minAmount)
	}
	return nil
}

func validateReference(ref string) error {
	if !referenceRe.MatchString(ref) {
		return badRequest("provider reference must match %s", referenceCharset)
	}
	return nil
}

var mobileRe = regexp.MustCompile(`^(?:91|0)?([6-9][0-9]{9})$`)

// mobileNumber returns a 10-digit Indian mobile number, or "" for anything else: the field is an
// optional prefill and must not get an order rejected.
func mobileNumber(phone string) string {
	digits := strings.Map(func(r rune) rune {
		if strings.ContainsRune("+-() ", r) {
			return -1
		}
		return r
	}, phone)
	if m := mobileRe.FindStringSubmatch(digits); m != nil {
		return m[1]
	}
	return ""
}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// referenceTime returns the creation time in a PayMesh reference (prefix_ULID).
func referenceTime(ref string) (time.Time, bool) {
	_, id, ok := strings.Cut(ref, "_")
	if !ok || len(id) != 26 {
		return time.Time{}, false
	}
	var ms int64
	for i := 0; i < 10; i++ {
		d := strings.IndexByte(crockford, id[i])
		if d < 0 || (i == 0 && d > 7) {
			return time.Time{}, false
		}
		ms = ms<<5 | int64(d)
	}
	return time.UnixMilli(ms), true
}

// expireAfter is the order's lifetime in seconds within PhonePe's bounds, or 0 (PhonePe's
// default). It counts from the attempt's creation, not from now, so a resend sends the same bytes.
func expireAfter(ref string, expiresAt time.Time) int64 {
	created, ok := referenceTime(ref)
	if !ok || expiresAt.IsZero() {
		return 0
	}
	return int64(min(max(expiresAt.Sub(created), minExpiry), maxExpiry) / time.Second)
}

// CreatePayment creates a Standard Checkout order and redirects the customer to its page.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.ReturnURL == "" {
		return sdk.PaymentObservation{}, badRequest("return URL required (redirectUrl)")
	}
	mode, err := modeFor(req.Method)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	p := payRequest{
		MerchantOrderID: req.ProviderReference, Amount: req.Amount.Amount,
		ExpireAfter: expireAfter(req.ProviderReference, req.ExpiresAt),
		PaymentFlow: paymentFlow{Type: "PG_CHECKOUT", MerchantURLs: merchantURLs{RedirectURL: req.ReturnURL},
			PaymentModeConfig: &modeConfig{Version: "V2", Enabled: []paymentMode{mode}}},
	}
	if req.Customer != nil {
		if n := mobileNumber(req.Customer.Phone); n != "" {
			p.Prefill = &prefillUser{PhoneNumber: n}
		}
	}
	var r struct {
		OrderID     string `json:"orderId"`
		State       string `json:"state"`
		RedirectURL string `json:"redirectUrl"`
	}
	if err := a.call(ctx, conn, "create_payment", "POST", pathPay, p, &r); err != nil {
		if rejected(err) {
			return sdk.PaymentObservation{}, a.explainRejectedOrder(ctx, conn, req.ProviderReference, sdk.AsAdapterError(err))
		}
		return sdk.PaymentObservation{}, err
	}
	if u, err := url.Parse(r.RedirectURL); err != nil || u.Scheme != "https" || u.Host == "" {
		return sdk.PaymentObservation{}, sdk.ProtocolError(200, errors.New("phonepe create_payment: redirect url missing"))
	}
	return sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderOrderID:   r.OrderID,
		ProviderStatusRaw: safeCode(r.State),
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        conn.Now(),
		NextAction: &sdk.NextAction{Type: sdk.NextActionRedirect,
			Redirect: &sdk.RedirectAction{URL: r.RedirectURL, Method: "GET"}},
	}, nil
}

// explainRejectedOrder decides what a rejected create means. PhonePe answers an invalid request
// and a repeated merchantOrderId with the same BAD_REQUEST, so a rejection is final only when
// PhonePe has no order for the reference. Otherwise an earlier send of this attempt went through,
// the customer may have paid, and the status inquiry decides.
func (a *Adapter) explainRejectedOrder(ctx context.Context, conn sdk.Connection, ref string, ae *sdk.AdapterError) error {
	_, found, err := a.orderStatus(ctx, conn, "create_payment", ref)
	if err != nil || found {
		ae.ReachedProvider, ae.NotProcessed = sdk.ReachMaybe, false
	}
	return ae
}

// orderStatus asks for the order of a reference with every payment attempt on it. found=false
// means PhonePe said there is no such order.
func (a *Adapter) orderStatus(ctx context.Context, conn sdk.Connection, op, ref string) (order, bool, error) {
	var o order
	err := a.call(ctx, conn, op, "GET", "/checkout/v2/order/"+url.PathEscape(ref)+"/status?details=true&errorContext=true", nil, &o)
	var ae *sdk.AdapterError
	if errors.As(err, &ae) && ae.ProviderCode == codeNoSuchOrder && rejected(err) {
		return order{}, false, nil
	}
	if err != nil {
		return order{}, false, err
	}
	if o.State == "" || (o.MerchantOrderID != "" && o.MerchantOrderID != ref) {
		return order{}, false, sdk.ProtocolError(200, fmt.Errorf("phonepe %s: response is not about this order", op))
	}
	return o, true, nil
}

// GetPayment asks for the order by our reference, so a lost create response needs nothing else.
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if err := validateReference(ref.ProviderReference); err != nil {
		return sdk.PaymentObservation{}, err
	}
	o, found, err := a.orderStatus(ctx, conn, "get_payment", ref.ProviderReference)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if !found {
		return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, ProviderStatusRaw: codeNoSuchOrder,
			Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
	}
	return paymentObservation(o, sdk.SourceStatusInquiry, conn.Now())
}
