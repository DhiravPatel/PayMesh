package stripe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Disputes [Verified 2026-12-08: https://docs.stripe.com/api/disputes/update, /close, /list,
// https://docs.stripe.com/api/files/create and https://docs.stripe.com/disputes/responding].
// Files go to another host and are used by one request only. The response, sent with submit=true,
// is final.
const filesURL = "https://files.stripe.com/v1/files"

// evidenceFields maps file types to evidence fields, each of which holds one file.
var evidenceFields = map[string]string{
	sdk.EvidenceReceipt: "receipt", sdk.EvidenceShipping: "shipping_documentation", sdk.EvidenceService: "service_documentation",
	sdk.EvidenceCommunication: "customer_communication", sdk.EvidenceRefundPolicy: "refund_policy",
	sdk.EvidenceDuplicate: "duplicate_charge_documentation", sdk.EvidenceOther: "uncategorized_file",
}

var evidenceFileTypes = []string{sdk.EvidenceReceipt, sdk.EvidenceShipping, sdk.EvidenceService, sdk.EvidenceCommunication,
	sdk.EvidenceRefundPolicy, sdk.EvidenceDuplicate, sdk.EvidenceOther}

// evidenceTexts are text fields that keep their name. Everything else goes into
// uncategorized_text.
var evidenceTexts = []string{"access_activity_log", "billing_address", "cancellation_policy_disclosure", "cancellation_rebuttal",
	"customer_email_address", "customer_name", "customer_purchase_ip", "duplicate_charge_explanation", "duplicate_charge_id",
	"product_description", "refund_policy_disclosure", "refund_refusal_explanation", "service_date", "shipping_address",
	"shipping_carrier", "shipping_date", "shipping_tracking_number"}

func (d dispute) observation(status sdk.DisputeStatus, at time.Time) sdk.DisputeObservation {
	do := sdk.DisputeObservation{ProviderDisputeID: d.ID, Reason: d.Reason, Status: status, ObservedAt: at,
		NetworkReasonCode: d.NetworkReasonCode, Payment: sdk.PaymentRef{ProviderPaymentID: rawID(d.PaymentIntent)}}
	if do.NetworkReasonCode == "" && d.PaymentMethodDetails != nil && d.PaymentMethodDetails.Card != nil {
		do.NetworkReasonCode = d.PaymentMethodDetails.Card.NetworkReasonCode
	}
	if m, err := fromStripeAmount(d.Amount, d.Currency); err == nil {
		do.Amount = m
	}
	if d.EvidenceDetails != nil && d.EvidenceDetails.DueBy > 0 {
		do.EvidenceDueBy = time.Unix(d.EvidenceDetails.DueBy, 0).UTC()
	}
	return do
}

// disputeCall returns the dispute Stripe answers with, and its raw status.
func (a *Adapter) disputeCall(ctx context.Context, conn sdk.Connection, method, path string, form url.Values) (sdk.DisputeObservation, string, error) {
	status, b, err := a.call(ctx, conn, method, path, form, "")
	if err != nil {
		return sdk.DisputeObservation{}, "", err
	}
	var d dispute
	if err := json.Unmarshal(b, &d); err != nil || d.ID == "" {
		return sdk.DisputeObservation{}, "", sdk.ProtocolError(status, errors.New("stripe: unreadable dispute"))
	}
	st, _ := disputeStatuses.Lookup(d.Status) // an unknown status changes nothing
	return d.observation(st, conn.Now()), d.Status, nil
}

func disputePath(ref sdk.DisputeRef) string { return "/v1/disputes/" + pathID(ref.ProviderDisputeID) }

// GetDispute implements sdk.DisputeProvider.
func (a *Adapter) GetDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	obs, _, err := a.disputeCall(ctx, conn, http.MethodGet, disputePath(ref), nil)
	return obs, err
}

