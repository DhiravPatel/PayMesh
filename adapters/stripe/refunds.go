package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// refund is the subset of the Stripe Refund object the adapter reads.
type refund struct {
	ID                 string            `json:"id"`
	Object             string            `json:"object"`
	Amount             int64             `json:"amount"`
	Currency           string            `json:"currency"`
	Status             string            `json:"status"`
	FailureReason      string            `json:"failure_reason"`
	PaymentIntent      json.RawMessage   `json:"payment_intent"`
	Charge             json.RawMessage   `json:"charge"`
	Metadata           map[string]string `json:"metadata"`
	Created            int64             `json:"created"`
	DestinationDetails *struct {
		Card *struct {
			Reference     string `json:"reference"`
			ReferenceType string `json:"reference_type"`
		} `json:"card"`
	} `json:"destination_details"`
}

// stripeRefundReasons are the reason values Stripe accepts; other PayMesh reasons
// are kept in metadata only.
var stripeRefundReasons = map[string]bool{"duplicate": true, "fraudulent": true, "requested_by_customer": true}

// CreateRefund implements sdk.Provider: POST /v1/refunds with the PaymentIntent ID.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	idem, err := idempotencyKey(req.OperationID)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	if req.Payment.ProviderPaymentID == "" {
		return sdk.RefundObservation{}, badRequest("refund needs the PaymentIntent ID")
	}
	if req.ProviderReference == "" || len(req.ProviderReference) > referenceMaxLen {
		return sdk.RefundObservation{}, badRequest("refund reference empty or too long")
	}
	amt, err := toStripeAmount(req.Amount)
	if err != nil {
		return sdk.RefundObservation{}, badRequest("amount: %v", err)
	}
	form := url.Values{}
	form.Set("payment_intent", req.Payment.ProviderPaymentID)
	form.Set("amount", strconv.FormatInt(amt, 10))
	if stripeRefundReasons[req.Reason] {
		form.Set("reason", req.Reason)
	}
	setMetadata(form, "metadata", req.ProviderReference, req.Metadata)
	_, body, err := a.call(ctx, conn, http.MethodPost, "/v1/refunds", form, idem)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	r, err := decodeRefund(body)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	return mapRefund(conn, r, sdk.SourceSyncResponse, time.Time{}), nil
}

// GetRefund implements sdk.Provider: by refund ID, or — when the create response was lost —
// by listing the PaymentIntent's refunds and matching metadata[paymesh_ref] (only
// Search is documented as delayed, https://docs.stripe.com/search; that lists are immediately
// consistent is not documented either [Unverified]).
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	if ref.ProviderRefundID != "" {
		status, body, err := a.call(ctx, conn, http.MethodGet, "/v1/refunds/"+pathID(ref.ProviderRefundID), nil, "")
		if err != nil {
			if status == http.StatusNotFound {
				return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, ObservedAt: conn.Now(), Source: sdk.SourceStatusInquiry}, nil
			}
			return sdk.RefundObservation{}, err
		}
		r, err := decodeRefund(body)
		if err != nil {
			return sdk.RefundObservation{}, err
		}
		return mapRefund(conn, r, sdk.SourceStatusInquiry, time.Time{}), nil
	}
	if ref.Payment.ProviderPaymentID == "" || ref.ProviderReference == "" {
		return sdk.RefundObservation{}, unsupported("refund inquiry needs the refund ID or the PaymentIntent ID and reference")
	}
	cursor := ""
	for page := 0; page < 10; page++ { // at most 1000 refunds per payment
		q := url.Values{"payment_intent": {ref.Payment.ProviderPaymentID}, "limit": {"100"}}
		if cursor != "" {
			q.Set("starting_after", cursor)
		}
		_, body, err := a.call(ctx, conn, http.MethodGet, "/v1/refunds", q, "")
		if err != nil {
			return sdk.RefundObservation{}, err
		}
		var list struct {
			Data    []refund `json:"data"`
			HasMore bool     `json:"has_more"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return sdk.RefundObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable refund list"))
		}
		for _, r := range list.Data {
			if r.Metadata[metaRef] == ref.ProviderReference {
				return mapRefund(conn, r, sdk.SourceStatusInquiry, time.Time{}), nil
			}
		}
		if !list.HasMore || len(list.Data) == 0 {
			break
		}
		cursor = list.Data[len(list.Data)-1].ID
	}
	return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, ObservedAt: conn.Now(), Source: sdk.SourceStatusInquiry}, nil
}

func decodeRefund(b []byte) (refund, error) {
	var r refund
	if err := json.Unmarshal(b, &r); err != nil || r.ID == "" || r.Status == "" {
		return r, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable refund"))
	}
	return r, nil
}

func mapRefund(conn sdk.Connection, r refund, src sdk.ObservationSource, observedAt time.Time) sdk.RefundObservation {
	if observedAt.IsZero() {
		observedAt = conn.Now()
	}
	state, ok := refundStatuses.Lookup(r.Status)
	if !ok {
		state = sdk.RefundUnknown
	}
	obs := sdk.RefundObservation{State: state, ProviderRefundID: r.ID, ProviderStatusRaw: r.Status,
		ObservedAt: observedAt, Source: src}
	if m, err := fromStripeAmount(r.Amount, r.Currency); err == nil {
		obs.Amount = m
	}
	if state == sdk.RefundFailed {
		switch {
		case r.FailureReason != "":
			obs.Failure, _ = refundFailureReasons.Map(r.FailureReason, "refund failed")
		case r.Status == "canceled":
			obs.Failure = sdk.NewFailure(sdk.FailCancelled, "canceled", "refund canceled")
		default:
			obs.Failure = sdk.NewFailure(sdk.FailUnknown, "", "refund failed")
		}
	}
	if d := r.DestinationDetails; d != nil && d.Card != nil && d.Card.ReferenceType == "acquirer_reference_number" {
		obs.ARN = d.Card.Reference
	}
	return obs
}
