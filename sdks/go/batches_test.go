package paymesh

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestBatches(t *testing.T) {
	batch := `{"id":"bat_1","object":"batch","type":"refunds","name":"December","status":"running","total":3,"pending":1,"created":1,"failed":1,"skipped":0,"wait_until":"2026-12-10T01:00:00.000Z","wait_reason":"e-mail limit","livemode":false,"created_at":"2026-12-10T00:00:00.000Z","completed_at":null}`
	f := newFake(t, fakeResponse{status: 201, body: batch},
		fakeResponse{status: 201, body: batch},
		fakeResponse{status: 200, body: batch},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + batch + `],"has_more":true,"next_cursor":"bat_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"batr_1","object":"batch_row","row_number":1,"status":"created","object_id":"plink_1","url":"https://pay.example/pay/x","amount":100,"currency":"INR","reference":"INV-1"}],"has_more":true,"next_cursor":"batr_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"batr_2","object":"batch_row","row_number":2,"status":"failed","payment_id":"pay_2","error":{"code":"refund_amount_exceeds","param":"amount","message":"too much"}}],"has_more":false,"next_cursor":"batr_2"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: batch})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	b, err := c.Batches.Create(ctx, &BatchCreateParams{Type: BatchPaymentLinks, Name: "December", Rows: []any{
		&PaymentLinkCreateParams{Amount: 100, Currency: "INR", Reference: "INV-1"},
		PaymentLinkCreateParams{Amount: 200, Currency: "INR", Params: Params{Extra: map[string]any{"new_field": "x"}}},
		map[string]any{"amount": 300, "currency": "INR"},
	}}, WithIdempotencyKey("dec-1"))
	if err != nil || b.ID != "bat_1" || b.Status != BatchRunning || b.Total != 3 || b.Pending != 1 || b.Created != 1 || b.Failed != 1 ||
		b.WaitUntil == nil || b.WaitReason == "" || b.CompletedAt != nil {
		t.Fatalf("%+v %v", b, err)
	}
	if _, err := c.Batches.Create(ctx, &BatchCreateParams{Type: BatchRefunds, Rows: []any{
		BatchRefundRow{PaymentID: "pay_1"},
		&BatchRefundRow{OrderID: "order_2", Amount: Int64(500), Reason: "duplicate", Speed: "instant", RefundReference: "R-2", Metadata: map[string]string{"k": "v"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Batches.Retrieve(ctx, "bat_1"); err != nil {
		t.Fatal(err)
	}
	all, err := c.Batches.Iter(ctx, &BatchListParams{Type: BatchRefunds, Status: BatchRunning}).All()
	if err != nil || len(all) != 1 || all[0].Type != BatchRefunds {
		t.Fatalf("%+v %v", all, err)
	}
	rows, err := c.Batches.IterRows(ctx, "bat_1", nil).All()
	if err != nil || len(rows) != 2 || rows[0].RowNumber != 1 || rows[0].Status != BatchRowCreated || rows[0].ObjectID != "plink_1" ||
		rows[0].URL == "" || *rows[0].Amount != 100 || rows[0].Error != nil || rows[1].Status != BatchRowFailed ||
		rows[1].Error.Code != "refund_amount_exceeds" || rows[1].Error.Param != "amount" || rows[1].Amount != nil || rows[1].PaymentID != "pay_2" {
		t.Fatalf("%+v %v", rows, err)
	}
	if _, err := c.Batches.ListRows(ctx, "bat_1", &BatchRowListParams{ListParams: ListParams{Limit: 100}, Status: BatchRowFailed}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Batches.Cancel(ctx, "bat_1"); err != nil {
		t.Fatal(err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/batches", "", `{"type":"payment_links","name":"December","rows":[{"amount":100,"currency":"INR","reference":"INV-1"},{"amount":200,"currency":"INR","new_field":"x"},{"amount":300,"currency":"INR"}]}`},
		{"POST", "/v1/batches", "", `{"type":"refunds","rows":[{"payment_id":"pay_1"},{"order_id":"order_2","amount":500,"reason":"duplicate","speed":"instant","refund_reference":"R-2","metadata":{"k":"v"}}]}`},
		{"GET", "/v1/batches/bat_1", "", ""},
		{"GET", "/v1/batches", "status=running&type=refunds", ""},
		{"GET", "/v1/batches", "starting_after=bat_1&status=running&type=refunds", ""},
		{"GET", "/v1/batches/bat_1/rows", "", ""},
		{"GET", "/v1/batches/bat_1/rows", "starting_after=batr_1", ""},
		{"GET", "/v1/batches/bat_1/rows", "limit=100&status=failed", ""},
		{"POST", "/v1/batches/bat_1/cancel", "", `{}`},
	})
	if key := f.reqs()[0].Header.Get("Idempotency-Key"); key != "dec-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}

	var ev Event
	if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"batch.completed","data":{"object":`+batch+`}}`), &ev); err != nil {
		t.Fatal(err)
	}
	if b, err := ev.Data.Batch(); err != nil || b.ID != "bat_1" || b.Name != "December" {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestBatchRowErrors(t *testing.T) {
	f := newFake(t, fakeResponse{status: 400, body: `{"error":{"type":"invalid_request_error","code":"invalid_request","message":"row 2: amount is required","param":"rows[1].amount","details":{"invalid_rows":1,"rows":[{"row":2,"param":"amount","message":"amount is required"}]}}}`})
	c, _ := testClient(f.URL)
	_, err := c.Batches.Create(context.Background(), &BatchCreateParams{Type: BatchRefunds, Rows: []any{BatchRefundRow{PaymentID: "pay_1"}}})
	var e *Error
	if !errors.As(err, &e) || e.Param != "rows[1].amount" {
		t.Fatalf("%v", err)
	}
	rows, _ := e.Details["rows"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["row"] != float64(2) {
		t.Fatalf("%+v", e.Details)
	}
}
