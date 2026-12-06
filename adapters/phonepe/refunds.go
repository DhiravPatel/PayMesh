package phonepe

import (
	"context"
	"fmt"
	"net/url"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// kindParam is a PayMesh routing hint appended to the refund callback URL so ParseWebhook can
// tell refund callbacks from payment callbacks. It is not covered by PhonePe's checksum.
const kindParam = "paymesh_kind"

type refundPayload struct {
	MerchantID            string `json:"merchantId"`
	MerchantUserID        string `json:"merchantUserId"`
	OriginalTransactionID string `json:"originalTransactionId"`
	MerchantTransactionID string `json:"merchantTransactionId"`
	Amount                int64  `json:"amount"`
	CallbackURL           string `json:"callbackUrl,omitempty"`
}

func refundCallbackURL(notify string) string {
	if notify == "" {
		return ""
	}
	u, err := url.Parse(notify)
	if err != nil {
		return notify
	}
	q := u.Query()
	q.Set(kindParam, "refund")
	u.RawQuery = q.Encode()
	return u.String()
}

// CreateRefund calls /pg/v1/refund with merchantTransactionId = refund ProviderReference and
// originalTransactionId = the payment's merchantTransactionId [Unverified field semantics].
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
	c, err := loadCreds(ctx, conn)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	p := refundPayload{
		MerchantID: c.merchantID, MerchantUserID: merchantUserID(req.Payment.ProviderReference),
		OriginalTransactionID: req.Payment.ProviderReference, MerchantTransactionID: req.ProviderReference,
		Amount: req.Amount.Amount, CallbackURL: refundCallbackURL(conn.NotifyURL),
	}
	env, err := a.call(ctx, conn, c, "create_refund", "POST", apiRefund, p)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	d, derr := decodeData(env.Data)
	if derr != nil {
		return sdk.RefundObservation{}, sdk.ProtocolError(200, fmt.Errorf("phonepe create_refund: decode data: %w", derr))
	}
	if _, ok := refundCodeMap.Lookup(env.Code); !ok {
		if _, ok := refundStateMap.Lookup(d.State); !ok {
			return sdk.RefundObservation{}, sdk.ProtocolError(200, fmt.Errorf("phonepe create_refund: unexpected code %q", env.Code))
		}
	}
	obs := refundObservation(env, d, sdk.SourceSyncResponse, conn.Now())
	if obs.Amount.Amount == 0 {
		obs.Amount = req.Amount
	}
	return obs, nil
}

// GetRefund queries the status API with the refund's merchantTransactionId.
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	if err := validateReference(ref.ProviderReference); err != nil {
		return sdk.RefundObservation{}, err
	}
	env, d, err := a.status(ctx, conn, "get_refund", ref.ProviderReference)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	return refundObservation(env, d, sdk.SourceStatusInquiry, conn.Now()), nil
}
