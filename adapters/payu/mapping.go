package payu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// ---- provider entities ----

// txnDetail is one verify_payment transaction_details entry [Verified 2026-12 field list]. The
// same shape is built from callback fields for webhooks.
type txnDetail struct {
	MihPayID          flex `json:"mihpayid"`
	MihPayUpID        flex `json:"mihpayupid"` // the docs' field table uses this spelling
	TxnID             flex `json:"txnid"`
	Status            flex `json:"status"`
	UnmappedStatus    flex `json:"unmappedstatus"`
	Amt               flex `json:"amt"`
	TransactionAmount flex `json:"transaction_amount"`
	ErrorCode         flex `json:"error_code"`
	ErrorMessage      flex `json:"error_Message"`
	Field9            flex `json:"field9"`
	BankRefNum        flex `json:"bank_ref_num"`
	Mode              flex `json:"mode"`
	BankCode          flex `json:"bankcode"`
	Udf1              flex `json:"udf1"`
}

func (d txnDetail) payuID() string {
	if id := d.MihPayID.String(); id != "" {
		return id
	}
	return d.MihPayUpID.String()
}

func (d txnDetail) notFound() bool {
	return strings.EqualFold(d.Status.String(), "Not Found") || strings.EqualFold(d.payuID(), "Not Found")
}

type verifyResponse struct {
	Status             flex            `json:"status"`
	Msg                string          `json:"msg"`
	TransactionDetails json.RawMessage `json:"transaction_details"`
}

// details decodes transaction_details leniently (PayU may send an object keyed by txnid, an
// empty array, or nothing).
func (r verifyResponse) details() map[string]txnDetail {
	raw := bytes.TrimSpace(r.TransactionDetails)
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	out := make(map[string]txnDetail, len(m))
	for k, v := range m {
		var d txnDetail
		if json.Unmarshal(v, &d) == nil {
			out[k] = d
		}
	}
	return out
}

// ---- status mapping tables (data, 05 §5.8) ----

// outcome is a normalized state plus, for failures with a fixed meaning, the failure code.
// Fail == "" means "derive the failure from error_code".
type outcome struct {
	State sdk.AttemptState
	Fail  sdk.FailureCode
}

// unmappedStatusMap is total over the unmappedstatus values on
// https://docs.payu.in/reference/payment-state-explanations [Verified 2026-12].
//
//   - auth: authorized but not yet captured on PayU's side. The adapter does not implement
//     PayU capture, so this is a transient pre-capture state → processing.
//   - autoRefund: PayU refunded a transaction it found successful during reconciliation → the
//     attempt is failed (the money went back to the customer).
var unmappedStatusMap = sdk.StatusMap[outcome]{
	"captured":      {State: sdk.AttemptSucceeded},
	"auth":          {State: sdk.AttemptProcessing},
	"userCancelled": {State: sdk.AttemptFailed, Fail: sdk.FailCancelled},
	"bounced":       {State: sdk.AttemptFailed, Fail: sdk.FailCancelled},
	"dropped":       {State: sdk.AttemptFailed, Fail: sdk.FailProcessingError},
	"failed":        {State: sdk.AttemptFailed},
	"autoRefund":    {State: sdk.AttemptFailed, Fail: sdk.FailProcessingError},
	"initiated":     {State: sdk.AttemptRequiresAction},
	"in progress":   {State: sdk.AttemptProcessing},
	"pending":       {State: sdk.AttemptProcessing},
}

// documentedUnmappedStatuses lists the documented unmappedstatus values (totality test).
var documentedUnmappedStatuses = []string{
	"auth", "captured", "userCancelled", "bounced", "dropped", "failed", "autoRefund",
	"initiated", "in progress", "pending",
}

// mappedStatusMap is the fallback on the mapped `status` (lower-cased) when unmappedstatus is
// absent or undocumented [Verified 2026-12: Success, Failure, Pending].
var mappedStatusMap = sdk.StatusMap[outcome]{
	"success": {State: sdk.AttemptSucceeded},
	"failure": {State: sdk.AttemptFailed},
	"pending": {State: sdk.AttemptProcessing},
}

var documentedMappedStatuses = []string{"success", "failure", "pending"}

