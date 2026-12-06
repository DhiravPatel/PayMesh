package phonepe

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const headerVerify = "X-Verify"

// Event types assigned by VerifyWebhook from the PayMesh routing hint in the callback URL.
const (
	eventPayment = "payment"
	eventRefund  = "refund"
)

type callbackEnvelope struct {
	Response string `json:"response"`
}

// VerifyWebhook checks a PG v1 callback: body {"response": "<base64>"} with
// X-VERIFY = hex(SHA-256(base64response + saltKey)) + "###" + saltIndex [Unverified]. Only the
// envelope's `response` string is read (the scheme signs it); no business field is decoded.
//
// EventType is "refund" when the callback URL carries paymesh_kind=refund (set by CreateRefund),
// else "payment". That hint is NOT signed: a mislabelled genuine callback can only produce an
// observation whose reference the core cannot match to an object of that kind.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	salt, err := conn.Credentials.Get(ctx, credSaltKey)
	if err != nil || salt.Empty() {
		salt.Close() // nil-safe
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	idx, err := sdk.GetString(ctx, conn.Credentials, credSaltIndex)
	if err != nil || idx == "" {
		salt.Close()
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	var env callbackEnvelope
	if json.Unmarshal(in.RawBody, &env) != nil || env.Response == "" {
		salt.Close()
		return sdk.VerifiedWebhook{}, fmt.Errorf("%w: malformed callback envelope", sdk.ErrInvalidSignature)
	}
	msg := make([]byte, 0, len(env.Response)+len(salt.Bytes()))
	msg = append(append(msg, env.Response...), salt.Bytes()...)
	expected := sha256Sum(msg)
	for i := range msg {
		msg[i] = 0
	}
	salt.Close()

	hdr := strings.TrimSpace(in.Headers.Get(headerVerify))
	sum, gotIdx, ok := strings.Cut(hdr, "###")
	if !ok || !sdk.EqualString(gotIdx, idx) || !sdk.EqualHex(expected, sum) {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	kind := eventPayment
	if q, err := url.ParseQuery(in.Query); err == nil && q.Get(kindParam) == "refund" {
		kind = eventRefund
	}
	return sdk.VerifiedWebhook{
		// No event ID: identical retries share the signed response; a state change differs.
		DedupeKey: sdk.DedupeHash(Code, env.Response),
		EventType: kind,
		Timestamp: in.ReceivedAt,
		RawBody:   in.RawBody,
		Headers:   in.Headers,
	}, nil
}

// ParseWebhook decodes the verified base64 response (same shape as the status response).
func (a *Adapter) ParseWebhook(_ context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var envlp callbackEnvelope
	if err := json.Unmarshal(v.RawBody, &envlp); err != nil {
		return nil, fmt.Errorf("phonepe webhook: decode envelope: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(envlp.Response))
	if err != nil {
		return nil, fmt.Errorf("phonepe webhook: decode base64: %w", err)
	}
	var env apiResponse
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("phonepe webhook: decode response: %w", err)
	}
	d, err := decodeData(env.Data)
	if err != nil {
		return nil, fmt.Errorf("phonepe webhook: decode data: %w", err)
	}
	at := v.Timestamp
	if at.IsZero() {
		at = conn.Now()
	}
	evType := v.EventType + ":" + env.Code
	if v.EventType == eventRefund {
		_, known := refundCodeMap.Lookup(env.Code)
		if !known || d.MerchantTransactionID == "" {
			return []sdk.Observation{{EventType: evType, Ignored: true}}, nil
		}
		obs := refundObservation(env, d, sdk.SourceWebhook, at)
		ref := &sdk.RefundRef{ProviderReference: d.MerchantTransactionID, ProviderRefundID: d.TransactionID}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: evType, Refund: &obs, RefundRef: ref}}, nil
	}
	_, known := paymentCodeMap.Lookup(env.Code)
	if !known || d.MerchantTransactionID == "" {
		return []sdk.Observation{{EventType: evType, Ignored: true}}, nil
	}
	obs := paymentObservation(env, d, sdk.SourceWebhook, at)
	ref := &sdk.PaymentRef{
		ProviderReference: d.MerchantTransactionID,
		ProviderPaymentID: d.TransactionID,
		Amount:            sdk.Money{Amount: d.Amount, Currency: "INR"},
	}
	return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: evType, Payment: &obs, PaymentRef: ref}}, nil
}

func sha256Sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}