// SubmitEvidence implements sdk.DisputeProvider.
func (a *Adapter) SubmitEvidence(ctx context.Context, conn sdk.Connection, req sdk.EvidenceRequest) (sdk.DisputeObservation, error) {
	_, raw, err := a.disputeCall(ctx, conn, http.MethodGet, disputePath(req.Ref), nil)
	if err != nil {
		return sdk.DisputeObservation{}, sdk.NotSubmitted(err)
	}
	if strings.HasPrefix(raw, "appeal_") {
		return sdk.DisputeObservation{}, unsupported("an appeal needs other evidence: answer it in the Stripe Dashboard")
	}
	form := url.Values{"submit": {"true"}}
	for k, v := range req.Text {
		if slices.Contains(evidenceTexts, k) && strings.TrimSpace(v) != "" {
			form.Set("evidence["+k+"]", v)
		}
	}
	if t := sdk.EvidenceText(req.Text, evidenceTexts...); t != "" {
		form.Set("evidence[uncategorized_text]", t)
	}
	for _, f := range req.Files {
		field := evidenceFields[f.Type]
		if field == "" || form.Has("evidence["+field+"]") {
			return sdk.DisputeObservation{}, badRequest("no place for a file of type %q", f.Type)
		}
		id, err := a.uploadEvidence(ctx, conn, f)
		if err != nil {
			return sdk.DisputeObservation{}, sdk.NotSubmitted(err)
		}
		form.Set("evidence["+field+"]", id)
	}
	obs, _, err := a.disputeCall(ctx, conn, http.MethodPost, disputePath(req.Ref), form)
	return obs, err
}

func (a *Adapter) uploadEvidence(ctx context.Context, conn sdk.Connection, f sdk.EvidenceFile) (string, error) {
	key, err := secretKey(ctx, conn)
	if err != nil {
		return "", err
	}
	body, ct, err := sdk.EvidenceForm(map[string]string{"purpose": "dispute_evidence"}, f)
	if err != nil {
		return "", badRequest("encode evidence file: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, filesURL, bytes.NewReader(body))
	if err != nil {
		return "", badRequest("build upload: %v", err)
	}
	req.Header.Set("Content-Type", ct)
	status, b, err := a.send(ctx, conn, req, "/v1/files", key, "")
	if err != nil {
		return "", err
	}
	var file struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &file) != nil || file.ID == "" {
		return "", sdk.ProtocolError(status, fmt.Errorf("stripe: unreadable file"))
	}
	return file.ID, nil
}

// AcceptDispute implements sdk.DisputeAccepter. Stripe reports an accepted dispute as lost.
func (a *Adapter) AcceptDispute(ctx context.Context, conn sdk.Connection, ref sdk.DisputeRef) (sdk.DisputeObservation, error) {
	obs, _, err := a.disputeCall(ctx, conn, http.MethodPost, disputePath(ref)+"/close", nil)
	return obs, err
}

// ListDisputes implements sdk.DisputeLister.
func (a *Adapter) ListDisputes(ctx context.Context, conn sdk.Connection, q sdk.DisputeQuery) (sdk.DisputePage, error) {
	form := url.Values{"limit": {"100"}, "created[gte]": {strconv.FormatInt(q.From.Unix(), 10)}}
	if q.Cursor != "" {
		form.Set("starting_after", q.Cursor)
	}
	status, b, err := a.call(ctx, conn, http.MethodGet, "/v1/disputes", form, "")
	if err != nil {
		return sdk.DisputePage{}, err
	}
	var list struct {
		HasMore bool      `json:"has_more"`
		Data    []dispute `json:"data"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return sdk.DisputePage{}, sdk.ProtocolError(status, errors.New("stripe: unreadable dispute list"))
	}
	var page sdk.DisputePage
	for _, d := range list.Data {
		if st, ok := disputeStatuses.Lookup(d.Status); ok && d.ID != "" {
			page.Disputes = append(page.Disputes, d.observation(st, conn.Now()))
		}
	}
	if list.HasMore && len(list.Data) > 0 {
		page.NextCursor = list.Data[len(list.Data)-1].ID
	}
	return page, nil
}
