package payu

import (
	"context"
	"encoding/json"
	"errors"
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
// [Verified 2026-12-08, reference/refund_transaction_api].
const refundAcceptedErrorCode = "102"

// refundRejectionCodes are the error_code values that say PayU refused the request
// [Verified 2026-12-08, reference/error-codes-for-refund-initiation]. Every other code (queued,
// pending, token exists, already logged, lock, internal error) leaves open whether a refund
// exists, so the refund status decides.
var refundRejectionCodes = map[string]bool{
	"103": true, "105": true, "110": true, "111": true, "113": true, "116": true, "117": true, "121": true, "124": true,
	"128": true, "129": true, "130": true, "214": true, "232": true, "233": true, "234": true, "235": true, "236": true,
	"237": true, "238": true, "239": true, "241": true, "242": true, "246": true, "247": true, "251": true, "252": true,
	"253": true, "254": true, "255": true, "256": true, "263": true, "266": true, "270": true, "299": true, "304": true, "305": true,
}

// refundRejectionMessages are the documented status-0 messages of requests PayU did not take
// [Verified 2026-12-08, reference/refund_transaction_api].
var refundRejectionMessages = map[string]string{
	"token is empty":         "token_empty",
	"amount is empty":        "amount_empty",
	"transaction not exists": "transaction_not_exists",
}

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
		return sdk.RefundObservation{}, refundRejection(r)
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

func refundRejection(r refundResponse) *sdk.AdapterError {
	code := r.ErrorCode.String()
	definitive := refundRejectionCodes[code]
	if code == "" {
		code = "status_0"
		for m, c := range refundRejectionMessages {
			if strings.Contains(strings.ToLower(r.Msg), m) {
				code, definitive = c, true
			}
		}
		if code == "status_0" && credentialMessageRe.MatchString(r.Msg) {
			return statusZeroError("create_refund", r.Msg)
		}
	}
	ae := &sdk.AdapterError{Class: sdk.ErrBadRequest, ReachedProvider: sdk.ReachMaybe,
		ProviderCode: code, Err: fmt.Errorf("payu create_refund: %s", safeMessage(r.Msg))}
	if definitive {
		ae.ReachedProvider, ae.NotProcessed = sdk.ReachYes, true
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

// noActionFound is PayU's answer for an id without actions
// [Verified 2026-12-08, reference/check_action_status_api_with_payu_id].
const noActionFound = "No action status found"

// GetRefund lists the actions of the payment with check_action_status (var1 = mihpayid,
// var2 = "payuid") and finds the refund by its request id or our token. PayU's lookup by request
// id is not used: its documentation names two different commands for it.
//
// A refund is "not found" only when PayU answered with the payment's actions, or said there are
// none. Any other answer is an error: the core fails a refund that is not found, and the
// merchant would then send a second one.
func (a *Adapter) GetRefund(ctx context.Context, conn sdk.Connection, ref sdk.RefundRef) (sdk.RefundObservation, error) {
	if ref.ProviderReference == "" && ref.ProviderRefundID == "" {
		return sdk.RefundObservation{}, badRequest("refund ref has no reference or provider id")
	}
	token := ""
	if ref.ProviderReference != "" {
		t, err := compactRef(ref.ProviderReference, refundTokenMaxLen)
		if err != nil && ref.ProviderRefundID == "" {
			return sdk.RefundObservation{}, err
		}
		token = t
	}
	mihpayid, err := a.payuPaymentID(ctx, conn, ref.Payment, false)
	if err != nil {
		return sdk.RefundObservation{}, err
	}
	var r actionStatusResponse
	if err := a.postservice(ctx, conn, "get_refund", "check_action_status", []string{mihpayid, "payuid"}, &r); err != nil {
		return sdk.RefundObservation{}, err
	}
	now := conn.Now()
	details := refundDetails(r.TransactionDetails)
	for _, d := range details {
		if strings.EqualFold(d.Action.String(), "capture") {
			continue
		}
		if (token != "" && d.Token.String() == token) || (ref.ProviderRefundID != "" && d.RequestID.String() == ref.ProviderRefundID) {
			return refundObservation(d, sdk.SourceStatusInquiry, now), nil
		}
	}
	if (r.Status.String() == "1" && len(details) > 0) || strings.Contains(string(r.TransactionDetails), noActionFound) {
		return sdk.RefundObservation{State: sdk.RefundUnknown, NotFound: true, Source: sdk.SourceStatusInquiry, ObservedAt: now}, nil
	}
	if r.Status.String() == "0" {
		return sdk.RefundObservation{}, statusZeroError("get_refund", r.Msg)
	}
	return sdk.RefundObservation{}, sdk.ProtocolError(200, errors.New("payu get_refund: transaction_details missing"))
}
