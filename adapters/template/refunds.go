package template

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// createRefundBody is the provider's create-refund request.
// TEMPLATE: the provider's request shape.
type createRefundBody struct {
	Reference string `json:"reference"`
	Amount    string `json:"amount"`
	Currency  string `json:"currency"`
	Reason    string `json:"reason,omitempty"`
}

var errBadRefundResponse = errors.New(Code + ": refund response has no id")

// CreateRefund refunds a captured payment. The refund reference is derived from the refund ID
// (REQ-RFD-009), so a lost response is recoverable through GetRefund by reference.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.RefundObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.RefundObservation{}, err
	}
	amount, err := formatAmount(req.Amount)
	if err != nil {
		return sdk.RefundObservation{}, badRequest("%v", err)
	}
	paymentID, err := a.providerPaymentID(ctx, conn, req.Payment)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	body := createRefundBody{Reference: req.ProviderReference, Amount: amount, Currency: req.Amount.Currency,
		Reason: safeMessage(req.Reason)}
	var r providerRefund
	if err := a.call(ctx, conn, "create_refund", http.MethodPost, "/v1/payments/"+url.PathEscape(paymentID)+"/refunds",
		body, idempotencyKey(req.OperationID, req.IdempotencyKey), &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	if r.ID == "" {
		return sdk.RefundObservation{}, sdk.ProtocolError(200, errBadRefundResponse)
	}
	return refundObservation(r, sdk.SourceSyncResponse, conn.Now()), nil
}

// providerPaymentID returns the provider payment ID, resolving it by reference when the core
// does not know it yet.
func (a *Adapter) providerPaymentID(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef) (string, error) {
	if ref.ProviderPaymentID != "" {
		return ref.ProviderPaymentID, nil
	}
	obs, err := a.GetPayment(ctx, conn, ref)
	if err != nil {
		return "", err
	}
	if obs.NotFound || obs.ProviderPaymentID == "" {
		return "", badRequest("payment not found at provider")
	}
	return obs.ProviderPaymentID, nil
}

// GetRefund is the refund status inquiry: by provider refund ID when known, else by reference.
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	var path string
	switch {
	case ref.ProviderRefundID != "":
		path = "/v1/refunds/" + url.PathEscape(ref.ProviderRefundID)
	case ref.ProviderReference != "":
		if err := validateReference(ref.ProviderReference); err != nil {
			return sdk.RefundObservation{}, err
		}
		path = "/v1/refunds/by-reference/" + url.PathEscape(ref.ProviderReference)
	default:
		return sdk.RefundObservation{}, badRequest("refund ref has neither a provider ID nor a reference")
	}
	var r providerRefund
	if err := a.call(ctx, conn, "get_refund", http.MethodGet, path, nil, "", &r); err != nil {
		if isNotFound(err) {
			return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
		}
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r, sdk.SourceStatusInquiry, conn.Now()), nil
}
