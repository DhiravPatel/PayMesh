package razorpay

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures shaped after the documented QR code entity (docs reviewed 2026-12-14); none recorded
// against a Razorpay account.

const qrID = "qrc_01JFAKEPAYMESHQRCODE00000"

func qrJSON(id, status string, extra map[string]any) map[string]any {
	q := map[string]any{"id": id, "entity": "qr_code", "created_at": 1764842400, "name": "Counter 1", "usage": "multiple_use",
		"type": "upi_qr", "image_url": "https://rzp.io/i/AbCd1234", "payment_amount": nil, "status": status, "description": nil,
		"fixed_amount": false, "payments_amount_received": 0, "payments_count_received": 0, "notes": map[string]any{noteQR: qrID},
		"customer_id": nil, "close_by": nil, "closed_at": nil, "close_reason": nil}
	for k, v := range extra {
		q[k] = v
	}
	return q
}

func TestCreateQR(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments/qr_codes", testkit.JSON(200, qrJSON("qr_HMsVL8HOpbMcjU", "active", nil)))
	a, conn := New(), newConn(ps, nil)
	obs, err := a.CreateQR(context.Background(), conn, sdk.CreateQRRequest{QRCodeID: qrID, Usage: sdk.QRMultipleUse, Currency: "INR",
		Name: "Counter 1 at the front of the shop, by the door", Description: "Till"})
	if err != nil || obs.ProviderQRID != "qr_HMsVL8HOpbMcjU" || obs.State != sdk.QRActive || obs.ImageURL == "" || obs.QRCodeID != qrID {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	if body["type"] != "upi_qr" || body["usage"] != "multiple_use" || body["fixed_amount"] != false || body["payment_amount"] != nil ||
		body["close_by"] != nil || len([]rune(body["name"].(string))) != 40 || body["notes"].(map[string]any)[noteQR] != qrID {
		t.Fatalf("multiple use body %v", body)
	}
	// Single use: a fixed amount and close_by.
	exp := t0.Add(90 * time.Minute)
	if _, err := a.CreateQR(context.Background(), conn, sdk.CreateQRRequest{QRCodeID: qrID, Usage: sdk.QRSingleUse, Currency: "INR",
		Amount: &sdk.Money{Amount: 9900, Currency: "INR"}, ExpiresAt: exp}); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(ps.Calls()[1].Body, &body)
	if body["usage"] != "single_use" || body["fixed_amount"] != true || body["payment_amount"] != float64(9900) || body["close_by"] != float64(exp.Unix()) {
		t.Fatalf("single use body %v", body)
	}
	for _, req := range []sdk.CreateQRRequest{{QRCodeID: qrID, Usage: sdk.QRSingleUse, Currency: "INR"},
		{QRCodeID: qrID, Usage: sdk.QRMultipleUse, Currency: "USD"}} {
		if _, err := a.CreateQR(context.Background(), conn, req); sdk.AsAdapterError(err).Class != sdk.ErrBadRequest {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	if n := len(ps.Calls()); n != 2 {
		t.Fatalf("%d calls: invalid requests reached razorpay", n)
	}
	// The feature not enabled: a definitive refusal.
	off := testkit.NewProviderServer(t)
	off.Handle("POST", "/v1/payments/qr_codes", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR",
		"description": "QR code is not enabled for this merchant"}}))
	_, err = a.CreateQR(context.Background(), newConn(off, nil), sdk.CreateQRRequest{QRCodeID: qrID, Usage: sdk.QRMultipleUse, Currency: "INR"})
	if ae := sdk.AsAdapterError(err); ae.Class != sdk.ErrBadRequest || !ae.Definitive() {
		t.Fatalf("refusal %v", err)
	}
	caps, _ := a.Capabilities(context.Background(), conn)
	if err := sdk.CheckInterfaces(a, caps); err != nil || caps.QRCodes == nil || caps.QRCodes.SingleUseMaxLife != 2*time.Hour {
		t.Fatalf("caps %+v %v", caps.QRCodes, err)
	}
}

// After a lost answer the code is found by its notes among the codes made around that time.
func TestFindQRByNotes(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	other := qrJSON("qr_other", "active", map[string]any{"notes": []any{}})
	ps.Handle("GET", "/v1/payments/qr_codes", testkit.JSON(200, list(other, qrJSON("qr_mine", "active", nil))))
	a, conn := New(), newConn(ps, nil)
	obs, err := a.FindQR(context.Background(), conn, sdk.QRRef{QRCodeID: qrID, CreatedAt: t0})
	if err != nil || obs == nil || obs.ProviderQRID != "qr_mine" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	c := ps.Calls()[0]
	if c.Query.Get("from") != strconv.FormatInt(t0.Add(-5*time.Minute).Unix(), 10) || c.Query.Get("to") != strconv.FormatInt(t0.Add(10*time.Minute).Unix(), 10) ||
		c.Query.Get("count") != "100" {
		t.Fatalf("query %v", c.Query)
	}
	if obs, err := a.FindQR(context.Background(), conn, sdk.QRRef{QRCodeID: "qrc_unknown", CreatedAt: t0}); err != nil || obs != nil {
		t.Fatalf("unknown code obs=%+v err=%v", obs, err)
	}
	ps.Handle("GET", "/v1/payments/qr_codes/qr_gone", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR",
		"description": "The id provided does not exist"}}))
	if obs, err := a.FindQR(context.Background(), conn, sdk.QRRef{ProviderQRID: "qr_gone"}); err != nil || obs != nil {
		t.Fatalf("missing code obs=%+v err=%v", obs, err)
	}
}

