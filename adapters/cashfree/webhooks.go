package cashfree

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const (
	headerTimestamp = "x-webhook-timestamp"
	headerSignature = "x-webhook-signature"
	headerWebhookID = "x-webhook-id" // [Unverified] unsigned: recorded as ProviderEventID, never the dedupe key
	replayWindow    = 5 * time.Minute
)

// subscribedEvents are the webhook types the adapter maps [Verified 2026-12: payment webhook
// types on the 2023-08-01 webhooks page; REFUND_STATUS_WEBHOOK / AUTO_REFUND_STATUS_WEBHOOK on
// the refunds webhooks page].
var subscribedEvents = []string{
	"PAYMENT_SUCCESS_WEBHOOK", "PAYMENT_FAILED_WEBHOOK", "PAYMENT_USER_DROPPED_WEBHOOK",
	"REFUND_STATUS_WEBHOOK", "AUTO_REFUND_STATUS_WEBHOOK",
}

// VerifyWebhook checks x-webhook-signature = Base64(HMAC-SHA256(signedPayload, client secret)).
//
// The docs are inconsistent about signedPayload [Verified 2026-12,
// https://www.cashfree.com/docs/payments/online/webhooks/signature-verification]: the
// pseudocode reads `$timestamp.$payload` (a literal "." separator), while every official code
// sample (Go `ts + rawBody`, Node `timestamp + rawBody`, PHP `$timestamp . $rawBody` where "."
// is PHP concatenation) uses NO separator. The adapter accepts both: timestamp+body is the
// primary form (matches the samples); timestamp+"."+body is accepted only because of the
// inconsistency, until a real test webhook settles it. Both comparisons are constant-time.
//
// The timestamp must be within ±5 minutes of the connection clock (ErrReplayWindow). Its unit
// is [Unverified]: values above 1e12 are treated as milliseconds, otherwise seconds.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	secret, err := conn.Credentials.Get(ctx, credClientSecret)
	if err != nil || secret.Empty() {
		secret.Close() // nil-safe
		return sdk.VerifiedWebhook{}, sdk.ErrMissingSecret
	}
	ts := strings.TrimSpace(in.Headers.Get(headerTimestamp))
	sig := strings.TrimSpace(in.Headers.Get(headerSignature))
	if ts == "" || sig == "" {
		secret.Close()
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	msg := make([]byte, 0, len(ts)+1+len(in.RawBody))
	msg = append(append(msg, ts...), in.RawBody...)
	primary := sdk.EqualBase64(sdk.HMACSHA256(secret.Bytes(), msg), sig)
	msg = append(append(append(msg[:0], ts...), '.'), in.RawBody...)
	dotted := sdk.EqualBase64(sdk.HMACSHA256(secret.Bytes(), msg), sig)
	secret.Close()
	if !primary && !dotted {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	at, ok := parseWebhookTimestamp(ts)
	if !ok {
		return sdk.VerifiedWebhook{}, sdk.ErrInvalidSignature
	}
	if err := sdk.CheckReplayWindow(at, conn.Now(), replayWindow); err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	return sdk.VerifiedWebhook{
		// A hash of the raw body only: a redelivery with a new timestamp still dedupes, and the
		// unsigned x-webhook-id header cannot turn a replay inside the window into a new key.
		DedupeKey:       sdk.DedupeHash(Code, string(in.RawBody)),
		ProviderEventID: strings.TrimSpace(in.Headers.Get(headerWebhookID)),
		Timestamp:       at,
		RawBody:         in.RawBody,
		Headers:         in.Headers,
	}, nil
}

func parseWebhookTimestamp(ts string) (time.Time, bool) {
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	if n > 1e12 {
		return time.UnixMilli(n).UTC(), true
	}
	return time.Unix(n, 0).UTC(), true
}

type webhookEvent struct {
	Type      string `json:"type"`
	EventTime string `json:"event_time"`
	Data      struct {
		Order *struct {
			OrderID       string      `json:"order_id"`
			OrderAmount   json.Number `json:"order_amount"`
			OrderCurrency string      `json:"order_currency"`
		} `json:"order"`
		Payment      *payment      `json:"payment"`
		ErrorDetails *errorDetails `json:"error_details"`
		Refund       *refund       `json:"refund"`
	} `json:"data"`
}

// ParseWebhook maps a verified Cashfree webhook. Unknown types are ignored, never errors.
func (a *Adapter) ParseWebhook(_ context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var ev webhookEvent
	if err := json.Unmarshal(v.RawBody, &ev); err != nil {
		return nil, fmt.Errorf("cashfree webhook: decode: %w", err)
	}
	at := parseTime(ev.EventTime)
	if at.IsZero() {
		at = v.Timestamp
	}
	if at.IsZero() {
		at = conn.Now()
	}
	switch ev.Type {
	case "PAYMENT_SUCCESS_WEBHOOK", "PAYMENT_FAILED_WEBHOOK", "PAYMENT_USER_DROPPED_WEBHOOK":
		if ev.Data.Order == nil || ev.Data.Order.OrderID == "" || ev.Data.Payment == nil {
			return nil, fmt.Errorf("cashfree webhook: %s without order/payment", ev.Type)
		}
		p := *ev.Data.Payment
		obs, err := paymentObservation(p, ev.Data.ErrorDetails, sdk.SourceWebhook, at)
		if err != nil {
			return nil, err
		}
		ref := &sdk.PaymentRef{
			ProviderReference: ev.Data.Order.OrderID,
			ProviderPaymentID: string(p.CFPaymentID),
		}
		if amt, err := amountOf(p.PaymentAmount, p.PaymentCurrency); err == nil && p.PaymentCurrency != "" {
			ref.Amount = sdk.Money{Amount: amt, Currency: p.PaymentCurrency}
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Payment: &obs, PaymentRef: ref}}, nil

	case "REFUND_STATUS_WEBHOOK", "AUTO_REFUND_STATUS_WEBHOOK":
		if ev.Data.Refund == nil || (ev.Data.Refund.RefundID == "" && ev.Data.Refund.CFRefundID == "") {
			return nil, fmt.Errorf("cashfree webhook: %s without refund", ev.Type)
		}
		r := *ev.Data.Refund
		obs, err := refundObservation(r, sdk.SourceWebhook, at)
		if err != nil {
			return nil, err
		}
		if ev.Type == "AUTO_REFUND_STATUS_WEBHOOK" {
			obs.Origin = "provider_auto"
		}
		ref := &sdk.RefundRef{
			ProviderReference: r.RefundID,
			ProviderRefundID:  string(r.CFRefundID),
			Payment: sdk.PaymentRef{
				ProviderReference: r.OrderID,
				ProviderPaymentID: string(r.CFPaymentID),
			},
		}
		return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Type, Refund: &obs, RefundRef: ref}}, nil
	}
	return []sdk.Observation{{EventType: ev.Type, Ignored: true}}, nil
}
