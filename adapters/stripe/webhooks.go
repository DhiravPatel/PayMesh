package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// VerifyWebhook implements the Stripe-Signature scheme [Verified 2026-12,
// https://docs.stripe.com/webhooks#verify-manually]:
//
//	Stripe-Signature: t=<unix>,v1=<hex>,v1=<hex>,v0=<ignored>,...
//	v1 = hex(HMAC-SHA256(endpoint secret, t + "." + raw body))
//
// Any v1 entry may match (several are sent while a rolled secret is still active); other
// schemes and debug entries are ignored. The timestamp is checked after the signature, with a
// 300 s tolerance. The dedupe key is the event ID.
func (a *Adapter) VerifyWebhook(ctx context.Context, conn sdk.Connection, in sdk.WebhookInput) (sdk.VerifiedWebhook, error) {
	if conn.Credentials == nil {
		return sdk.VerifiedWebhook{}, fmt.Errorf("stripe: %w", sdk.ErrMissingSecret)
	}
	secret, err := conn.Credentials.Get(ctx, credWebhookSecret)
	if err != nil || secret.Empty() {
		return sdk.VerifiedWebhook{}, fmt.Errorf("stripe: %w", sdk.ErrMissingSecret)
	}
	defer secret.Close()

	ts, sigs := parseSignatureHeader(in.Headers.Get("Stripe-Signature"))
	if ts == "" || len(sigs) == 0 {
		return sdk.VerifiedWebhook{}, fmt.Errorf("stripe: malformed Stripe-Signature: %w", sdk.ErrInvalidSignature)
	}
	msg := make([]byte, 0, len(ts)+1+len(in.RawBody))
	msg = append(append(append(msg, ts...), '.'), in.RawBody...)
	mac := sdk.HMACSHA256(secret.Bytes(), msg)
	ok := false
	for _, s := range sigs {
		if sdk.EqualHex(mac, s) {
			ok = true // keep looping: constant work regardless of position
		}
	}
	if !ok {
		return sdk.VerifiedWebhook{}, fmt.Errorf("stripe: %w", sdk.ErrInvalidSignature)
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return sdk.VerifiedWebhook{}, fmt.Errorf("stripe: bad timestamp: %w", sdk.ErrInvalidSignature)
	}
	signedAt := time.Unix(sec, 0).UTC()
	now := in.ReceivedAt
	if now.IsZero() {
		now = conn.Now()
	}
	if err := sdk.CheckReplayWindow(signedAt, now, webhookTolerance); err != nil {
		return sdk.VerifiedWebhook{}, err
	}
	// Only the event envelope's id/type are read here (the dedupe key needs the id).
	var env struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	_ = json.Unmarshal(in.RawBody, &env)
	dedupe := env.ID
	if dedupe == "" {
		dedupe = sdk.DedupeHash(Code, string(in.RawBody))
	}
	return sdk.VerifiedWebhook{
		DedupeKey: dedupe, ProviderEventID: env.ID, EventType: env.Type, Timestamp: signedAt,
		RawBody: in.RawBody, Headers: in.Headers,
	}, nil
}

func parseSignatureHeader(h string) (ts string, v1 []string) {
	for _, part := range strings.Split(h, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			if v != "" {
				v1 = append(v1, v)
			}
		}
	}
	return ts, v1
}

type event struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Created  int64  `json:"created"`
	Livemode bool   `json:"livemode"`
	Data     struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

type dispute struct {
	ID                string          `json:"id"`
	Amount            int64           `json:"amount"`
	Currency          string          `json:"currency"`
	Status            string          `json:"status"`
	Reason            string          `json:"reason"`
	PaymentIntent     json.RawMessage `json:"payment_intent"`
	Charge            json.RawMessage `json:"charge"`
	NetworkReasonCode string          `json:"network_reason_code"`
	EvidenceDetails   *struct {
		DueBy int64 `json:"due_by"`
	} `json:"evidence_details"`
	PaymentMethodDetails *struct {
		Card *struct {
			NetworkReasonCode string `json:"network_reason_code"`
		} `json:"card"`
	} `json:"payment_method_details"`
}