// Closing a code that is closed already (by its expiry) is a success.
func TestCloseQR(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments/qr_codes/qr_1/close", testkit.JSON(200, qrJSON("qr_1", "closed",
		map[string]any{"close_reason": "on_demand", "closed_at": 1764843000})))
	a, conn := New(), newConn(ps, nil)
	obs, err := a.CloseQR(context.Background(), conn, sdk.QRRef{ProviderQRID: "qr_1"})
	if err != nil || obs.State != sdk.QRClosed || obs.CloseReason != sdk.QRClosedClosed {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	ps.Handle("POST", "/v1/payments/qr_codes/qr_2/close", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR",
		"description": "QR code is already closed"}}))
	ps.Handle("GET", "/v1/payments/qr_codes/qr_2", testkit.JSON(200, qrJSON("qr_2", "closed",
		map[string]any{"close_by": t0.Add(-time.Minute).Unix(), "closed_at": t0.Add(-time.Minute).Unix()})))
	obs, err = a.CloseQR(context.Background(), conn, sdk.QRRef{ProviderQRID: "qr_2"})
	if err != nil || obs.State != sdk.QRClosed || obs.CloseReason != sdk.QRClosedExpired {
		t.Fatalf("closed already: obs=%+v err=%v", obs, err)
	}
	ps.Handle("POST", "/v1/payments/qr_codes/qr_3/close", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR"}}))
	ps.Handle("GET", "/v1/payments/qr_codes/qr_3", testkit.JSON(200, qrJSON("qr_3", "active", nil)))
	if _, err := a.CloseQR(context.Background(), conn, sdk.QRRef{ProviderQRID: "qr_3"}); err == nil {
		t.Fatal("a refused close of an active code succeeded")
	}
}

// The payments of a code come oldest first, only those that took the money, at most limit.
func TestListQRPayments(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	p1 := paymentJSON("pay_new", "captured", map[string]any{"order_id": nil, "notes": []any{}, "created_at": 1764842600})
	p2 := paymentJSON("pay_old", "captured", map[string]any{"order_id": nil, "notes": []any{}, "created_at": 1764842500, "amount": 1000})
	p3 := paymentJSON("pay_failed", "failed", map[string]any{"order_id": nil, "notes": []any{}, "created_at": 1764842550})
	ps.Handle("GET", "/v1/payments/qr_codes/qr_1/payments", testkit.JSON(200, list(p1, p3, p2)))
	a, conn := New(), newConn(ps, nil)
	got, err := a.ListQRPayments(context.Background(), conn, sdk.QRRef{ProviderQRID: "qr_1"}, t0, 1)
	if err != nil || len(got) != 1 || got[0].Payment.ProviderPaymentID != "pay_old" || got[0].Amount.Amount != 1000 ||
		got[0].Payment.State != sdk.AttemptSucceeded || !got[0].Payment.ObservedAt.Equal(time.Unix(1764842500, 0)) {
		t.Fatalf("payments %+v err=%v", got, err)
	}
	if q := ps.Calls()[0].Query; q.Get("from") != strconv.FormatInt(t0.Unix(), 10) || q.Get("count") != "100" {
		t.Fatalf("query %v", q)
	}
}

func TestQRWebhooks(t *testing.T) {
	a, conn := New(), newConn(nil, nil)
	pay := paymentJSON("pay_qr1", "captured", map[string]any{"order_id": nil, "notes": []any{}, "description": "QRv2 Payment"})
	body, _ := json.Marshal(map[string]any{"entity": "event", "account_id": "acc_1", "event": "qr_code.credited",
		"contains": []string{"payment", "qr_code"}, "created_at": 1764842700,
		"payload": map[string]any{"payment": map[string]any{"entity": pay},
			"qr_code": map[string]any{"entity": qrJSON("qr_1", "active", map[string]any{"payments_count_received": 1})}}})
	v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(body))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), conn, v)
	if err != nil || len(obs) != 1 || obs[0].Kind != sdk.ObsQRCode {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	q := obs[0].QRCode
	if q.ProviderQRID != "qr_1" || q.QRCodeID != qrID || q.Payment == nil || q.Payment.Payment.ProviderPaymentID != "pay_qr1" ||
		q.Payment.Amount.Amount != 250000 || q.Payment.Payment.State != sdk.AttemptSucceeded || q.Payment.Payment.MethodDetails.PayerVPAMasked == "" {
		t.Fatalf("credited %+v %+v", q, q.Payment)
	}
	body, _ = json.Marshal(map[string]any{"entity": "event", "event": "qr_code.closed", "created_at": 1764842800,
		"payload": map[string]any{"qr_code": map[string]any{"entity": qrJSON("qr_1", "closed", map[string]any{"close_reason": "on_demand"})}}})
	v, _ = a.VerifyWebhook(context.Background(), conn, webhookInput(body))
	obs, err = a.ParseWebhook(context.Background(), conn, v)
	if err != nil || obs[0].QRCode.State != sdk.QRClosed || obs[0].QRCode.CloseReason != sdk.QRClosedClosed || obs[0].QRCode.Payment != nil {
		t.Fatalf("closed %+v err=%v", obs, err)
	}
	// A credited event without its payment is refused, not taken as a closing.
	body, _ = json.Marshal(map[string]any{"entity": "event", "event": "qr_code.credited", "created_at": 1764842800,
		"payload": map[string]any{"qr_code": map[string]any{"entity": qrJSON("qr_1", "active", nil)}}})
	v, _ = a.VerifyWebhook(context.Background(), conn, webhookInput(body))
	if _, err := a.ParseWebhook(context.Background(), conn, v); err == nil {
		t.Fatal("credited without payment accepted")
	}
	_ = http.StatusOK
}
