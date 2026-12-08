package stripe

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func disputeJSON(status string) map[string]any {
	return map[string]any{"id": "dp_1", "object": "dispute", "amount": 1000, "currency": "usd", "reason": "fraudulent", "status": status,
		"payment_intent": "pi_3Abc", "evidence_details": map[string]any{"due_by": 1800000000}}
}

func evidence() sdk.EvidenceRequest {
	return sdk.EvidenceRequest{Ref: sdk.DisputeRef{ProviderDisputeID: "dp_1"},
		Text: map[string]string{"explanation": "Delivered.", "customer_name": "Asha", "order_number": "42"},
		Files: []sdk.EvidenceFile{{Name: "r.pdf", ContentType: "application/pdf", Data: []byte("%PDF-r"), Type: sdk.EvidenceReceipt},
			{Name: "s.png", ContentType: "image/png", Data: []byte("png-s"), Type: sdk.EvidenceShipping}}}
}

func TestSubmitEvidence(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	uploads := 0
	ps.Handle("GET", "/v1/disputes/dp_1", testkit.JSON(200, disputeJSON("needs_response")))
	ps.Handle("POST", "/v1/files", func(c testkit.Call) (int, http.Header, []byte) {
		uploads++
		if !bytes.Contains(c.Body, []byte("dispute_evidence")) || c.Header.Get("Authorization") == "" {
			t.Errorf("upload: %s", c.Body)
		}
		return 200, nil, fmt.Appendf(nil, `{"id":"file_%d"}`, uploads)
	})
	ps.Handle("POST", "/v1/disputes/dp_1", testkit.JSON(200, disputeJSON("under_review")))
	obs, err := New().SubmitEvidence(context.Background(), newConn(ps), evidence())
	if err != nil || obs.Status != sdk.DisputeUnderReview || obs.Payment.ProviderPaymentID != "pi_3Abc" || obs.EvidenceDueBy.Unix() != 1800000000 {
		t.Fatalf("%+v %v", obs, err)
	}
	calls := ps.Calls()
	form, _ := url.ParseQuery(string(calls[len(calls)-1].Body))
	want := url.Values{"submit": {"true"}, "evidence[customer_name]": {"Asha"}, "evidence[uncategorized_text]": {"Delivered.\nOrder number: 42"},
		"evidence[receipt]": {"file_1"}, "evidence[shipping_documentation]": {"file_2"}}
	if form.Encode() != want.Encode() {
		t.Fatalf("form %v", form)
	}
}

// Nothing is submitted before the last request, so every earlier failure is definitive.
func TestSubmitEvidenceNotSubmitted(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/disputes/dp_1", testkit.JSON(200, disputeJSON("needs_response")))
	ps.Handle("POST", "/v1/files", testkit.JSON(500, map[string]any{}))
	_, err := New().SubmitEvidence(context.Background(), newConn(ps), evidence())
	if ae := adapterErr(t, err); !ae.NotProcessed || ps.CallCount("POST", "/v1/disputes") != 0 {
		t.Fatalf("%+v", ae)
	}

	ps = testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/disputes/dp_1", testkit.JSON(200, disputeJSON("appeal_needs_response")))
	_, err = New().SubmitEvidence(context.Background(), newConn(ps), evidence())
	if ae := adapterErr(t, err); ae.Class != sdk.ErrUnsupported || !ae.NotProcessed || len(ps.Calls()) != 1 {
		t.Fatalf("appeal: %+v", ae)
	}

	// The last request itself may have arrived.
	ps = testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/disputes/dp_1", testkit.JSON(200, disputeJSON("needs_response")))
	ps.Handle("POST", "/v1/files", testkit.JSON(200, map[string]any{"id": "file_1"}))
	ps.Handle("POST", "/v1/disputes/dp_1", testkit.JSON(500, map[string]any{}))
	_, err = New().SubmitEvidence(context.Background(), newConn(ps), evidence())
	if ae := adapterErr(t, err); ae.NotProcessed {
		t.Fatalf("%+v", ae)
	}
}

func TestAcceptGetAndListDisputes(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/disputes/dp_1/close", testkit.JSON(200, disputeJSON("lost")))
	ps.Handle("GET", "/v1/disputes/dp_1", testkit.JSON(200, disputeJSON("a_new_status")))
	ps.Handle("GET", "/v1/disputes", testkit.JSON(200, map[string]any{"has_more": true, "data": []any{disputeJSON("won"), disputeJSON("a_new_status")}}))
	a, conn, ctx, ref := New(), newConn(ps), context.Background(), sdk.DisputeRef{ProviderDisputeID: "dp_1"}
	if obs, err := a.AcceptDispute(ctx, conn, ref); err != nil || obs.Status != sdk.DisputeLost {
		t.Fatalf("%+v %v", obs, err)
	}
	if obs, err := a.GetDispute(ctx, conn, ref); err != nil || obs.Status != "" || obs.ProviderDisputeID != "dp_1" {
		t.Fatalf("%+v %v", obs, err)
	}
	from := time.Unix(1700000000, 0)
	page, err := a.ListDisputes(ctx, conn, sdk.DisputeQuery{From: from, Cursor: "dp_0"})
	if err != nil || len(page.Disputes) != 1 || page.Disputes[0].Status != sdk.DisputeWon || page.NextCursor != "dp_1" {
		t.Fatalf("%+v %v", page, err)
	}
	q := ps.Calls()[2].Query
	if q.Get("created[gte]") != "1700000000" || q.Get("starting_after") != "dp_0" || q.Get("limit") != "100" {
		t.Fatalf("%v", q)
	}
}
