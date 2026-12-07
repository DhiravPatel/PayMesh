package razorpay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const (
	headerSignature = "X-Razorpay-Signature"
	headerEventID   = "X-Razorpay-Event-Id"
)

// subscribedEvents are the webhook events the adapter maps (spec 11.4 / 07 §7.1.4) [Unverified
// event list; signature scheme Verified 2026-12].
var subscribedEvents = []string{
	"payment.authorized", "payment.captured", "payment.failed", "order.paid",
	"refund.created", "refund.processed", "refund.failed",
}

// VerifyWebhook checks X-Razorpay-Signature = hex(HMAC-SHA256(raw body, webhook secret))
// [Verified 2026-12].
//
// The dedupe key is a hash of the signed raw body. x-razorpay-event-id is unique per event
// [Verified 2026-12] but it is a header outside the signature: keyed on it, one captured
// webhook replayed with a new id was stored and processed again. A redelivery carries the
// same body, so it still dedupes. The header is kept as ProviderEventID for support only.
//
// Timestamp is the event's created_at, which the signature covers; the core drops webhooks
// whose signed time is older than its dedupe horizon (07 §7.1.2). Razorpay sends no signed
// delivery time, so there is no replay window. No other business field is read.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	secret, err := conn.Credentials.Get(ctx, credWebhookSecret)
	if err != nil || secret.Empty() {
		secret.Close() // nil-safe
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	expected := sdk.HMACSHA256(secret.Bytes(), in.RawBody)
	secret.Close()
	sig := in.Headers.Get(headerSignature)
	if sig == "" || !sdk.EqualHex(expected, sig) {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	at := in.ReceivedAt
	var head struct {
		CreatedAt int64 `json:"created_at"`
	}
	if json.Unmarshal(in.RawBody, &head) == nil {
		if t := unixTime(head.CreatedAt); !t.IsZero() {
			at = t
		}
	}
	return sdk.VerifiedWebhook{
		DedupeKey:       sdk.DedupeHash(Code, string(in.RawBody)),
		ProviderEventID: strings.TrimSpace(in.Headers.Get(headerEventID)),
		Timestamp:       at,
		RawBody:         in.RawBody,
		Headers:         in.Headers,
	}, nil
}

type webhookEvent struct {
	Entity    string   `json:"entity"`
	Event     string   `json:"event"`
	Contains  []string `json:"contains"`
	CreatedAt int64    `json:"created_at"`
	Payload   struct {
		Payment *struct {
			Entity payment `json:"entity"`
		} `json:"payment"`
		Order *struct {
			Entity order `json:"entity"`
		} `json:"order"`
		Refund *struct {
			Entity refund `json:"entity"`
		} `json:"refund"`
	} `json:"payload"`
}

// ParseWebhook maps a verified Razorpay webhook. Unknown events are ignored, never errors.
func (a *Adapter) ParseWebhook(_ context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var ev webhookEvent
	if err := json.Unmarshal(v.RawBody, &ev); err != nil {
		return nil, fmt.Errorf("razorpay webhook: decode: %w", err)
	}
	at := unixTime(ev.CreatedAt)
	if at.IsZero() {
		at = v.Timestamp
	}
	if at.IsZero() {
		at = conn.Now()
	}
	switch ev.Event {
	case "payment.authorized", "payment.captured", "payment.failed":
		if ev.Payload.Payment == nil || ev.Payload.Payment.Entity.ID == "" {
			return nil, fmt.Errorf("razorpay webhook: %s without payment entity", ev.Event)
		}
		p := ev.Payload.Payment.Entity
		obs := paymentObservation(p, sdk.SourceWebhook, at)
		ref := &sdk.PaymentRef{
			ProviderReference: notesMap(p.Notes)[noteRef],
			ProviderPaymentID: p.ID,
			ProviderOrderID:   p.OrderID,
			Amount:            sdk.Money{Amount: p.Amount, Currency: p.Currency},
		}
		if ev.Payload.Order != nil && ev.Payload.Order.Entity.Receipt != "" {
			ref.ProviderReference = ev.Payload.Order.Entity.Receipt
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Event, Payment: &obs, PaymentRef: ref}}, nil

	case "order.paid":
		if ev.Payload.Order == nil || ev.Payload.Order.Entity.ID == "" {
			return nil, fmt.Errorf("razorpay webhook: %s without order entity", ev.Event)
		}
		o := ev.Payload.Order.Entity
		var ps []payment
		if ev.Payload.Payment != nil && ev.Payload.Payment.Entity.ID != "" {
			ps = append(ps, ev.Payload.Payment.Entity)
		}
		obs := orderObservation(o, ps, sdk.SourceWebhook, at)
		ref := &sdk.PaymentRef{
			ProviderReference: o.Receipt,
			ProviderPaymentID: obs.ProviderPaymentID,
			ProviderOrderID:   o.ID,
			Amount:            sdk.Money{Amount: o.Amount, Currency: o.Currency},
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Event, Payment: &obs, PaymentRef: ref}}, nil

	case "refund.created", "refund.processed", "refund.failed":
		if ev.Payload.Refund == nil || ev.Payload.Refund.Entity.ID == "" {
			return nil, fmt.Errorf("razorpay webhook: %s without refund entity", ev.Event)
		}
		r := ev.Payload.Refund.Entity
		obs := refundObservation(r, sdk.SourceWebhook, at)
		ref := &sdk.RefundRef{
			ProviderReference: r.Receipt,
			ProviderRefundID:  r.ID,
			Payment:           sdk.PaymentRef{ProviderPaymentID: r.PaymentID},
		}
		if ev.Payload.Payment != nil {
			p := ev.Payload.Payment.Entity
			ref.Payment.ProviderOrderID = p.OrderID
			ref.Payment.ProviderReference = notesMap(p.Notes)[noteRef]
		}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Event, Refund: &obs, RefundRef: ref}}, nil
	}
	return []sdk.Observation{{EventType: ev.Event, Ignored: true}}, nil
}
