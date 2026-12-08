package phonepe

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

type refundRequest struct {
	MerchantRefundID        string `json:"merchantRefundId"`
	OriginalMerchantOrderID string `json:"originalMerchantOrderId"`
	Amount                  int64  `json:"amount"`
}

// CreateRefund refunds part or all of an order under merchantRefundId = ProviderReference.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.RefundObservation{}, err
	}
	if err := validateReference(req.ProviderReference); err != nil {
		return sdk.RefundObservation{}, err
	}
	if err := validateReference(req.Payment.ProviderReference); err != nil {
		return sdk.RefundObservation{}, badRequest("refund needs the original payment reference")
	}
	var r refund
	err := a.call(ctx, conn, "create_refund", "POST", pathRefund, refundRequest{MerchantRefundID: req.ProviderReference,
		OriginalMerchantOrderID: req.Payment.ProviderReference, Amount: req.Amount.Amount}, &r)
	if rejected(err) {
		// As for orders, a repeated merchantRefundId may look like an invalid request. An existing
		// refund is the answer; the rejection stands only if PhonePe refuses to show one, too.
		ae := sdk.AsAdapterError(err)
		cur, serr := a.refundStatus(ctx, conn, "create_refund", req.ProviderReference)
		switch {
		case serr == nil:
			return refundObservation(cur, sdk.SourceSyncResponse, conn.Now()), nil
		case !rejected(serr):
			ae.ReachedProvider, ae.NotProcessed = sdk.ReachMaybe, false
		}
		return sdk.RefundObservation{}, ae
	}
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	if _, ok := refundStateMap.Lookup(r.State); !ok {
		return sdk.RefundObservation{}, sdk.ProtocolError(200, fmt.Errorf("phonepe create_refund: unexpected state %q", safeCode(r.State)))
	}
	obs := refundObservation(r, sdk.SourceSyncResponse, conn.Now())
	if obs.Amount.Amount == 0 {
		obs.Amount = req.Amount
	}
	return obs, nil
}

func (a *Adapter) refundStatus(ctx context.Context, conn sdk.Connection, op, ref string) (refund, error) {
	var r refund
	if err := a.call(ctx, conn, op, "GET", pathRefund+"/"+url.PathEscape(ref)+"/status", nil, &r); err != nil {
		return refund{}, err
	}
	if r.State == "" || (r.MerchantRefundID != "" && r.MerchantRefundID != ref) {
		return refund{}, sdk.ProtocolError(200, fmt.Errorf("phonepe %s: response is not about this refund", op))
	}
	return r, nil
}

// GetRefund asks for a refund by our reference. PhonePe does not document its answer for an
// unknown refund. The core fails a refund that is not found, and the merchant would then send a
// second one, so only an answer that plainly says so counts [Unverified wording, by analogy with
// the documented "No entry found for given merchant order id"].
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	if err := validateReference(ref.ProviderReference); err != nil {
		return sdk.RefundObservation{}, err
	}
	r, err := a.refundStatus(ctx, conn, "get_refund", ref.ProviderReference)
	var ae *sdk.AdapterError
	if errors.As(err, &ae) && rejected(err) && ae.ProviderCode != codeNoSuchOrder &&
		strings.Contains(strings.ToLower(ae.Error()), "no entry found") {
		return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, ProviderStatusRaw: ae.ProviderCode,
			Source: sdk.SourceStatusInquiry, ObservedAt: conn.Now()}, nil
	}
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(r, sdk.SourceStatusInquiry, conn.Now()), nil
}
