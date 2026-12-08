package razorpay

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Disputes [Verified 2026-12-08: https://razorpay.com/docs/api/disputes/contest, /accept,
// /fetch-all and https://razorpay.com/docs/api/documents/create]. A contest needs at least one
// document; the text is a summary of at most 1000 characters.

// evidenceFields maps file types to the evidence lists of a contest request.
var evidenceFields = map[string]string{
	sdk.EvidenceReceipt: "billing_proof", sdk.EvidenceShipping: "shipping_proof", sdk.EvidenceService: "proof_of_service",
	sdk.EvidenceActivityLog: "access_activity_log", sdk.EvidenceCommunication: "customer_communication",
	sdk.EvidenceRefund: "refund_confirmation", sdk.EvidenceRefundPolicy: "refund_cancellation_policy",
	sdk.EvidenceCancellation: "cancellation_proof", sdk.EvidenceTerms: "term_and_conditions", sdk.EvidenceExplanation: "explanation_letter",
}

var evidenceFileTypes = []string{sdk.EvidenceReceipt, sdk.EvidenceShipping, sdk.EvidenceService, sdk.EvidenceActivityLog,
	sdk.EvidenceCommunication, sdk.EvidenceRefund, sdk.EvidenceRefundPolicy, sdk.EvidenceCancellation, sdk.EvidenceTerms,
	sdk.EvidenceExplanation, sdk.EvidenceOther}

func (d dispute) observation(status sdk.DisputeStatus, at time.Time) sdk.DisputeObservation {
	return sdk.DisputeObservation{ProviderDisputeID: d.ID, Payment: sdk.PaymentRef{ProviderPaymentID: d.PaymentID},
		Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}, Reason: d.ReasonCode, NetworkReasonCode: d.ReasonCode, Status: status,
		EvidenceDueBy: unixTime(d.RespondBy), ObservedAt: at}
}

func (a *Adapter) disputeCall(ctx context.Context, conn sdk.Connection, op, method, path string, body any) (sdk.DisputeObservation, error) {
	var d dispute
	if err := a.call(ctx, conn, op, method, path, nil, body, nil, &d); err != nil {
		return sdk.DisputeObservation{}, err
	}
	if d.ID == "" {
		return sdk.DisputeObservation{}, sdk.ProtocolError(http.StatusOK, errors.New("razorpay: answer without a dispute"))
	}
	st, _ := disputeState(d.Status, d.Phase) // an unknown status changes nothing
	return d.observation(st, conn.Now()), nil
}

func disputePath(ref sdk.DisputeRef) string {
	return "/v1/disputes/" + url.PathEscape(ref.ProviderDisputeID)
}

// GetDispute implements sdk.DisputeProvider.
func (a *Adapter) GetDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return a.disputeCall(ctx, conn, "get_dispute", http.MethodGet, disputePath(ref), nil)
}

// SubmitEvidence implements sdk.DisputeProvider. It contests the whole amount.
func (a *Adapter) SubmitEvidence(ctx context.Context, conn sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	if len(req.Files) == 0 {
		return sdk.DisputeObservation{}, badRequest("a dispute is contested with at least one document")
	}
	body := map[string]any{"action": "submit"}
	if t := sdk.EvidenceText(req.Text); t != "" {
		body["summary"] = t
	}
	docs := map[string][]string{}
	for _, f := range req.Files {
		id, err := a.uploadEvidence(ctx, conn, f)
		if err != nil {
			return sdk.DisputeObservation{}, sdk.NotSubmitted(err)
		}
		field := evidenceFields[f.Type]
		docs[field] = append(docs[field], id)
	}
	for field, list := range docs {
		if field == "" {
			body["others"] = []map[string]any{{"type": "other", "document_ids": list}}
			continue
		}
		body[field] = list
	}
	return a.disputeCall(ctx, conn, "submit_evidence", http.MethodPatch, disputePath(req.Ref)+"/contest", body)
}

// uploadPause is how long to wait for Razorpay's lock: it takes one document at a time per
// account and asks to "wait a few seconds and retry".
var uploadPause = 3 * time.Second

func (a *Adapter) uploadEvidence(ctx context.Context, conn sdk.Connection, f sdk.EvidenceFile) (string, error) {
	data, ct, err := sdk.EvidenceForm(map[string]string{"purpose": "dispute_evidence"}, f)
	if err != nil {
		return "", badRequest("encode evidence file: %v", err)
	}
	for try := 1; ; try++ {
		var doc struct {
			ID string `json:"id"`
		}
		err := a.call(ctx, conn, "upload_evidence", http.MethodPost, "/v1/documents", nil, formBody{data, ct}, nil, &doc)
		if err == nil && doc.ID == "" {
			err = sdk.ProtocolError(http.StatusOK, errors.New("razorpay: answer without a document"))
		}
		if err == nil || try == 3 || !strings.Contains(err.Error(), "already in progress") {
			return doc.ID, err
		}
		select {
		case <-time.After(uploadPause):
		case <-ctx.Done():
			return "", err
		}
	}
}

// AcceptDispute implements sdk.DisputeAccepter. Razorpay reports an accepted dispute as lost.
func (a *Adapter) AcceptDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	return a.disputeCall(ctx, conn, "accept_dispute", http.MethodPost, disputePath(ref)+"/accept", nil)
}

// ListDisputes implements sdk.DisputeLister. The cursor is the number of disputes to skip.
func (a *Adapter) ListDisputes(ctx context.Context, conn sdk.Connection, q sdk.DisputeQuery) (sdk.DisputePage, error) {
	skip, _ := strconv.Atoi(q.Cursor)
	var list struct {
		HasMore bool      `json:"has_more"`
		Items   []dispute `json:"items"`
	}
	if err := a.call(ctx, conn, "list_disputes", http.MethodGet, "/v1/disputes", map[string]string{"count": "100", "skip": strconv.Itoa(skip),
		"from": strconv.FormatInt(q.From.Unix(), 10), "to": strconv.FormatInt(conn.Now().Unix(), 10)}, nil, nil, &list); err != nil {
		return sdk.DisputePage{}, err
	}
	var page sdk.DisputePage
	for _, d := range list.Items {
		if st, ok := disputeState(d.Status, d.Phase); ok && d.ID != "" {
			page.Disputes = append(page.Disputes, d.observation(st, conn.Now()))
		}
	}
	if len(list.Items) > 0 && (list.HasMore || len(list.Items) == 100) {
		page.NextCursor = strconv.Itoa(skip + len(list.Items))
	}
	return page, nil
}
