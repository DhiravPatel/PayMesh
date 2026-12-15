package paymesh

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

const qrJSON = `{"id":"qrc_1","object":"qr_code","status":"active","usage":"multiple_use","amount":null,"currency":"INR","name":"Counter 1","reference":"COUNTER-1","connection_id":"conn_1","provider":"sandbox","upi_uri":"upi://pay?pa=x","expires_at":null,"payments_count":2,"amount_received":50000,"metadata":{},"livemode":false,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}`

const qrClosedJSON = `{"id":"qrc_2","object":"qr_code","status":"closed","usage":"single_use","amount":25000,"currency":"INR","name":"Invoice 7","description":"Invoice 7","reference":"INV-7","customer_id":"cus_1","connection_id":"conn_1","provider":"razorpay","image_url":"https://rzp.example/qr.png","upi_uri":"upi://pay?pa=y","svg":"<svg/>","expires_at":"2026-12-15T00:00:00.000Z","close_reason":"paid","closed_at":"2026-12-14T00:05:00.000Z","payments_count":1,"amount_received":25000,"metadata":{"till":"1"},"livemode":true,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:05:00.000Z"}`

func TestQRCodes(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: qrClosedJSON},
		fakeResponse{status: 201, body: qrJSON},
		fakeResponse{status: 200, body: qrClosedJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + qrJSON + `],"has_more":true,"next_cursor":"qrc_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + qrJSON + `],"has_more":false,"next_cursor":"qrc_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: qrClosedJSON},
		fakeResponse{status: 200, body: qrJSON},
		fakeResponse{status: 200, body: qrJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	exp := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	q, err := c.QRCodes.Create(ctx, &QRCodeCreateParams{
		Usage: QRCodeSingleUse, Amount: 25000, Currency: "INR", Name: "Invoice 7", Description: "Invoice 7", Reference: "INV-7",
		CustomerID: "cus_1", ConnectionID: "conn_1", ExpiresAt: &exp, Metadata: map[string]string{"till": "1"},
	}, WithIdempotencyKey("qr-1"))
	if err != nil || q.ID != "qrc_2" || q.Object != "qr_code" || q.Status != QRCodeClosed || q.Usage != QRCodeSingleUse ||
		q.Amount == nil || *q.Amount != 25000 || q.Currency != "INR" || q.Name != "Invoice 7" || q.Description != "Invoice 7" ||
		q.Reference != "INV-7" || q.CustomerID != "cus_1" || q.ConnectionID != "conn_1" || q.Provider != "razorpay" ||
		q.ImageURL != "https://rzp.example/qr.png" || q.UPIURI != "upi://pay?pa=y" || q.SVG != "<svg/>" ||
		q.ExpiresAt == nil || !q.ExpiresAt.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)) || q.CloseReason != QRCodeClosePaid ||
		q.ClosedAt == nil || q.FailureMessage != "" || q.PaymentsCount != 1 || q.AmountReceived != 25000 || q.Metadata["till"] != "1" ||
		!q.Livemode || q.CreatedAt.IsZero() || q.UpdatedAt.IsZero() {
		t.Fatalf("%+v %v", q, err)
	}
	q, err = c.QRCodes.Create(ctx, &QRCodeCreateParams{Currency: "INR", Params: Params{Extra: map[string]any{"new_field": "x"}}})
	if err != nil || q.Amount != nil || q.ExpiresAt != nil || q.Status != QRCodeActive || q.Usage != QRCodeMultipleUse || q.SVG != "" {
		t.Fatalf("%+v %v", q, err)
	}
	if q, err := c.QRCodes.Retrieve(ctx, "qrc_2"); err != nil || q.SVG != "<svg/>" {
		t.Fatalf("%+v %v", q, err)
	}
	all, err := c.QRCodes.Iter(ctx, &QRCodeListParams{ListParams: ListParams{Limit: 1}, Status: QRCodeActive, Usage: QRCodeMultipleUse, Reference: "COUNTER-1"}).All()
	if err != nil || len(all) != 2 || all[0].Amount != nil || all[0].PaymentsCount != 2 || all[0].AmountReceived != 50000 {
		t.Fatalf("%+v %v", all, err)
	}
	if l, err := c.QRCodes.List(ctx, nil); err != nil || len(l.Data) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	if q, err := c.QRCodes.Close(ctx, "qrc_2"); err != nil || q.CloseReason != QRCodeClosePaid {
		t.Fatalf("%+v %v", q, err)
	}
	if _, err := c.QRCodes.TestPayment(ctx, "qrc_1", &QRCodeTestPaymentParams{Amount: 25000}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.QRCodes.TestPayment(ctx, "qrc_1", nil); err != nil {
		t.Fatal(err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/qr_codes", "", `{"usage":"single_use","amount":25000,"currency":"INR","name":"Invoice 7","description":"Invoice 7","reference":"INV-7","customer_id":"cus_1","connection_id":"conn_1","expires_at":"2027-01-31T00:00:00Z","metadata":{"till":"1"}}`},
		{"POST", "/v1/qr_codes", "", `{"currency":"INR","new_field":"x"}`},
		{"GET", "/v1/qr_codes/qrc_2", "", ""},
		{"GET", "/v1/qr_codes", "limit=1&reference=COUNTER-1&status=active&usage=multiple_use", ""},
		{"GET", "/v1/qr_codes", "limit=1&reference=COUNTER-1&starting_after=qrc_1&status=active&usage=multiple_use", ""},
		{"GET", "/v1/qr_codes", "", ""},
		{"POST", "/v1/qr_codes/qrc_2/close", "", `{}`},
		{"POST", "/v1/qr_codes/qrc_1/test_payment", "", `{"amount":25000}`},
		{"POST", "/v1/qr_codes/qrc_1/test_payment", "", `{}`},
	})
	if key := f.reqs()[0].Header.Get("Idempotency-Key"); key != "qr-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}

	for _, typ := range []string{"qr_code.created", "qr_code.closed"} {
		var ev Event
		if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"`+typ+`","data":{"object":`+qrClosedJSON+`}}`), &ev); err != nil {
			t.Fatal(err)
		}
		if q, err := ev.Data.QRCode(); err != nil || ev.Type != typ || q.ID != "qrc_2" || q.CloseReason != QRCodeClosePaid {
			t.Fatalf("%s: %+v %v", typ, q, err)
		}
	}
}

func TestPaymentsOfAQRCode(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"pay_1","object":"payment","order_id":"COUNTER-1/pay_x","amount":100,"currency":"INR","status":"succeeded","qr_code_id":"qrc_1","created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	l, err := c.Payments.List(context.Background(), &PaymentListParams{QRCodeID: "qrc_1"})
	if err != nil || len(l.Data) != 1 || l.Data[0].QRCodeID != "qrc_1" {
		t.Fatalf("%+v %v", l, err)
	}
	checkRequests(t, f, []wantRequest{{"GET", "/v1/payments", "qr_code_id=qrc_1", ""}})
}
