package cashfree

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func disputeJSON(status, resolved string) map[string]any {
	d := map[string]any{"dispute_id": 433475258, "dispute_type": "CHARGEBACK", "reason_code": "1402", "dispute_amount": 4500.5,
		"dispute_amount_currency": "INR", "respond_by": "2023-01-19T00:00:00", "dispute_status": status,
		"order_details": map[string]any{"order_id": attemptRef, "order_currency": "INR", "cf_payment_id": 885473311}}
	if resolved != "" {
		d["resolved_at"] = resolved
	}
	return d
}

func evidence() sdk.EvidenceRequest {
	return sdk.EvidenceRequest{Ref: sdk.DisputeRef{ProviderDisputeID: "433475258"}, Text: map[string]string{"explanation": "Delivered."},
		Files: []sdk.EvidenceFile{{Name: "a.pdf", ContentType: "application/pdf", Data: []byte("%PDF-a"), Type: sdk.EvidenceShipping},
			{Name: "b.pdf", ContentType: "application/pdf", Data: []byte("%PDF-b"), Type: sdk.EvidenceService}}}
}

func TestSubmitEvidence(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/disputes/433475258/documents", testkit.JSON(200, []any{disputeJSON("CHARGEBACK_DOCS_RECEIVED", "")}))
	for range 2 { // sent again after an unconfirmed answer
		obs, err := New().SubmitEvidence(context.Background(), newConn(ps, nil), evidence())
		if err != nil || obs.Status != sdk.DisputeUnderReview || obs.ProviderDisputeID != "433475258" || obs.Payment.ProviderReference != attemptRef ||
			obs.Amount != (sdk.Money{Amount: 450050, Currency: "INR"}) || !obs.EvidenceDueBy.Equal(time.Date(2023, 1, 18, 18, 30, 0, 0, time.UTC)) {
			t.Fatalf("%+v %v", obs, err)
		}
	}
	c := ps.Calls()
	key := func(i int) string { return c[i].Header.Get("x-idempotency-key") }
	if len(c) != 4 || !bytes.Contains(c[0].Body, []byte("Shipping Proof")) || !bytes.Contains(c[0].Body, []byte("Delivered.")) ||
		!bytes.Contains(c[1].Body, []byte("Delivery/Service Proof")) || c[0].Header.Get("x-api-version") != reconAPIVersion ||
		key(0) == "" || key(0) == key(1) || key(0) != key(2) || key(1) != key(3) {
		t.Fatalf("calls %+v", c)
	}
}

// A refused first document submitted nothing; after it, Cashfree may be reviewing the dispute.
func TestSubmitEvidenceFailures(t *testing.T) {
	for good, definitive := range map[int]bool{0: true, 1: false} {
		ps := testkit.NewProviderServer(t)
		n := 0
		ps.Handle("POST", "/pg/disputes", func(testkit.Call) (int, http.Header, []byte) {
			if n++; n > good {
				return 400, nil, []byte(`{"message":"bad","code":"x","type":"invalid_request_error"}`)
			}
			return 200, nil, []byte(`{"dispute_id":"433475258","dispute_status":"CHARGEBACK_DOCS_RECEIVED"}`)
		})
		_, err := New().SubmitEvidence(context.Background(), newConn(ps, nil), evidence())
		if ae := sdk.AsAdapterError(err); err == nil || ae.NotProcessed != definitive {
			t.Fatalf("after %d documents: %+v", good, ae)
		}
	}
	ps := testkit.NewProviderServer(t)
	req := evidence()
	req.Files[1].Type = sdk.EvidenceOther
	if _, err := New().SubmitEvidence(context.Background(), newConn(ps, nil), req); err == nil || len(ps.Calls()) != 0 {
		t.Fatalf("file without a type was sent: %v", err)
	}
}

func TestAcceptAndGetDispute(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("PUT", "/pg/disputes/433475258/accept", testkit.JSON(200, disputeJSON("CHARGEBACK_MERCHANT_ACCEPTED", "2023-01-18T10:00:00")))
	ps.Handle("GET", "/pg/disputes/433475258", testkit.JSON(200, disputeJSON("CHARGEBACK_MERCHANT_WON", "")))
	a, conn, ctx, ref := New(), newConn(ps, nil), context.Background(), sdk.DisputeRef{ProviderDisputeID: "433475258"}
	if obs, err := a.AcceptDispute(ctx, conn, ref); err != nil || obs.Status != sdk.DisputeAccepted {
		t.Fatalf("%+v %v", obs, err)
	}
	// Won but not resolved: the bank may still take it to the next stage.
	if obs, err := a.GetDispute(ctx, conn, ref); err != nil || obs.Status != sdk.DisputeUnderReview {
		t.Fatalf("%+v %v", obs, err)
	}
}
