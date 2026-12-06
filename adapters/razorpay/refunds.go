package razorpay

import (
	"context"
	"fmt"
	"net/url"
	"regexp"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

type createRefundBody struct {
	Amount  int64             `json:"amount"`
	Speed   string            `json:"speed,omitempty"`
	Receipt string            `json:"receipt"`
	Notes   map[string]string `json:"notes,omitempty"`
}

// refundIdemKeyRe is the documented X-Refund-Idempotency constraint: ≥ 10 characters of
// letters, digits, '-' and '_' [Verified 2026-12].
var refundIdemKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{10,}$`)

// CreateRefund refunds a captured payment with receipt = refund ProviderReference.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.RefundObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.RefundObservation{}, err
	}
	pid, err := a.capturedPaymentID(ctx, conn, req.Payment)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	speed := "normal"
	if req.Speed == "instant" {
		speed = "optimum" // Razorpay's "instant where possible" speed [Verified 2026-12]
	}
	body := createRefundBody{
		Amount: req.Amount.Amount, Speed: speed, Receipt: req.ProviderReference,
		Notes: map[string]string{noteRef: req.ProviderReference},
	}
	var headers map[string]string
	// Defence in depth on top of receipt uniqueness: the documented refund idempotency header.
	// The key derives deterministically from the refund reference, so resends reuse it.
	if key := req.ProviderReference; refundIdemKeyRe.MatchString(key) {
		headers = map[string]string{"X-Refund-Idempotency": key}
	}
	var r refund
	if err := a.call(ctx, conn, "create_refund", "POST", "/v1/payments/"+url.PathEscape(pid)+"/refund", nil, body, headers, &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r, sdk.SourceSyncResponse, conn.Now()), nil
}

// capturedPaymentID returns the provider payment ID that captured the funds, resolving it via
// status inquiry when the core does not have it.
func (a *Adapter) capturedPaymentID(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (string, error) {
	if ref.ProviderPaymentID != "" {
		return ref.ProviderPaymentID, nil
	}
	cur, err := a.GetPayment(ctx, conn, ref)
	if err != nil {
		return "", err
	}
	if cur.State != sdk.AttemptSucceeded || cur.ProviderPaymentID == "" {
		return "", badRequest("payment has no captured provider payment (state %s)", cur.State)
	}
	return cur.ProviderPaymentID, nil
}

// GetRefund fetches a refund by ID, or — when the create response was lost — finds it among
// the payment's refunds by receipt.
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	now := conn.Now()
	notFound := sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}
	if ref.ProviderRefundID != "" {
		var r refund
		err := a.call(ctx, conn, "get_refund", "GET", "/v1/refunds/"+url.PathEscape(ref.ProviderRefundID), nil, nil, nil, &r)
		if isNotFound(err) {
			return notFound, nil
		}
		if err != nil {
			return sdk.RefundObservation{}, err
		}
		return refundObservation(r, sdk.SourceStatusInquiry, now), nil
	}
	if ref.ProviderReference == "" {
		return sdk.RefundObservation{}, badRequest("refund ref has no reference or provider id")
	}
	pid, err := a.capturedPaymentID(ctx, conn, ref.Payment)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	for skip := 0; skip < 1000; skip += 100 {
		var c collection
		err := a.call(ctx, conn, "get_refund", "GET", "/v1/payments/"+url.PathEscape(pid)+"/refunds",
			map[string]string{"count": "100", "skip": itoa(skip)}, nil, nil, &c)
		if err != nil {
			return sdk.RefundObservation{}, err
		}
		refunds, err := decodeItems[refund](&c)
		if err != nil {
			return sdk.RefundObservation{}, sdk.ProtocolError(200, fmt.Errorf("razorpay get_refund: decode refunds: %w", err))
		}
		for _, r := range refunds {
			if r.Receipt == ref.ProviderReference {
				return refundObservation(r, sdk.SourceStatusInquiry, now), nil
			}
		}
		if len(refunds) < 100 {
			break
		}
	}
	return notFound, nil
}