// refundStatusMap covers the union of refund status spellings in the PayU docs (lower-cased):
// QUEUED, SUCCESS, FAILURE, IN PROGRESS, REQUESTED, od_hit on the main page and pending,
// success, failed, processing in the OpenAPI schema [Verified 2026-12; docs inconsistent].
var refundStatusMap = sdk.StatusMap[sdk.RefundState]{
	"success":     sdk.RefundSucceeded,
	"failure":     sdk.RefundFailed,
	"failed":      sdk.RefundFailed,
	"queued":      sdk.RefundProcessing,
	"pending":     sdk.RefundProcessing,
	"in progress": sdk.RefundProcessing,
	"requested":   sdk.RefundProcessing,
	"processing":  sdk.RefundProcessing,
	"od_hit":      sdk.RefundProcessing,
}

var documentedRefundStatuses = []string{
	"QUEUED", "SUCCESS", "FAILURE", "IN PROGRESS", "REQUESTED", "od_hit",
	"pending", "success", "failed", "processing",
}

// ---- error mapping (REQ-ERR-001) ----

// noErrorCode is PayU's "no error" error_code.
const noErrorCode = "E000"

// errorMap maps PayU error_code values to normalized failure codes. Only codes whose meaning
// was confirmed in PayU's error-code documentation are listed [Verified 2026-12]; everything
// else maps to unknown (REQ-ERR-002). PayU documents that failure reasons depend on the bank.
var errorMap = sdk.ErrorMap{
	"E308": sdk.FailProcessingError,      // Transaction Failed at bank end
	"E500": sdk.FailAuthenticationFailed, // Bank failed to authenticate the customer
	"E706": sdk.FailInsufficientFunds,    // INSUFFICIENT_FUNDS (issuer response 51)
	"E756": sdk.FailCardDeclined,         // tokenization failed / card BIN not supported
}

// documentedErrorCodes lists the error codes whose meaning was confirmed (totality test).
var documentedErrorCodes = []string{"E308", "E500", "E706", "E756"}

// unmappedToMapped is the documented mapped status of each unmappedstatus [Verified 2026-12].
// PayU's reverse hash covers `status` but not `unmappedstatus`, so the finer-grained
// unmappedstatus is used only when it agrees with the (authenticated) mapped status.
var unmappedToMapped = map[string]string{
	"captured": "success", "auth": "success",
	"userCancelled": "failure", "bounced": "failure", "dropped": "failure", "failed": "failure", "autoRefund": "failure",
	"initiated": "pending", "in progress": "pending", "pending": "pending",
}

// lookupUnmapped matches unmappedstatus exactly, then case-insensitively, returning the
// canonical key.
func lookupUnmapped(raw string) (string, outcome, bool) {
	if o, ok := unmappedStatusMap.Lookup(raw); ok {
		return raw, o, true
	}
	for k, o := range unmappedStatusMap {
		if strings.EqualFold(k, raw) {
			return k, o, true
		}
	}
	return "", outcome{}, false
}

func resolveOutcome(d txnDetail) outcome {
	status := d.Status.String()
	if k, o, ok := lookupUnmapped(d.UnmappedStatus.String()); ok {
		if status == "" || strings.EqualFold(unmappedToMapped[k], status) {
			return o
		}
	}
	if o, ok := mappedStatusMap.Lookup(strings.ToLower(status)); ok {
		return o
	}
	return outcome{State: sdk.AttemptUnknown}
}

func failureMessage(d txnDetail) string {
	if m := d.ErrorMessage.String(); m != "" && !strings.EqualFold(m, "NO ERROR") {
		return safeMessage(m)
	}
	return safeMessage(d.Field9.String())
}

// mapFailure maps a failed transaction to a normalized failure.
func mapFailure(d txnDetail, o outcome) *sdk.Failure {
	code := d.ErrorCode.String()
	if code == noErrorCode {
		code = ""
	}
	msg := failureMessage(d)
	if o.Fail != "" {
		pc := code
		if pc == "" {
			pc = d.UnmappedStatus.String()
		}
		return sdk.NewFailure(o.Fail, pc, msg)
	}
	f, _ := errorMap.Map(code, msg)
	return f
}

