package razorpay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const (
	headerSignature = "X-Razorpay-Signature"
	headerEventID   = "X-Razorpay-Event-Id"
)

// subscribedEvents are the webhook events the adapter maps (spec 11.4 / 07 §7.1.4) [Verified
// 2026-12-08: https://razorpay.com/docs/webhooks/payments, /orders, /refunds, /disputes].
var subscribedEvents = []string{
	"payment.authorized", "payment.captured", "payment.failed", "order.paid",
	"refund.created", "refund.processed", "refund.failed", "refund.speed_changed",
	"payment.dispute.created", "payment.dispute.under_review", "payment.dispute.action_required",
	"payment.dispute.won", "payment.dispute.lost", "payment.dispute.closed",
	"token.confirmed", "token.rejected", "token.paused", "token.cancelled",
	"qr_code.credited", "qr_code.closed",
	"virtual_account.credited", "virtual_account.closed",
	"transfer.processed", "transfer.failed",
}

// autoRefundDelay tells the two kinds of auto-refund apart. Razorpay refunds a second payment
// on a paid order at once, and an uncaptured payment only after the capture window (3 days).
const autoRefundDelay = 24 * time.Hour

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
		Dispute *struct {
			Entity dispute `json:"entity"`
		} `json:"dispute"`
		Token *struct {
			Entity token `json:"entity"`
		} `json:"token"`
		QRCode *struct {
			Entity qrCode `json:"entity"`
		} `json:"qr_code"`
		VirtualAccount *struct {
			Entity virtualAccount `json:"entity"`
		} `json:"virtual_account"`
		BankTransfer *struct {
			Entity bankTransfer `json:"entity"`
		} `json:"bank_transfer"`
		UPITransfer *struct {
			Entity upiTransfer `json:"entity"`
		} `json:"upi_transfer"`
		Transfer *struct {
			Entity rzpTransfer `json:"entity"`
		} `json:"transfer"`
	} `json:"payload"`
}

// noteReference returns our reference from a payment's notes, but only for a payment made on an
// order. Every payment PayMesh starts is on an order of its own (whose notes the server set), while
// a payment made in checkout.js without order_id takes its notes from the customer's browser: such
// a payment is matched by its own id only, so it cannot pass for another attempt or mandate.
func noteReference(p payment) string {
	if p.OrderID == "" {
		return ""
	}
	return notesMap(p.Notes)[noteRef]
}

