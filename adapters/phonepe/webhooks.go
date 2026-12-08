package phonepe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Webhook events [Verified 2026-12-08, api-reference/webhook].
const (
	eventOrderCompleted  = "checkout.order.completed"
	eventOrderFailed     = "checkout.order.failed"
	eventRefundCompleted = "pg.refund.completed"
	eventRefundFailed    = "pg.refund.failed"
)

// subscribedEvents: the set-up of a mandate uses the checkout.order events too. The events of a
// single try of a debit are left out: PhonePe tries again, and only the order's state counts.
var subscribedEvents = append([]string{eventOrderCompleted, eventOrderFailed, eventRefundCompleted, eventRefundFailed},
	append(debitEvents, mandateEvents...)...)

// VerifyWebhook checks Authorization = hex(SHA-256(username:password)) [Verified 2026-12-08,
// api-reference/webhook and PhonePe's Java SDK]. The value is the same on every delivery and does
// not cover the body, so ParseWebhook believes nothing in the body. PhonePe's other scheme (HMAC)
// covers it, but neither the documentation nor an SDK states the algorithm.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	user, err := sdk.GetString(ctx, conn.Credentials, credWebhookUsername)
	if err != nil || user == "" {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	pass, err := sdk.GetString(ctx, conn.Credentials, credWebhookPassword)
	if err != nil || pass == "" {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	got := strings.ToLower(strings.TrimSpace(in.Headers.Get("Authorization")))
	if !sdk.EqualString(sdk.SHA256Hex(user+":"+pass), got) {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	// The header is a reusable secret: it is not passed on to be stored with the delivery.
	headers := in.Headers.Clone()
	headers.Del("Authorization")
	return sdk.VerifiedWebhook{
		DedupeKey: sdk.DedupeHash(Code, string(in.RawBody)), // no event id; a retry repeats the body
		Timestamp: in.ReceivedAt,
		RawBody:   in.RawBody,
		Headers:   headers,
	}, nil
}

// webhookDeadline bounds the status call a webhook triggers.
const webhookDeadline = 10 * time.Second

// ParseWebhook takes only the event and our reference from the body and reports what the status
// API says about that order or refund, so a forged or altered body cannot change a payment. An
// error makes the core try again; the regular status checks run in any case.
func (a *Adapter) ParseWebhook(ctx context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var ev struct {
		Event   string `json:"event"`
		Payload struct {
			MerchantOrderID  string `json:"merchantOrderId"`
			SubscriptionID   string `json:"merchantSubscriptionId"`
			MerchantRefundID string `json:"merchantRefundId"`
		} `json:"payload"`
	}
	ignored := []sdk.Observation{{EventType: "unparseable", Ignored: true}}
	if json.Unmarshal(v.RawBody, &ev) != nil {
		return ignored, nil
	}
	ignored[0].EventType = safeCode(ev.Event)
	ctx, cancel := context.WithTimeout(ctx, webhookDeadline)
	defer cancel()
	ref := ev.Payload.MerchantOrderID
	if slices.Contains(mandateEvents, ev.Event) {
		ref = ev.Payload.SubscriptionID
	}
	if isMandate(ref) && referenceRe.MatchString(ref) {
		return a.mandateEvent(ctx, conn, ev.Event, ref)
	}
	event := ev.Event
	if slices.Contains(debitEvents, event) {
		event = eventOrderCompleted
	}
	switch event {
	case eventOrderCompleted, eventOrderFailed:
		if !referenceRe.MatchString(ref) {
			return ignored, nil
		}
		o, found, err := a.orderStatus(ctx, conn, "webhook", ref)
		if err == nil && !found {
			err = errors.New("phonepe has no such order")
		}
		if err != nil {
			return nil, fmt.Errorf("phonepe webhook: confirm order: %w", err)
		}
		obs, err := paymentObservation(o, sdk.SourceWebhook, conn.Now())
		if err != nil {
			return nil, fmt.Errorf("phonepe webhook: %w", err)
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Event, Payment: &obs, PaymentRef: &sdk.PaymentRef{
			ProviderReference: ref, ProviderPaymentID: obs.ProviderPaymentID, ProviderOrderID: obs.ProviderOrderID,
			Amount: sdk.Money{Amount: int64(o.Amount), Currency: "INR"}}}}, nil
	case eventRefundCompleted, eventRefundFailed:
		// Some refund events lack our reference; the status checks settle those refunds.
		ref = ev.Payload.MerchantRefundID
		if !referenceRe.MatchString(ref) {
			return ignored, nil
		}
		r, err := a.refundStatus(ctx, conn, "webhook", ref)
		if err != nil {
			return nil, fmt.Errorf("phonepe webhook: confirm refund: %w", err)
		}
		obs := refundObservation(r, sdk.SourceWebhook, conn.Now())
		// The order reference lets the core record a refund made in PhonePe's dashboard.
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Event, Refund: &obs, RefundRef: &sdk.RefundRef{
			ProviderReference: ref, ProviderRefundID: r.RefundID,
			Payment: sdk.PaymentRef{ProviderReference: r.OriginalMerchantOrderID}}}}, nil
	}
	return ignored, nil
}
