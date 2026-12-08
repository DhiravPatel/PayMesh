package payu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// subscribedEvents are the payment webhook events to select in the PayU dashboard
// [Verified 2026-12-08, docs/create-a-new-webhook]. The Refund and Dispute events are JSON without
// a hash, so they cannot be authenticated: refunds resolve by status inquiry.
var subscribedEvents = []string{"Successful", "Failed"}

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

// signedFields are the callback fields in the reverse hash.
var signedFields = []string{"status", "udf5", "udf4", "udf3", "udf2", "udf1", "email", "firstname", "productinfo", "amount", "txnid", "key"}

// reverseHashes returns the hashes PayU may have signed the callback with
// [Verified 2026-12-08, docs/hashing-request-and-response]:
//
//	sha512([additionalCharges|]SALT|status[|splitInfo]||||||udf5|udf4|udf3|udf2|udf1|email|firstname|productinfo|amount|txnid|key)
//
// The charges (a convenience fee) are named additionalCharges in real payloads and PayU's SDKs and
// additional_charges in the hash documentation. splitInfo also arrives on payments that are not
// split, so its presence does not say whether it is hashed. It is nil when a signed field holds
// the separator: the fields could then be read in more than one way.
func reverseHashes(f map[string]string, salt string) []string {
	for _, k := range signedFields {
		if strings.Contains(f[k], "|") {
			return nil
		}
	}
	tail := strings.Join([]string{"", "", "", "", "", f["udf5"], f["udf4"], f["udf3"], f["udf2"], f["udf1"],
		f["email"], f["firstname"], f["productinfo"], f["amount"], f["txnid"], f["key"]}, "|")
	bases := []string{salt + "|" + f["status"] + "|" + tail}
	if si := f["splitInfo"]; si != "" {
		bases = append(bases, salt+"|"+f["status"]+"|"+si+"|"+tail)
	}
	var out []string
	for _, b := range bases {
		out = append(out, sdk.SHA512Hex(b))
		for _, k := range []string{"additionalCharges", "additional_charges"} {
			if c := f[k]; c != "" && !strings.Contains(c, "|") {
				out = append(out, sdk.SHA512Hex(c+"|"+b))
			}
		}
	}
	return out
}

// sentHashes returns the `hash` field: one hash, or {"v1": ..., "v2": ...} while the merchant
// account has two active salts.
func sentHashes(s string) []string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{") {
		var v struct{ V1, V2 string }
		if json.Unmarshal([]byte(s), &v) != nil {
			return nil
		}
		return []string{strings.ToLower(v.V1), strings.ToLower(v.V2)}
	}
	return []string{strings.ToLower(s)}
}

// signedHash returns the reverse hash that authenticates the callback, or "".
func signedHash(f map[string]string, salt string) string {
	sent := sentHashes(f["hash"])
	for _, want := range reverseHashes(f, salt) {
		for _, got := range sent {
			if sdk.EqualString(want, got) {
				return want
			}
		}
	}
	return ""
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
	signed := signedHash(f, salt)
	if signed == "" {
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
