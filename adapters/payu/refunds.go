package payu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

type refundResponse struct {
	Status      flex   `json:"status"`
	Msg         string `json:"msg"`
	RequestID   flex   `json:"request_id"`
	TxnUpdateID flex   `json:"txn_update_id"`
	MihPayID    flex   `json:"mihpayid"`
	ErrorCode   flex   `json:"error_code"`
}

// refundAcceptedErrorCode: "The error_code value 102 should be treated as success"
// [Verified 2026-12].
const refundAcceptedErrorCode = "102"

// refundMessageCodes maps documented cancel_refund_transaction status-0 messages to provider
// codes [Verified 2026-12 messages]. All are definitive rejections except duplicate_token.
var refundMessageCodes = []struct{ substr, code string }{
	{"token already used", codeDuplicateToken},
	{"token is empty", "token_empty"},
	{"amount is empty", "amount_empty"},
	{"transaction not exists", "transaction_not_exists"},
	{"refund request failed", "refund_request_failed"},
	{"cancel request failed", "cancel_request_failed"},
}

const codeDuplicateToken = "duplicate_token"

// CreateRefund calls cancel_refund_transaction with var1 = mihpayid, var2 = compacted refund
// reference (token, ≤ 23 chars, unique per refund), var3 = decimal amount.
func (a *Adapter) CreateRefund(ctx context.Context, conn sdk.Connection, req sdk.CreateRefundRequest) (sdk.RefundObservation, error) {
	if err := validateMoney(req.Amount); err != nil {
		return sdk.RefundObservation{}, err
	}
	token, err := compactRef(req.ProviderReference, refundTokenMaxLen)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	amount, err := sdk.FormatDecimal(req.Amount.Amount, req.Amount.Currency)
	if err != nil {
		return sdk.RefundObservation{}, badRequest("%v", err)
	}
	mihpayid, err := a.payuPaymentID(ctx, conn, req.Payment, true)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	var r refundResponse
	if err := a.postservice(ctx, conn, "create_refund", "cancel_refund_transaction", []string{mihpayid, token, amount}, &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	if r.Status.String() != "1" && r.ErrorCode.String() != refundAcceptedErrorCode {
		return sdk.RefundObservation{}, refundRejection(r.Msg)
	}
	reqID := r.RequestID.String()
	if reqID == "" {
		reqID = r.TxnUpdateID.String()
	}
	return sdk.RefundObservation{
		State:             sdk.RefundProcessing, // "Refund Request Queued"
		ProviderRefundID:  reqID,
		ProviderStatusRaw: safeMessage(r.Msg),
		Amount:            req.Amount,
		ObservedAt:        conn.Now(),
		Source:            sdk.SourceSyncResponse,
	}, nil
}

func refundRejection(msg string) *sdk.AdapterError {
	lower := strings.ToLower(msg)
	code := "status_0"
	for _, m := range refundMessageCodes {
		if strings.Contains(lower, m.substr) {
			code = m.code
			break
		}
	}
	if code == "status_0" && (strings.Contains(lower, "hash") || strings.Contains(lower, "key")) {
		return statusZeroError("create_refund", msg)
	}
	ae := &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachYes, NotProcessed: true,
		ProviderCode: code, Err: fmt.Errorf("payu create_refund: %s", safeMessage(msg))}
	if code == codeDuplicateToken {
		// The token was used by an earlier request or a request is pending: the original may
		// have been processed. Not definitive → the core resolves by refund status inquiry.
		ae.ReachedProvider, ae.NotProcessed = sdk.ReachMaybe, false
	}
	return ae
}

// payuPaymentID returns the mihpayid, resolving it with verify_payment when unknown. With
// mustSucceed the transaction must be captured.
func (a *Adapter) payuPaymentID(ctx context.Context, conn sdk.Connection, ref sdk.PaymentRef, mustSucceed bool) (string, error) {
	if ref.ProviderPaymentID != "" {
		return ref.ProviderPaymentID, nil
	}
	cur, err := a.GetPayment(ctx, conn, ref)
	if err != nil {
		return "", err
	}
	if cur.ProviderPaymentID == "" || (mustSucceed && cur.State != sdk.AttemptSucceeded) {
		return "", badRequest("payment has no captured PayU transaction (state %s)", cur.State)
	}
	return cur.ProviderPaymentID, nil
}

type actionStatusResponse struct {
	Status             flex            `json:"status"`
	Msg                string          `json:"msg"`
	TransactionDetails json.RawMessage `json:"transaction_details"`
}

// GetRefund uses check_action_status: by request ID when known, otherwise by mihpayid
// (var2 = "payuid") filtered by our token. The docs disagree between check_action_status and
// check_action_status_txnid for the request-ID variant; the adapter uses check_action_status
// [Unverified].
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	now := conn.Now()
	notFound := sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}
	var vars []string
	var match func(refundDetail) bool
	if id := ref.ProviderRefundID; id != "" {
		vars = []string{id}
		match = func(d refundDetail) bool { return d.RequestID.String() == id }
	} else {
		if ref.ProviderReference == "" {
			return sdk.RefundObservation{}, badRequest("refund ref has no reference or provider id")
		}
		token, err := compactRef(ref.ProviderReference, refundTokenMaxLen)
		if err != nil {
			return sdk.RefundObservation{}, err
		}
		mihpayid, err := a.payuPaymentID(ctx, conn, ref.Payment, false)
		if err != nil {
			return sdk.RefundObservation{}, err
		}
		vars = []string{mihpayid, "payuid"}
		match = func(d refundDetail) bool { return d.Token.String() == token }
	}
	var r actionStatusResponse
	if err := a.postservice(ctx, conn, "get_refund", "check_action_status", vars, &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	for _, d := range refundDetails(r.TransactionDetails) {
		if match(d) {
			return refundObservation(d, sdk.SourceStatusInquiry, now), nil
		}
	}
	if r.Status.String() == "0" {
		lower := strings.ToLower(r.Msg)
		if strings.Contains(lower, "hash") || strings.Contains(lower, "key") {
			return sdk.RefundObservation{}, statusZeroError("get_refund", r.Msg)
		}
	}
	return notFound, nil
}
