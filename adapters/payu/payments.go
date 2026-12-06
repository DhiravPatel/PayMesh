package payu

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// enforcePayMethods maps normalized method types to PayU's enforce_paymethod values
// [Unverified].
var enforcePayMethods = map[sdk.MethodType]string{
	sdk.MethodUPI:        "upi",
	sdk.MethodCard:       "creditcard|debitcard",
	sdk.MethodNetbanking: "netbanking",
	sdk.MethodWallet:     "cashcard",
	sdk.MethodEMI:        "emi",
}

// Field length bounds applied before hashing [Unverified exact PayU limits].
const (
	maxProductInfo = 100
	maxFirstName   = 60
)

// clean removes '|' (the hash separator) and control characters from a hashed field, so a
// customer-supplied value can never shift the hash chain, and bounds its length.
func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r == '|' || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if limit > 0 && len(s) > limit {
		s = s[:limit]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func validateMoney(m sdk.Money) error {
	if err := sdk.ValidateAmount(m.Amount); err != nil {
		return badRequest("%v", err)
	}
	if m.Currency != "INR" {
		return badRequest("unsupported currency %q", m.Currency)
	}
	return nil
}

// requestHash = sha512(key|txnid|amount|productinfo|firstname|email|udf1|udf2|udf3|udf4|udf5||||||SALT)
// [Verified 2026-12].
func requestHash(key, txnid, amount, productinfo, firstname, email string, udf [5]string, salt string) string {
	parts := []string{key, txnid, amount, productinfo, firstname, email,
		udf[0], udf[1], udf[2], udf[3], udf[4], "", "", "", "", "", salt}
	return sdk.SHA512Hex(strings.Join(parts, "|"))
}

// CreatePayment returns a redirect (form POST) to the PayU hosted page. With preflight_verify
// on (default), verify_payment is called first: if the txnid already has a transaction at PayU
// that transaction is reported instead of issuing a second form.
func (a *Adapter) CreatePayment(ctx context.Context, conn sdk.Connection, req sdk.CreatePaymentRequest) (sdk.PaymentObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.PaymentObservation{}, err
	}
	txnid, err := compactRef(req.ProviderReference, txnidMaxLen)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if req.ReturnURL == "" {
		return sdk.PaymentObservation{}, badRequest("return URL required (surl/furl)")
	}
	var cust sdk.Customer
	if req.Customer != nil {
		cust = *req.Customer
	}
	email := clean(cust.Email, 100)
	if email == "" {
		email = clean(conn.Setting("default_email", ""), 100)
	}
	if email == "" {
		return sdk.PaymentObservation{}, badRequest("PayU requires a customer email (or setting default_email)")
	}
	firstname := ""
	if f := strings.Fields(cust.Name); len(f) > 0 {
		firstname = clean(f[0], maxFirstName)
	}
	if firstname == "" {
		firstname = clean(conn.Setting("default_firstname", "Customer"), maxFirstName)
	}
	productinfo := clean(req.Description, maxProductInfo)
	if productinfo == "" {
		productinfo = clean(conn.Setting("default_productinfo", "PayMesh payment"), maxProductInfo)
	}
	phone := clean(cust.Phone, 20)
	if phone == "" {
		phone = clean(conn.Setting("default_phone", ""), 20)
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil {
		return sdk.PaymentObservation{}, badRequest("%v", err)
	}
	key, err := sdk.GetString(ctx, conn.Credentials, credKey)
	if err != nil || key == "" {
		return sdk.PaymentObservation{}, credentialError(credKey)
	}
	salt, err := sdk.GetString(ctx, conn.Credentials, credSalt)
	if err != nil || salt == "" {
		return sdk.PaymentObservation{}, credentialError(credSalt)
	}

	if conn.Setting("preflight_verify", "true") != "false" {
		obs, found, err := a.verify(ctx, conn, "create_payment", txnid)
		if err != nil {
			return sdk.PaymentObservation{}, err
		}
		if found {
			obs.Source = sdk.SourceSyncResponse
			return obs, nil
		}
	}

	udf := [5]string{clean(req.ProviderReference, 255)}
	fields := map[string]string{
		"key":         key,
		"txnid":       txnid,
		"amount":      amount,
		"productinfo": productinfo,
		"firstname":   firstname,
		"email":       email,
		"surl":        req.ReturnURL,
		"furl":        req.ReturnURL,
		"udf1":        udf[0],
		"udf2":        udf[1],
		"udf3":        udf[2],
		"udf4":        udf[3],
		"udf5":        udf[4],
		"hash":        requestHash(key, txnid, amount, productinfo, firstname, email, udf, salt),
	}
	if phone != "" {
		fields["phone"] = phone
	}
	if pm := enforcePayMethods[req.Method.Type]; pm != "" {
		fields["enforce_paymethod"] = pm
	}
	return sdk.PaymentObservation{
		State:             sdk.AttemptRequiresAction,
		ProviderStatusRaw: "form_issued",
		Source:            sdk.SourceSyncResponse,
		ObservedAt:        conn.Now(),
		NextAction: &sdk.NextAction{
			Type:     sdk.NextActionRedirect,
			Redirect: &sdk.RedirectAction{URL: paymentURL(conn.Environment), Method: "POST", FormFields: fields},
		},
	}, nil
}

// GetPayment runs verify_payment by txnid (derived from the ProviderReference).
func (a *Adapter) GetPayment(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (sdk.PaymentObservation, error) {
	if ref.ProviderReference == "" {
		return sdk.PaymentObservation{}, badRequest("payment ref has no reference (PayU status is by txnid only)")
	}
	txnid, err := compactRef(ref.ProviderReference, txnidMaxLen)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	obs, found, err := a.verify(ctx, conn, "get_payment", txnid)
	if err != nil {
		return sdk.PaymentObservation{}, err
	}
	if !found {
		return sdk.PaymentObservation{State: sdk.AttemptUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
	}
	return obs, nil
}

// verify calls verify_payment for one txnid. found=false means PayU reported "Not Found".
func (a *Adapter) verify(ctx context.Context, conn sdk.Connection, op, txnid string) (sdk.PaymentObservation, bool, error) {
	var r verifyResponse
	if err := a.postservice(ctx, conn, op, "verify_payment", []string{txnid}, &r); err != nil {
		return sdk.PaymentObservation{}, false, err
	}
	d, ok := r.details()[txnid]
	if !ok {
		if r.Status.String() == "0" {
			return sdk.PaymentObservation{}, false, statusZeroError(op, r.Msg)
		}
		return sdk.PaymentObservation{}, false, sdk.ProtocolError(200, fmt.Errorf("payu %s: transaction_details missing for txnid", op))
	}
	if d.notFound() {
		return sdk.PaymentObservation{}, false, nil
	}
	obs, err := detailObservation(d, sdk.SourceStatusInquiry, conn.Now())
	if err != nil {
		return sdk.PaymentObservation{}, false, sdk.ProtocolError(200, err)
	}
	return obs, true, nil
}
