package template

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Webhook scheme of the fictional provider:
//
//	X-Template-Timestamp: <unix seconds>
//	X-Template-Signature: <hex(HMAC-SHA256(webhook_secret, timestamp + "." + raw body))>
//
// The "." separator keeps the concatenation unambiguous. The body is a JSON event:
//
//	{"id": "evt_1", "type": "payment.updated", "created": 1733306400, "data": {<payment>}}
//
// TEMPLATE: the provider's headers, signed payload, encoding (hex/base64), event envelope and
// event names. Cite the docs page in RESEARCH.md.
const (
	headerTimestamp = "X-Template-Timestamp"
	headerSignature = "X-Template-Signature"

	eventPaymentUpdated = "payment.updated"
	eventRefundUpdated  = "refund.updated"
)

// sign computes the signature of a webhook. Tests and the fuzz target use it to build valid
// deliveries.
func sign(secret []byte, ts string, body []byte) []byte {
	msg := make([]byte, 0, len(ts)+1+len(body))
	msg = append(append(append(msg, ts...), '.'), body...)
	return sdk.HMACSHA256(secret, msg)
}

// VerifyWebhook checks authenticity only (REQ-WHI-001): it must not interpret business fields.
//
// Errors are part of the contract:
//   - a signature mismatch or malformed signature headers → sdk.ErrInvalidSignature;
//   - no webhook secret configured → sdk.ErrMissingSecret;
//   - a valid signature with a timestamp outside the replay window → sdk.ErrReplayWindow.
//
// Secret rotation: this method checks only the secret it is given. When it returns
// ErrInvalidSignature or ErrMissingSecret, the core retries it with every previous version of
// the manifest's `webhook: true` credential that is still inside its rotation overlap
// (internal/webhooks, spec 07 §7.1.2). So never wrap a mismatch in another error class, and
// check the signature before the timestamp.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, fmt.Errorf("%s: %w", Code, sdk.ErrMissingSecret)
	}
	secret, err := conn.Credentials.Get(ctx, credWebhookSecret)
	if err != nil || secret.Empty() {
		secret.Close() // nil-safe
		return sdk.VerifiedWebhook{}, fmt.Errorf("%s: %w", Code, sdk.ErrMissingSecret)
	}
	defer secret.Close()

	ts := strings.TrimSpace(in.Headers.Get(headerTimestamp))
	sig := strings.TrimSpace(in.Headers.Get(headerSignature))
	if ts == "" || sig == "" {
		return sdk.VerifiedWebhook{}, fmt.Errorf("%s: missing signature headers: %w", Code, sdk.ErrInvalidSignature)
	}
	if !sdk.EqualHex(sign(secret.Bytes(), ts, in.RawBody), sig) { // constant-time
		return sdk.VerifiedWebhook{}, fmt.Errorf("%s: %w", Code, sdk.ErrInvalidSignature)
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sec <= 0 {
		return sdk.VerifiedWebhook{}, fmt.Errorf("%s: bad timestamp: %w", Code, sdk.ErrInvalidSignature)
	}
	signedAt := time.Unix(sec, 0).UTC()
	now := in.ReceivedAt
	if now.IsZero() {
		now = conn.Now()
	}
	if err := sdk.CheckReplayWindow(signedAt, now, replayWindow); err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	// The dedupe key is a hash of the signed body: a redelivery carries the same bytes with a
	// new timestamp, so it dedupes, and no JSON is parsed here (CNF-PRF-01: < 1 ms on 64 KiB;
	// decoding 64 KiB of JSON alone costs about that). Never build the key from an unsigned
	// header: it could be changed to bypass deduplication.
	// TEMPLATE: if the provider signs an event ID header, use it as DedupeKey/ProviderEventID.
	return sdk.VerifiedWebhook{
		DedupeKey: sdk.DedupeHash(Code, string(in.RawBody)),
		Timestamp: signedAt,
		RawBody:   in.RawBody,
		Headers:   in.Headers,
	}, nil
}

type webhookEvent struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Created int64           `json:"created"`
	Data    json.RawMessage `json:"data"`
}

// ParseWebhook converts a verified event into observations. Unknown or unmappable events are
// returned as Ignored observations, never as errors, and nothing here may panic on any input
// (CNF-WHK-08/10, FuzzParseWebhook).
func (a *Adapter) ParseWebhook(_ context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var ev webhookEvent
	if err := json.Unmarshal(v.RawBody, &ev); err != nil {
		return []sdk.Observation{{EventType: "unparseable", Ignored: true}}, nil
	}
	at := v.Timestamp
	if ev.Created > 0 {
		at = time.Unix(ev.Created, 0).UTC()
	}
	if at.IsZero() {
		at = conn.Now()
	}
	ignored := []sdk.Observation{{EventType: ev.Type, Ignored: true}}
	switch ev.Type {
	case eventPaymentUpdated:
		var p providerPayment
		if json.Unmarshal(ev.Data, &p) != nil || p.Reference == "" {
			return ignored, nil
		}
		obs, err := paymentObservation(p, sdk.SourceWebhook, at)
		if err != nil || obs.State == sdk.AttemptUnknown {
			return ignored, nil
		}
		obs.Sequence = ev.Created // lets the core order out-of-order deliveries (CNF-WHK-09)
		ref := &sdk.PaymentRef{ProviderReference: p.Reference, ProviderPaymentID: p.ID}
		if amt, err := parseAmount(p.Amount, p.Currency); err == nil {
			ref.Amount = sdk.Money{Amount: amt, Currency: p.Currency}
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Payment: &obs, PaymentRef: ref}}, nil
	case eventRefundUpdated:
		var r providerRefund
		if json.Unmarshal(ev.Data, &r) != nil || (r.Reference == "" && r.ID == "") {
			return ignored, nil
		}
		obs := refundObservation(r, sdk.SourceWebhook, at)
		if obs.State == sdk.RefundUnknown {
			return ignored, nil
		}
		obs.Sequence = ev.Created
		ref := &sdk.RefundRef{ProviderReference: r.Reference, ProviderRefundID: r.ID,
			Payment: sdk.PaymentRef{ProviderPaymentID: r.PaymentID}}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Type, Refund: &obs, RefundRef: ref}}, nil
	}
	return ignored, nil
}
