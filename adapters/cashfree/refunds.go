package cashfree

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// refundIDRe: refund_id is 3 to 40 characters. The docs say "alphanumeric", but their own examples
// are refund_00912 and REF-123, so '_' and '-' are taken as allowed [Verified 2026-12-08: refunds/create].
var refundIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{3,40}$`)

type createRefundBody struct {
	RefundAmount json.Number `json:"refund_amount"`
	RefundID     string      `json:"refund_id"`
	RefundNote   string      `json:"refund_note,omitempty"`
	RefundSpeed  string      `json:"refund_speed"`
}

// CreateRefund refunds against the order (order_id = payment ProviderReference) with
// refund_id = refund ProviderReference.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.RefundObservation{}, err
	}
	if !refundIDRe.MatchString(req.ProviderReference) {
		return sdk.RefundObservation{}, badRequest("refund reference must match %s", refundIDRe)
	}
	if err := validateOrderID(req.Payment.ProviderReference); err != nil {
		return sdk.RefundObservation{}, err
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil {
		return sdk.RefundObservation{}, badRequest("%v", err)
	}
	speed := "STANDARD"
	if req.Speed == "instant" {
		speed = "INSTANT"
	}
	body := createRefundBody{
		RefundAmount: json.Number(amount),
		RefundID:     req.ProviderReference,
		RefundSpeed:  speed,
	}
	// refund_note is 3 to 100 characters. In the sandbox some literal notes simulate an outcome.
	switch n := text(req.Reason, 100); strings.ToUpper(n) {
	case "SUCCESS", "FAILED", "PENDING", "ACTIVE":
	default:
		body.RefundNote = n
	}
	key := req.IdempotencyKey
	if key == "" {
		key = req.OperationID
	}
	key = idempotencyKey("create_refund", key, req.ProviderReference)
	if req.Payment.Mandate != nil {
		return a.refundCharge(ctx, conn, req, body, key)
	}
	headers := map[string]string{"x-idempotency-key": key}
	var r refund
	if err := a.call(ctx, conn, "create_refund", "POST", refundPath(req.Payment.ProviderReference), body, headers, &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r, sdk.SourceSyncResponse, conn.Now())
}

// GetRefund fetches the refund by our refund_id (= refund ProviderReference).
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	now := conn.Now()
	if ref.ProviderReference == "" || ref.Payment.ProviderReference == "" {
		return sdk.RefundObservation{}, badRequest("refund ref needs refund and payment references")
	}
	if ref.Payment.Mandate != nil {
		return a.getChargeRefund(ctx, conn, ref)
	}
	var r refund
	err := a.call(ctx, conn, "get_refund", "GET",
		refundPath(ref.Payment.ProviderReference)+"/"+url.PathEscape(ref.ProviderReference), nil, nil, &r)
	if isNotFound(err) {
		return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r, sdk.SourceStatusInquiry, now)
}