// registration returns the mandate reference when the event is about a registration payment.
func (ev *webhookEvent) registration() string {
	if o := ev.Payload.Order; o != nil && isRegistration(o.Entity.Receipt) {
		return o.Entity.Receipt
	}
	if p := ev.Payload.Payment; p != nil {
		if ref := noteReference(p.Entity); isRegistration(ref) {
			return ref
		}
	}
	return ""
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
	if ref := ev.registration(); ref != "" {
		// Only the payment itself matters: refunding the ₹1 does not end the mandate.
		if ev.Payload.Refund == nil && ev.Payload.Dispute == nil && ev.Payload.Payment != nil {
			if obs, paid := registered(ev.Payload.Payment.Entity, sdk.SourceWebhook, at); paid {
				return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: ev.Event, Mandate: &obs, MandateRef: &sdk.MandateRef{ProviderReference: ref}}}, nil
			}
		}
		return []sdk.Observation{{EventType: ev.Event, Ignored: true}}, nil
	}
	switch ev.Event {
	case "transfer.processed", "transfer.failed":
		obs, ok := transferEvent(&ev, at)
		if !ok {
			return nil, fmt.Errorf("razorpay webhook: %s without transfer entity", ev.Event)
		}
		return []sdk.Observation{obs}, nil
	case "virtual_account.credited", "virtual_account.closed":
		obs, ok := vaEvent(&ev, at)
		if !ok {
			return nil, fmt.Errorf("razorpay webhook: %s without virtual_account or payment entity", ev.Event)
		}
		return []sdk.Observation{obs}, nil
	case "qr_code.credited", "qr_code.closed":
		obs, ok := qrEvent(&ev, at)
		if !ok {
			return nil, fmt.Errorf("razorpay webhook: %s without qr_code or payment entity", ev.Event)
		}
		return []sdk.Observation{obs}, nil
	case "token.confirmed", "token.rejected", "token.paused", "token.cancelled":
		if ev.Payload.Token == nil || ev.Payload.Token.Entity.ID == "" {
			return nil, fmt.Errorf("razorpay webhook: %s without token entity", ev.Event)
		}
		// The event is the fact: a token entity can lack recurring_details.
		t := ev.Payload.Token.Entity
		obs := t.observation(sdk.SourceWebhook, at)
		obs.State, _ = tokenStatusMap.Lookup(strings.TrimPrefix(ev.Event, "token."))
		return []sdk.Observation{{Kind: sdk.ObsMandate, EventType: ev.Event, Mandate: &obs, MandateRef: &sdk.MandateRef{ProviderMandateID: t.ID}}}, nil

	case "payment.authorized", "payment.captured", "payment.failed":
		if ev.Payload.Payment == nil || ev.Payload.Payment.Entity.ID == "" {
			return nil, fmt.Errorf("razorpay webhook: %s without payment entity", ev.Event)
		}
		p := ev.Payload.Payment.Entity
		obs := paymentObservation(p, sdk.SourceWebhook, at)
		ref := &sdk.PaymentRef{
			ProviderReference: noteReference(p),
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

	case "refund.created", "refund.processed", "refund.failed", "refund.speed_changed":
		if ev.Payload.Refund == nil || ev.Payload.Refund.Entity.ID == "" {
			return nil, fmt.Errorf("razorpay webhook: %s without refund entity", ev.Event)
		}
		r := ev.Payload.Refund.Entity
		if ev.Payload.Payment != nil && ev.Payload.Payment.Entity.neverCaptured() {
			return []sdk.Observation{autoRefund(ev.Event, ev.Payload.Payment.Entity, r, at)}, nil
		}
		obs := refundObservation(r, sdk.SourceWebhook, at)
		ref := &sdk.RefundRef{
			ProviderReference: r.Receipt,
			ProviderRefundID:  r.ID,
			Payment:           sdk.PaymentRef{ProviderPaymentID: r.PaymentID},
		}
		if ev.Payload.Payment != nil {
			p := ev.Payload.Payment.Entity
			ref.Payment.ProviderOrderID = p.OrderID
			ref.Payment.ProviderReference = noteReference(p)
		}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Event, Refund: &obs, RefundRef: ref}}, nil
	}
	if strings.HasPrefix(ev.Event, "payment.dispute.") && ev.Payload.Dispute != nil {
		d := ev.Payload.Dispute.Entity
		if st, ok := disputeState(d.Status, d.Phase); ok && d.ID != "" {
			ref := sdk.PaymentRef{ProviderPaymentID: d.PaymentID}
			if ev.Payload.Payment != nil {
				ref.ProviderOrderID = ev.Payload.Payment.Entity.OrderID
				ref.ProviderReference = noteReference(ev.Payload.Payment.Entity)
			}
			do := d.observation(st, at)
			do.Payment = ref
			return []sdk.Observation{{Kind: sdk.ObsDispute, EventType: ev.Event, Dispute: &do, PaymentRef: &ref}}, nil
		}
	}
	return []sdk.Observation{{EventType: ev.Event, Ignored: true}}, nil
}

// autoRefund handles a refund of a payment that was never captured. The merchant never had the
// money, so it is no refund of the PayMesh payment: an authorization that ran out is cancelled,
// and a second payment on a paid order changes nothing.
func autoRefund(event string, p payment, r refund, at time.Time) sdk.Observation {
	if event == "refund.failed" || r.CreatedAt-p.CreatedAt < int64(autoRefundDelay/time.Second) {
		return sdk.Observation{EventType: event, Ignored: true}
	}
	p.Status = "refunded"
	obs := paymentObservation(p, sdk.SourceWebhook, at)
	return sdk.Observation{Kind: sdk.ObsPayment, EventType: event, Payment: &obs, PaymentRef: &sdk.PaymentRef{
		ProviderReference: noteReference(p), ProviderPaymentID: p.ID, ProviderOrderID: p.OrderID,
		Amount: sdk.Money{Amount: p.Amount, Currency: p.Currency}}}
}