// ParseWebhook implements sdk.Provider. Unknown types, and events whose livemode does not
// match the connection environment, are returned as Ignored observations.
func (a *Adapter) ParseWebhook(_ context.Context, conn sdk.Connection, v sdk.VerifiedWebhook) ([]sdk.Observation, error) {
	var ev event
	if err := json.Unmarshal(v.RawBody, &ev); err != nil {
		return nil, sdk.ProtocolError(0, errors.New("stripe: unparseable event"))
	}
	ignored := []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Ignored: true}}
	h, known := eventTypes[ev.Type]
	if !known || ev.Livemode != (conn.Environment == sdk.EnvLive) || len(ev.Data.Object) == 0 {
		return ignored, nil
	}
	at := time.Unix(ev.Created, 0).UTC()
	if ev.Created == 0 {
		at = v.Timestamp
	}
	switch h {
	case evPaymentIntent:
		var pi paymentIntent
		if json.Unmarshal(ev.Data.Object, &pi) != nil || pi.ID == "" {
			return ignored, nil
		}
		obs := a.mapPaymentIntent(conn, pi, sdk.SourceWebhook, at)
		if ev.Type == "payment_intent.payment_failed" && obs.State != sdk.AttemptFailed {
			obs.State = sdk.AttemptFailed
			obs.Failure = mapDecline("", "", "")
			if e := pi.LastPaymentError; e != nil {
				obs.Failure = mapDecline(e.DeclineCode, e.Code, e.Message)
			}
		}
		obs.NextAction = nil // next actions are delivered on the API path, never via webhooks
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Payment: &obs,
			PaymentRef: &sdk.PaymentRef{ProviderReference: pi.Metadata[metaRef], ProviderPaymentID: pi.ID}}}, nil
	case evCheckoutSession:
		var cs checkoutSession
		if json.Unmarshal(ev.Data.Object, &cs) != nil || cs.ID == "" {
			return ignored, nil
		}
		obs := a.mapCheckoutSession(conn, cs, sdk.SourceWebhook, at)
		switch ev.Type {
		case "checkout.session.async_payment_succeeded":
			obs.State, obs.Failure = sdk.AttemptSucceeded, nil
		case "checkout.session.async_payment_failed":
			obs.State, obs.Failure = sdk.AttemptFailed, sdk.NewFailure(sdk.FailProcessingError, "async_payment_failed", "payment failed")
		}
		obs.NextAction = nil
		ref := cs.Metadata[metaRef]
		if ref == "" {
			ref = cs.ClientRefID
		}
		return []sdk.Observation{{Kind: sdk.ObsPayment, EventType: ev.Type, Payment: &obs,
			PaymentRef: &sdk.PaymentRef{ProviderReference: ref, ProviderOrderID: cs.ID, ProviderPaymentID: obs.ProviderPaymentID}}}, nil
	case evRefund:
		var r refund
		if json.Unmarshal(ev.Data.Object, &r) != nil || r.ID == "" || r.Object != "refund" {
			return ignored, nil
		}
		return []sdk.Observation{refundObservation(conn, ev.Type, r, at)}, nil
	case evChargeRefunded:
		// Since API 2022-11-15 Charge.refunds is not included by default, so this event usually
		// carries no refund objects; refund.* events are the primary source.
		var ch struct {
			Refunds *struct {
				Data []refund `json:"data"`
			} `json:"refunds"`
		}
		if json.Unmarshal(ev.Data.Object, &ch) != nil || ch.Refunds == nil || len(ch.Refunds.Data) == 0 {
			return []sdk.Observation{{Kind: sdk.ObsRefund, EventType: ev.Type, Ignored: true}}, nil
		}
		out := make([]sdk.Observation, 0, len(ch.Refunds.Data))
		for _, r := range ch.Refunds.Data {
			if r.ID != "" {
				out = append(out, refundObservation(conn, ev.Type, r, at))
			}
		}
		return out, nil
	case evDispute:
		var d dispute
		if json.Unmarshal(ev.Data.Object, &d) != nil || d.ID == "" {
			return ignored, nil
		}
		status, ok := disputeStatuses.Lookup(d.Status)
		if !ok {
			return []sdk.Observation{{Kind: sdk.ObsDispute, EventType: ev.Type, Ignored: true}}, nil
		}
		do := &sdk.DisputeObservation{ProviderDisputeID: d.ID, Reason: d.Reason, Status: status, ObservedAt: at,
			NetworkReasonCode: d.NetworkReasonCode,
			Payment:           sdk.PaymentRef{ProviderPaymentID: rawID(d.PaymentIntent)}}
		if do.NetworkReasonCode == "" && d.PaymentMethodDetails != nil && d.PaymentMethodDetails.Card != nil {
			do.NetworkReasonCode = d.PaymentMethodDetails.Card.NetworkReasonCode
		}
		if m, err := fromStripeAmount(d.Amount, d.Currency); err == nil {
			do.Amount = m
		}
		if d.EvidenceDetails != nil && d.EvidenceDetails.DueBy > 0 {
			do.EvidenceDueBy = time.Unix(d.EvidenceDetails.DueBy, 0).UTC()
		}
		ref := do.Payment
		return []sdk.Observation{{Kind: sdk.ObsDispute, EventType: ev.Type, Dispute: do, PaymentRef: &ref}}, nil
	}
	return ignored, nil
}

func refundObservation(conn sdk.Connection, evType string, r refund, at time.Time) sdk.Observation {
	obs := mapRefund(conn, r, sdk.SourceWebhook, at)
	if evType == "refund.failed" && obs.State != sdk.RefundFailed {
		obs.State = sdk.RefundFailed
		obs.Failure, _ = refundFailureReasons.Map(r.FailureReason, "refund failed")
	}
	pid := rawID(r.PaymentIntent)
	return sdk.Observation{Kind: sdk.ObsRefund, EventType: evType, Refund: &obs,
		RefundRef: &sdk.RefundRef{ProviderReference: r.Metadata[metaRef], ProviderRefundID: r.ID,
			Payment: sdk.PaymentRef{ProviderPaymentID: pid}}}
}
