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
	// headerEventID is sent with webhook versions from 2025-01-01. It is not signed: recorded as
	// ProviderEventID, never the dedupe key.
	headerEventID = "x-idempotency-key"

	// replayWindow must outlast Cashfree's retries: 2, 10 and 30 minutes by default, more with a
	// custom policy, and the docs do not say that a retry is signed again. A replay inside the
	// window is harmless because the dedupe key is a hash of the body.
	replayWindow = 24 * time.Hour
)

// subscribedEvents are the webhook types the adapter maps [Verified 2026-12-08: the payments,
// refunds and disputes webhook pages below https://www.cashfree.com/docs/api-reference/payments/latest].
var subscribedEvents = []string{
	"PAYMENT_SUCCESS_WEBHOOK", "PAYMENT_FAILED_WEBHOOK", "PAYMENT_USER_DROPPED_WEBHOOK",
	"REFUND_STATUS_WEBHOOK", "DISPUTE_CREATED", "DISPUTE_UPDATED", "DISPUTE_CLOSED",
	"SUBSCRIPTION_STATUS_CHANGED", "SUBSCRIPTION_AUTH_STATUS", "SUBSCRIPTION_PAYMENT_SUCCESS", "SUBSCRIPTION_PAYMENT_FAILED",
	"SUBSCRIPTION_PAYMENT_CANCELLED", "SUBSCRIPTION_REFUND_STATUS",
}

// VerifyWebhook checks x-webhook-signature = Base64(HMAC-SHA256(timestamp + raw body, client
// secret)), without a separator, as Cashfree's own server SDKs do it [Verified 2026-12-08:
// PGVerifyWebhookSignature in github.com/cashfree/cashfree-pg-sdk-nodejs, and the samples at
// https://www.cashfree.com/docs/payments/online/webhooks/signature-verification]. The timestamp
// is in milliseconds; seconds are read too. It must be inside replayWindow (ErrReplayWindow).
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
	valid := sdk.EqualBase64(sdk.HMACSHA256(secret.Bytes(), append([]byte(ts), in.RawBody...)), sig)
	secret.Close()
	if !valid {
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
		// A hash of the raw body only: a redelivery with a new timestamp still dedupes, and an
		// unsigned header cannot turn a replay inside the window into a new key.
		DedupeKey:       sdk.DedupeHash(Code, string(in.RawBody)),
		ProviderEventID: strings.TrimSpace(in.Headers.Get(headerEventID)),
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
		Dispute      *struct {
			DisputeID  flexID      `json:"dispute_id"`
			ReasonCode flexID      `json:"reason_code"`
			Amount     json.Number `json:"dispute_amount"`
			Currency   string      `json:"dispute_amount_currency"` // from 2025-01-01
			Status     string      `json:"dispute_status"`
			RespondBy  string      `json:"respond_by"`
		} `json:"dispute"`
		OrderDetails struct {
			OrderID       string `json:"order_id"`
			OrderCurrency string `json:"order_currency"`
			CFPaymentID   flexID `json:"cf_payment_id"`
		} `json:"order_details"`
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
	if strings.HasPrefix(ev.Type, "SUBSCRIPTION_") {
		return parseSubscription(conn, ev.Type, v.RawBody, at)
	}
	switch ev.Type {
	case "PAYMENT_SUCCESS_WEBHOOK", "PAYMENT_FAILED_WEBHOOK", "PAYMENT_USER_DROPPED_WEBHOOK":
		if ev.Data.Order == nil || ev.Data.Order.OrderID == "" || ev.Data.Payment == nil {
			return nil, fmt.Errorf("cashfree webhook: %s without order/payment", ev.Type)
		}
		p := *ev.Data.Payment
		o := order{OrderAmount: ev.Data.Order.OrderAmount, OrderCurrency: ev.Data.Order.OrderCurrency}
		obs, err := paymentObservation(o, p, ev.Data.ErrorDetails, sdk.SourceWebhook, at)
		if err != nil {
			return nil, err
		}
		ref := &sdk.PaymentRef{
			ProviderReference: ev.Data.Order.OrderID,
			ProviderPaymentID: string(p.CFPaymentID),
		}
		if amt, err := amountOf(o.OrderAmount, o.OrderCurrency); err == nil && o.OrderCurrency != "" {
			ref.Amount = sdk.Money{Amount: amt, Currency: o.OrderCurrency}
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Payment: &obs, PaymentRef: ref}}, nil

		// AUTO_REFUND_STATUS_WEBHOOK is ignored: Cashfree sends back a late or second payment on the
	// order, never the one that paid it, so it is no refund of the PayMesh payment.
	case "REFUND_STATUS_WEBHOOK":
		if ev.Data.Refund == nil || (ev.Data.Refund.RefundID == "" && ev.Data.Refund.CFRefundID == "") {
			return nil, fmt.Errorf("cashfree webhook: %s without refund", ev.Type)
		}
		r := *ev.Data.Refund
		obs, err := refundObservation(r, sdk.SourceWebhook, at)
		if err != nil {
			return nil, err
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

	case "DISPUTE_CREATED", "DISPUTE_UPDATED", "DISPUTE_CLOSED":
		d, od := ev.Data.Dispute, ev.Data.OrderDetails
		if d == nil || d.DisputeID == "" || od.OrderID == "" {
			return nil, fmt.Errorf("cashfree webhook: %s without dispute/order", ev.Type)
		}
		st, ok := disputeState(ev.Type, strings.ToUpper(strings.Trim(d.Status, `"`)))
		if !ok {
			break
		}
		cur := d.Currency
		if cur == "" {
			cur = od.OrderCurrency
		}
		amt, err := amountOf(d.Amount, cur)
		if err != nil {
			return nil, fmt.Errorf("cashfree webhook: dispute_amount: %w", err)
		}
		ref := sdk.PaymentRef{ProviderReference: od.OrderID, ProviderPaymentID: string(od.CFPaymentID)}
		do := &sdk.DisputeObservation{ProviderDisputeID: string(d.DisputeID), Payment: ref, Amount: sdk.Money{Amount: amt, Currency: cur},
			NetworkReasonCode: string(d.ReasonCode), Status: st, EvidenceDueBy: disputeDue(d.RespondBy), ObservedAt: at}
		return []sdk.Observation{{Kind: sdk.ObsDispute, EventType: ev.Type, Dispute: do, PaymentRef: &ref}}, nil
	}
	return []sdk.Observation{{EventType: ev.Type, Ignored: true}}, nil
}
