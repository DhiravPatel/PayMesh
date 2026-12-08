package razorpay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func disputeJSON(status string) map[string]any {
	return map[string]any{"id": "disp_1", "entity": "dispute", "payment_id": "pay_1", "amount": 39000, "currency": "INR",
		"reason_code": "goods_or_services_not_received_or_partially_received", "respond_by": 1590431400, "status": status, "phase": "chargeback"}
}

func evidence() sdk.EvidenceRequest {
	return sdk.EvidenceRequest{Ref: sdk.DisputeRef{ProviderDisputeID: "disp_1"}, Text: map[string]string{"explanation": "Delivered."},
		Files: []sdk.EvidenceFile{{Name: "a.pdf", ContentType: "application/pdf", Data: []byte("%PDF"), Type: sdk.EvidenceShipping},
			{Name: "b.pdf", ContentType: "application/pdf", Data: []byte("%PDF"), Type: sdk.EvidenceShipping},
			{Name: "c.pdf", ContentType: "application/pdf", Data: []byte("%PDF"), Type: sdk.EvidenceOther}}}
}

const uploadLocked = `{"error":{"code":"BAD_REQUEST_ERROR","description":"Document upload already in progress. Please wait a few seconds and retry."}}`

func TestSubmitEvidence(t *testing.T) {
	uploadPause = time.Millisecond
	ps := testkit.NewProviderServer(t)
	calls := 0
	ps.Handle("POST", "/v1/documents", func(c testkit.Call) (int, http.Header, []byte) {
		calls++
		if calls == 1 {
			return 400, nil, []byte(uploadLocked)
		}
		if !bytes.Contains(c.Body, []byte("dispute_evidence")) {
			t.Errorf("upload: %s", c.Body)
		}
		return 200, nil, fmt.Appendf(nil, `{"id":"doc_%d"}`, calls)
	})
	ps.Handle("PATCH", "/v1/disputes/disp_1/contest", testkit.JSON(200, disputeJSON("under_review")))
	obs, err := New().SubmitEvidence(context.Background(), newConn(ps, nil), evidence())
	if err != nil || obs.Status != sdk.DisputeUnderReview || obs.Payment.ProviderPaymentID != "pay_1" {
		t.Fatalf("%+v %v", obs, err)
	}
	all := ps.Calls()
	var body map[string]any
	_ = json.Unmarshal(all[len(all)-1].Body, &body)
	if fmt.Sprint(body) != "map[action:submit others:[map[document_ids:[doc_4] type:other]] shipping_proof:[doc_2 doc_3] summary:Delivered.]" {
		t.Fatalf("contest %v", body)
	}
}

func TestSubmitEvidenceNotSubmitted(t *testing.T) {
	uploadPause = time.Millisecond
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/documents", testkit.Raw(400, "application/json", []byte(uploadLocked)))
	_, err := New().SubmitEvidence(context.Background(), newConn(ps, nil), evidence())
	if ae := sdk.AsAdapterError(err); err == nil || !ae.NotProcessed || ps.CallCount("POST", "/v1/documents") != 3 || ps.CallCount("PATCH", "/") != 0 {
		t.Fatalf("%+v", ae)
	}
	if _, err := New().SubmitEvidence(context.Background(), newConn(ps, nil), sdk.EvidenceRequest{}); sdk.AsAdapterError(err).ReachedProvider != sdk.ReachNo {
		t.Fatalf("no document: %v", err)
	}
}

func TestAcceptGetAndListDisputes(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/disputes/disp_1/accept", testkit.JSON(200, disputeJSON("lost")))
	ps.Handle("GET", "/v1/disputes/disp_1", testkit.JSON(200, disputeJSON("open")))
	ps.Handle("GET", "/v1/disputes", testkit.JSON(200, map[string]any{"entity": "collection", "count": "1", "has_more": true, "items": []any{disputeJSON("won")}}))
	a, conn, ctx, ref := New(), newConn(ps, nil), context.Background(), sdk.DisputeRef{ProviderDisputeID: "disp_1"}
	if obs, err := a.AcceptDispute(ctx, conn, ref); err != nil || obs.Status != sdk.DisputeLost {
		t.Fatalf("%+v %v", obs, err)
	}
	if obs, err := a.GetDispute(ctx, conn, ref); err != nil || obs.Status != sdk.DisputeNeedsResponse || obs.EvidenceDueBy.Unix() != 1590431400 {
		t.Fatalf("%+v %v", obs, err)
	}
	page, err := a.ListDisputes(ctx, conn, sdk.DisputeQuery{From: time.Unix(1580000000, 0), Cursor: "100"})
	if err != nil || len(page.Disputes) != 1 || page.Disputes[0].Status != sdk.DisputeWon || page.NextCursor != "101" {
		t.Fatalf("%+v %v", page, err)
	}
	if q := ps.Calls()[2].Query; q.Get("from") != "1580000000" || q.Get("skip") != "100" || q.Get("count") != "100" || q.Get("to") == "" {
		t.Fatalf("%v", q)
	}
}
