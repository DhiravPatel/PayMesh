package payu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// subscribedEvents are the PayU webhook types the adapter can authenticate and map: payment
// success and failure webhooks (configured in the PayU dashboard) [Unverified names]. Refund
// webhooks are not supported: they cannot be authenticated with the documented payment reverse
// hash, so refunds resolve by status inquiry.
var subscribedEvents = []string{"payment_success", "payment_failure"}

// callbackFields decodes a callback/webhook body: form-encoded, or a JSON object whose values
// are strings or numbers (numbers keep their literal text so hashes stay exact).
func callbackFields(raw []byte) (map[string]string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var m map[string]any
		if dec.Decode(&m) != nil {
			return nil, false
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			switch t := v.(type) {
			case string:
				out[k] = t
			case json.Number:
				out[k] = t.String()
			}
		}
		return out, true
	}
	vals, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, false
	}
	out := make(map[string]string, len(vals))
	for k, v := range vals {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out, true
}

// reverseHash = sha512([additional_charges|]SALT|status||||||udf5|udf4|udf3|udf2|udf1|email|
// firstname|productinfo|amount|txnid|key) [Verified 2026-12].
func reverseHash(f map[string]string, salt string) string {
	parts := []string{salt, f["status"], "", "", "", "", "", f["udf5"], f["udf4"], f["udf3"], f["udf2"], f["udf1"],
		f["email"], f["firstname"], f["productinfo"], f["amount"], f["txnid"], f["key"]}
	if ac := f["additional_charges"]; ac != "" {
		parts = append([]string{ac}, parts...)
	}
	return sdk.SHA512Hex(strings.Join(parts, "|"))
}

// VerifyWebhook authenticates a PayU callback/webhook with the reverse hash and checks that the
// `key` field is this connection's merchant key. Fields outside the hash chain (mihpayid, mode,
// bank_ref_num, error codes, ...) are not covered by the signature — see README.
//
// The dedupe key is derived from the verified reverse hash, so it covers exactly the signed
// fields: a replay that changes only unsigned fields (a new mihpayid, say) is a duplicate.
// The payer's browser posts the same signed set to surl/furl, so anyone who paid holds one.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	salt, err := sdk.GetString(ctx, conn.Credentials, credSalt)
	if err != nil || salt == "" {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	key, err := sdk.GetString(ctx, conn.Credentials, credKey)
	if err != nil || key == "" {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	f, ok := callbackFields(in.RawBody)
	if !ok || f["hash"] == "" || f["status"] == "" || f["txnid"] == "" {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	if !sdk.EqualString(f["key"], key) {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	signed := reverseHash(f, salt)
	if !sdk.EqualString(signed, strings.ToLower(strings.TrimSpace(f["hash"]))) {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	return sdk.VerifiedWebhook{
		DedupeKey: sdk.DedupeHash(Code, signed),
		EventType: "payment:" + f["status"],
		Timestamp: in.ReceivedAt,
		RawBody:   in.RawBody,
		Headers:   in.Headers,
	}, nil
}

// ParseWebhook maps a verified payment callback. Anything that cannot be mapped is ignored.
//
// Provider identifiers are not taken from a callback: mihpayid and bank_ref_num are outside the
// reverse hash and the payer can change them, and refunds are sent against mihpayid. They are
// learned by status inquiry (verify_payment by txnid; the core asks after a success that left
// the attempt without one, and CreateRefund resolves an unknown id the same way).
func (a *Adapter) ParseWebhook(_ context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	f, ok := callbackFields(v.RawBody)
	if !ok || f["txnid"] == "" || f["status"] == "" {
		return []sdk.Observation{{EventType: "unparseable", Ignored: true}}, nil
	}
	eventType := "payment:" + f["status"]
	errCode := f["error_code"]
	if errCode == "" {
		errCode = f["error"]
	}
	d := txnDetail{
		TxnID: flex(f["txnid"]), Status: flex(f["status"]),
		UnmappedStatus: flex(f["unmappedstatus"]), Amt: flex(f["amount"]), ErrorCode: flex(errCode),
		ErrorMessage: flex(f["error_Message"]), Field9: flex(f["field9"]),
		Mode: flex(f["mode"]), BankCode: flex(f["bankcode"]), Udf1: flex(f["udf1"]),
	}
	at := v.Timestamp
	if at.IsZero() {
		at = conn.Now()
	}
	obs, err := detailObservation(d, sdk.SourceWebhook, at)
	if err != nil || obs.State == sdk.AttemptUnknown {
		return []sdk.Observation{{EventType: eventType, Ignored: true}}, nil
	}
	ref := &sdk.PaymentRef{ProviderReference: f["udf1"]}
	if ref.ProviderReference == "" {
		ref.ProviderReference = expandRef(f["txnid"])
	}
	if amt, err := sdk.ParseDecimal(f["amount"], "INR"); err == nil {
		ref.Amount = sdk.Money{Amount: amt, Currency: "INR"}
	}
	return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: eventType, Payment: &obs, PaymentRef: ref}}, nil
}
