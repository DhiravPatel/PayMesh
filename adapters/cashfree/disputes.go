package cashfree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Disputes [Verified 2026-12-08: https://www.cashfree.com/docs/api-reference/payments/latest/disputes/
// get-disputes-by-dispute-id, submit-evidence-to-contest-the-dispute-by-dispute-id and
// accept-dispute-by-dispute-id]. They are documented for reconAPIVersion only. Every document is a
// request of its own, with the text as its note. Cashfree has no call that lists all disputes.

// evidenceDocs maps file types to Cashfree's doc_type.
var evidenceDocs = map[string]string{
	sdk.EvidenceReceipt: "Statement of Service", sdk.EvidenceShipping: "Shipping Proof", sdk.EvidenceService: "Delivery/Service Proof",
	sdk.EvidenceActivityLog: "Proof of Service Used", sdk.EvidenceRefund: "Refund Proof",
	sdk.EvidenceCancellation: "Cancellation of Service Proof", sdk.EvidenceTerms: "Terms & Conditions",
	sdk.EvidenceRefundPolicy: "Terms & Conditions", sdk.EvidenceExplanation: "Business model explanation",
	sdk.EvidenceWithdrawal: "Customer Withdrawal Letter",
}

var evidenceFileTypes = []string{sdk.EvidenceReceipt, sdk.EvidenceShipping, sdk.EvidenceService, sdk.EvidenceActivityLog,
	sdk.EvidenceRefund, sdk.EvidenceRefundPolicy, sdk.EvidenceCancellation, sdk.EvidenceTerms, sdk.EvidenceExplanation,
	sdk.EvidenceWithdrawal}

// disputeDue reads respond_by. The documented form has no time zone: it is read as India time,
// which is earlier than UTC, so a reminder can never be late.
func disputeDue(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.FixedZone("IST", 5*3600+1800)); err == nil {
			return t.UTC()
		}
	}
	return parseTime(s)
}

type disputeEntity struct {
	ID         flexID      `json:"dispute_id"`
	ReasonCode flexID      `json:"reason_code"`
	Amount     json.Number `json:"dispute_amount"`
	Currency   string      `json:"dispute_amount_currency"`
	Status     string      `json:"dispute_status"`
	RespondBy  string      `json:"respond_by"`
	ResolvedAt string      `json:"resolved_at"`
	Order      struct {
		OrderID       string `json:"order_id"`
		OrderCurrency string `json:"order_currency"`
		CFPaymentID   flexID `json:"cf_payment_id"`
	} `json:"order_details"`
}

// disputeAnswer is a dispute, or a list with it (the answer to a document).
type disputeAnswer struct{ disputeEntity }

func (d *disputeAnswer) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
		var list []disputeEntity
		if err := json.Unmarshal(b, &list); err != nil {
			return err
		}
		if len(list) > 0 {
			d.disputeEntity = list[0]
		}
		return nil
	}
	return json.Unmarshal(b, &d.disputeEntity)
}

func (a *Adapter) disputeCall(ctx context.Context, conn sdk.Connection, op, method, path string, body any, key string) (sdk.DisputeObservation, error) {
	headers := map[string]string{"x-api-version": reconAPIVersion}
	if key != "" {
		headers["x-idempotency-key"] = key
	}
	var d disputeAnswer
	if err := a.call(ctx, conn, op, method, path, body, headers, &d); err != nil {
		return sdk.DisputeObservation{}, err
	}
	if d.ID == "" {
		return sdk.DisputeObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("cashfree: answer without a dispute"))
	}
	// Webhooks say with their type that a dispute is closed; here resolved_at does.
	event := "DISPUTE_UPDATED"
	if d.ResolvedAt != "" {
		event = "DISPUTE_CLOSED"
	}
	st, _ := disputeState(event, strings.ToUpper(d.Status)) // an unknown status changes nothing
	cur := d.Currency
	if cur == "" {
		cur = d.Order.OrderCurrency
	}
	obs := sdk.DisputeObservation{ProviderDisputeID: string(d.ID), NetworkReasonCode: string(d.ReasonCode), Status: st,
		Payment:       sdk.PaymentRef{ProviderReference: d.Order.OrderID, ProviderPaymentID: string(d.Order.CFPaymentID)},
		EvidenceDueBy: disputeDue(d.RespondBy), ObservedAt: conn.Now()}
	if amt, err := amountOf(d.Amount, cur); err == nil {
		obs.Amount = sdk.Money{Amount: amt, Currency: cur}
	}
	return obs, nil
}

func disputePath(ref sdk.DisputeRef) string {
	return "/disputes/" + url.PathEscape(ref.ProviderDisputeID)
}

// GetDispute implements sdk.DisputeProvider.
func (a *Adapter) GetDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return a.disputeCall(ctx, conn, "get_dispute", http.MethodGet, disputePath(ref), nil, "")
}

// SubmitEvidence implements sdk.DisputeProvider. A document sent again carries the same
// idempotency key. Once one document is in, a later failure is not definitive: Cashfree may
// already be reviewing the dispute.
func (a *Adapter) SubmitEvidence(ctx context.Context, conn sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	if len(req.Files) == 0 {
		return sdk.DisputeObservation{}, badRequest("a dispute is contested with at least one document")
	}
	for _, f := range req.Files {
		if evidenceDocs[f.Type] == "" {
			return sdk.DisputeObservation{}, badRequest("no document type for a file of type %q", f.Type)
		}
	}
	var obs sdk.DisputeObservation
	note := sdk.EvidenceText(req.Text)
	for i, f := range req.Files {
		fields := map[string]string{"doc_type": evidenceDocs[f.Type]}
		if note != "" {
			fields["note"] = note
		}
		data, ct, err := sdk.EvidenceForm(fields, f)
		if err != nil {
			return obs, badRequest("encode evidence file: %v", err)
		}
		sum := sha256.Sum256(f.Data)
		obs, err = a.disputeCall(ctx, conn, "submit_evidence", http.MethodPost, disputePath(req.Ref)+"/documents", formBody{data, ct},
			idempotencyKey("dispute", req.Ref.ProviderDisputeID, f.Type, note, hex.EncodeToString(sum[:])))
		if err != nil {
			if i > 0 {
				ae := *sdk.AsAdapterError(err)
				ae.ReachedProvider, ae.NotProcessed = sdk.ReachMaybe, false
				return obs, &ae
			}
			return obs, err
		}
	}
	return obs, nil
}

// AcceptDispute implements sdk.DisputeAccepter.
func (a *Adapter) AcceptDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return a.disputeCall(ctx, conn, "accept_dispute", http.MethodPut, disputePath(ref)+"/accept", nil,
		idempotencyKey("dispute_accept", ref.ProviderDisputeID))
}
