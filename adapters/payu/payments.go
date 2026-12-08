package payu

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// enforcePayMethods maps normalized method types to PayU's enforce_paymethod categories
// [Verified 2026-12-08, docs/payu-payment-page-customization]. EMI narrows to plans (emi.go).
var enforcePayMethods = map[sdk.MethodType]string{
	sdk.MethodUPI:        "upi|upicc",
	sdk.MethodCard:       "creditcard|debitcard",
	sdk.MethodNetbanking: "netbanking",
	sdk.MethodWallet:     "cashcard",
	sdk.MethodEMI:        emiCategory,
}

// Field length bounds [Verified 2026-12-08, reference/addl_info-payment-apis].
const (
	maxProductInfo   = 100
	maxFirstName     = 60
	maxFirstNameTest = 20 // the test environment takes less
	maxLastName      = 20
	maxEmail         = 50
	maxPhone         = 50
	maxAddressLine   = 100
	maxPlace         = 50 // city, state
	maxZip           = 20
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

// validEmail returns the address PayU is given, or "". An address is never shortened or cleaned:
// that would make it somebody else's.
func validEmail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxEmail || !strings.Contains(s, "@") || clean(s, 0) != s {
		return ""
	}
	return s
}

// phoneNumber returns an Indian mobile number as its 10 digits (the form of PayU's samples) and
// any other number as given.
func phoneNumber(s string) string {
	s = clean(s, 0)
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	if len(digits) == 12 && strings.HasPrefix(digits, "91") {
		return digits[2:]
	}
	if digits == "" || len(s) > maxPhone {
		return ""
	}
	if len(digits) == 10 {
		return digits
	}
	return s
}

// addBilling fills PayU's billing fields. Each is optional on its own and none is hashed. PayU
// shows the country as a name ("India"), so other countries are left out.
func addBilling(fields map[string]string, lastname string, b *sdk.Address) {
	set := func(k, v string, limit int) {
		if v = clean(v, limit); v != "" {
			fields[k] = v
		}
	}
	set("lastname", lastname, maxLastName)
	if b == nil {
		return
	}
	set("address1", b.Line1, maxAddressLine)
	set("address2", b.Line2, maxAddressLine)
	set("city", b.City, maxPlace)
	set("state", b.State, maxPlace)
	if len(b.PostalCode) <= maxZip {
		set("zipcode", b.PostalCode, maxZip)
	}
	if strings.EqualFold(b.Country, "IN") {
		fields["country"] = "India"
	}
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
// [Verified 2026-12-08, docs/hashing-request-and-response].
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
	email := validEmail(cust.Email)
	if email == "" {
		email = validEmail(conn.Setting("default_email", ""))
	}
	if email == "" {
		return sdk.PaymentObservation{}, badRequest("PayU requires a customer email of at most %d characters (or setting default_email)", maxEmail)
	}
	phone := phoneNumber(cust.Phone)
	if phone == "" {
		phone = phoneNumber(conn.Setting("default_phone", ""))
	}
	if phone == "" {
		return sdk.PaymentObservation{}, badRequest("PayU requires a customer phone (or setting default_phone)")
	}
	firstLimit := maxFirstName
	if conn.Environment != sdk.EnvLive {
		firstLimit = maxFirstNameTest
	}
	firstname, lastname := "", ""
	if f := strings.Fields(cust.Name); len(f) > 0 {
		firstname, lastname = clean(f[0], firstLimit), strings.Join(f[1:], " ")
	}
	if firstname == "" {
		firstname, lastname = clean(conn.Setting("default_firstname", "Customer"), firstLimit), ""
	}
	productinfo := clean(req.Description, maxProductInfo)
	if productinfo == "" {
		productinfo = clean(conn.Setting("default_productinfo", "PayMesh payment"), maxProductInfo)
	}
	if req.Method.Type == sdk.MethodEMI && req.Method.Flow() == "cardless" &&
		(req.BillingAddress == nil || clean(req.BillingAddress.PostalCode, 0) == "" || len(req.BillingAddress.PostalCode) > maxZip) {
		return sdk.PaymentObservation{}, badRequest("PayU requires the billing postal code for cardless EMI")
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
			// The preflight is a read and the payment form was not issued: nothing was charged.
			if ae := sdk.AsAdapterError(err); ae != nil {
				ae.NotProcessed = true
				return sdk.PaymentObservation{}, ae
			}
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
		"phone":       phone,
		"surl":        req.ReturnURL,
		"furl":        req.ReturnURL,
		"udf1":        udf[0],
		"udf2":        udf[1],
		"udf3":        udf[2],
		"udf4":        udf[3],
		"udf5":        udf[4],
		"hash":        requestHash(key, txnid, amount, productinfo, firstname, email, udf, salt),
	}
	addBilling(fields, lastname, req.BillingAddress)
	pm := enforcePayMethods[req.Method.Type]
	if req.Method.Type == sdk.MethodEMI {
		pm = emiEnforce(req.Method.EMI, req.Amount.Amount)
	}
	if pm != "" {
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