// modeDetails maps PayU `mode` values [Unverified: UPI, CC, DC, NB, CASH, EMI].
func modeDetails(d txnDetail) sdk.MethodDetails {
	var md sdk.MethodDetails
	switch strings.ToUpper(d.Mode.String()) {
	case "CC":
		md.CardType = "credit"
	case "DC":
		md.CardType = "debit"
	case "NB":
		md.PayerBank = d.BankCode.String()
	case "CASH":
		md.Wallet = d.BankCode.String()
	}
	return md
}

func amountOf(d txnDetail) (int64, error) {
	s := d.Amt.String()
	if s == "" {
		s = d.TransactionAmount.String()
	}
	if s == "" {
		return 0, fmt.Errorf("amount missing")
	}
	return sdk.ParseDecimal(s, "INR")
}

// detailObservation maps one transaction to an observation.
func detailObservation(d txnDetail, src sdk.ObservationSource, now time.Time) (sdk.PaymentObservation, error) {
	o := resolveOutcome(d)
	obs := sdk.PaymentObservation{
		State:             o.State,
		ProviderPaymentID: d.payuID(),
		ProviderStatusRaw: strings.Trim(d.Status.String()+"/"+d.UnmappedStatus.String(), "/"),
		Source:            src,
		ObservedAt:        now,
		RRN:               d.BankRefNum.String(),
		MethodDetails:     modeDetails(d),
	}
	if strings.EqualFold(d.Mode.String(), "UPI") {
		obs.UTR = obs.RRN
	}
	switch o.State {
	case sdk.AttemptSucceeded:
		amt, err := amountOf(d)
		if err != nil {
			return sdk.PaymentObservation{}, fmt.Errorf("payu: succeeded transaction amount: %w", err)
		}
		obs.AmountAuthorized, obs.AmountCaptured = amt, amt
	case sdk.AttemptFailed:
		obs.Failure = mapFailure(d, o)
	}
	return obs, nil
}

// refundDetail is one check_action_status entry [Verified 2026-12 sample].
type refundDetail struct {
	MihPayID   flex `json:"mihpayid"`
	RequestID  flex `json:"request_id"`
	Amt        flex `json:"amt"`
	Action     flex `json:"action"`
	Token      flex `json:"token"`
	Status     flex `json:"status"`
	BankArn    flex `json:"bank_arn"`
	UTRNo      flex `json:"UTR_no"`
	RefundMode flex `json:"refund_mode"`
}

// refundDetails collects entries from check_action_status transaction_details, which nests
// {outer key: {request_id: {...}}}; a flat {request_id: {...}} is also accepted.
func refundDetails(raw json.RawMessage) []refundDetail {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var outer map[string]json.RawMessage
	if json.Unmarshal(raw, &outer) != nil {
		return nil
	}
	var out []refundDetail
	for _, v := range outer {
		var inner map[string]json.RawMessage
		if json.Unmarshal(v, &inner) != nil {
			continue
		}
		if _, flat := inner["request_id"]; flat {
			var d refundDetail
			if json.Unmarshal(v, &d) == nil {
				out = append(out, d)
			}
			continue
		}
		for _, iv := range inner {
			var d refundDetail
			if len(bytes.TrimSpace(iv)) > 0 && bytes.TrimSpace(iv)[0] == '{' && json.Unmarshal(iv, &d) == nil {
				out = append(out, d)
			}
		}
	}
	return out
}

func refundObservation(d refundDetail, src sdk.ObservationSource, now time.Time) sdk.RefundObservation {
	st, ok := refundStatusMap.Lookup(strings.ToLower(d.Status.String()))
	if !ok {
		st = sdk.RefundUnknown
	}
	obs := sdk.RefundObservation{
		State:             st,
		ProviderRefundID:  d.RequestID.String(),
		ProviderStatusRaw: d.Status.String(),
		ARN:               d.BankArn.String(),
		UTR:               d.UTRNo.String(),
		ObservedAt:        now,
		Source:            src,
	}
	if amt, err := sdk.ParseDecimal(d.Amt.String(), "INR"); err == nil {
		obs.Amount = sdk.Money{Amount: amt, Currency: "INR"}
	}
	if st == sdk.RefundFailed {
		obs.Failure = sdk.NewFailure(sdk.FailProcessingError, "refund_failed", "refund failed at provider")
	}
	return obs
}
