package cashfree

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures shaped after the documented Easy Split requests and answers (docs reviewed 2026-12-18); none
// recorded against a Cashfree account.

const splitOrder = "att_01JFAKEPAYMESHATTEMPT0000"

func TestCreateSplit(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/easy-split/orders/"+splitOrder+"/split", testkit.JSON(200, map[string]any{"status": "OK", "message": "Order split created"}))
	a, conn := New(), newConn(ps, nil)
	req := sdk.CreateTransfersRequest{Payment: sdk.PaymentRef{ProviderReference: splitOrder},
		Transfers: []sdk.TransferSpec{{TransferID: "xfr_B", Account: "vendor_b", Amount: sdk.Money{Amount: 60050, Currency: "INR"}},
			{TransferID: "xfr_A", Account: "vendor_a", Amount: sdk.Money{Amount: 10000, Currency: "INR"}}}}
	got, err := a.CreateTransfers(context.Background(), conn, req)
	if err != nil || len(got) != 2 || got[0].State != sdk.TransferProcessed || got[0].TransferID != "xfr_B" ||
		got[0].ProviderTransferID != "split:"+splitOrder+":vendor_b:xfr_B" {
		t.Fatalf("got %+v err=%v", got, err)
	}
	c := ps.Calls()[0]
	var body struct {
		Split []struct {
			VendorID string            `json:"vendor_id"`
			Amount   json.Number       `json:"amount"`
			Tags     map[string]string `json:"tags"`
		} `json:"split"`
		DisableSplit bool `json:"disable_split"`
	}
	_ = json.Unmarshal(c.Body, &body)
	if len(body.Split) != 2 || body.Split[1].VendorID != "vendor_b" || body.Split[1].Amount.String() != "600.50" ||
		body.Split[1].Tags["paymesh_transfer_id"] != "xfr_B" || body.DisableSplit {
		t.Fatalf("body %s", c.Body)
	}
	key := c.Header.Get("x-idempotency-key")
	if key == "" || c.Header.Get("x-api-version") != easySplitAPIVersion {
		t.Fatalf("headers %v", c.Header)
	}
	// The same transfers, in any order, send the same key: Cashfree returns the original result.
	req.Transfers[0], req.Transfers[1] = req.Transfers[1], req.Transfers[0]
	if _, err := a.CreateTransfers(context.Background(), conn, req); err != nil || ps.Calls()[1].Header.Get("x-idempotency-key") != key {
		t.Fatalf("second key %q, first %q (%v)", ps.Calls()[1].Header.Get("x-idempotency-key"), key, err)
	}
	for _, bad := range []sdk.CreateTransfersRequest{
		{Payment: sdk.PaymentRef{ProviderReference: splitOrder}, Transfers: []sdk.TransferSpec{{TransferID: "x", Account: "v", Amount: sdk.Money{Amount: 1, Currency: "INR"}, OnHold: true}}},
		{Payment: sdk.PaymentRef{ProviderReference: splitOrder}, Transfers: make([]sdk.TransferSpec, 6)},
		{Payment: sdk.PaymentRef{}, Transfers: []sdk.TransferSpec{{TransferID: "x", Account: "v", Amount: sdk.Money{Amount: 1, Currency: "INR"}}}},
	} {
		if _, err := a.CreateTransfers(context.Background(), conn, bad); sdk.AsAdapterError(err).Class != sdk.ErrBadRequest {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	caps, _ := a.Capabilities(context.Background(), conn)
	if err := sdk.CheckInterfaces(a, caps); err != nil || caps.Transfers == nil || !caps.Transfers.Idempotent || caps.Transfers.Hold ||
		caps.Transfers.MinDelay < 2*time.Minute || caps.Transfers.MaxPerRequest != 5 {
		t.Fatalf("caps %+v %v", caps.Transfers, err)
	}
}

// Cashfree's refusal of a split too soon after the payment is definitive: nothing was split.
func TestSplitTooEarly(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/pg/easy-split/orders/"+splitOrder+"/split", testkit.JSON(400, map[string]any{"code": "request_failed",
		"message": "Transaction is not synced, please retry after 2 mins", "type": "invalid_request_error"}))
	_, err := New().CreateTransfers(context.Background(), newConn(ps, nil), sdk.CreateTransfersRequest{Payment: sdk.PaymentRef{ProviderReference: splitOrder},
		Transfers: []sdk.TransferSpec{{TransferID: "xfr_A", Account: "vendor_a", Amount: sdk.Money{Amount: 100, Currency: "INR"}}}})
	if ae := sdk.AsAdapterError(err); ae == nil || !ae.Definitive() {
		t.Fatalf("err %v", err)
	}
}

func TestSplitDetailsAndReversal(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/pg/easy-split/orders/"+splitOrder, testkit.JSON(200, map[string]any{
		"settlement": map[string]any{"order_id": splitOrder, "order_amount": 1000},
		"vendors": []any{map[string]any{"vendor_id": "vendor_a", "settlement_id": 5531, "settlement_amount": 100, "settlement_eligibility_date": "2026-12-19 11:00:00"},
			map[string]any{"vendor_id": "vendor_b", "settlement_id": nil, "settlement_amount": 600.5}}}))
	ps.Handle("POST", "/pg/easy-split/vendors/vendor_b/transfer", testkit.JSON(200, map[string]any{"settlement_id": 99001,
		"transfer_details": map[string]any{"transfer_amount": 200}, "balances": []any{}}))
	a, conn := New(), newConn(ps, nil)
	got, err := a.GetTransfer(context.Background(), conn, "split:"+splitOrder+":vendor_a:xfr_A")
	if err != nil || got.State != sdk.TransferProcessed || got.SettlementStatus != "settled" || got.TransferID != "xfr_A" {
		t.Fatalf("vendor_a %+v err=%v", got, err)
	}
	got, err = a.GetTransfer(context.Background(), conn, "split:"+splitOrder+":vendor_z:xfr_Z")
	if err != nil || got.State != sdk.TransferPending {
		t.Fatalf("missing vendor %+v err=%v", got, err)
	}
	list, err := a.FindTransfers(context.Background(), conn, sdk.PaymentRef{ProviderReference: splitOrder})
	if err != nil || len(list) != 2 || list[1].Amount.Amount != 60050 || list[1].SettlementStatus != "pending" {
		t.Fatalf("find %+v err=%v", list, err)
	}
	rv, err := a.ReverseTransfer(context.Background(), conn, sdk.ReverseTransferRequest{ReversalID: "xfrv_A",
		ProviderTransferID: "split:" + splitOrder + ":vendor_b:xfr_B", Amount: sdk.Money{Amount: 20000, Currency: "INR"}})
	if err != nil || rv.ProviderReversalID != "99001" || rv.ReversalID != "xfrv_A" {
		t.Fatalf("reversal %+v err=%v", rv, err)
	}
	var body map[string]any
	c := ps.Calls()[len(ps.Calls())-1]
	_ = json.Unmarshal(c.Body, &body)
	if body["transfer_from"] != "VENDOR" || body["transfer_type"] != "ADJUSTMENT" || body["transfer_amount"] != float64(200) ||
		body["tags"].(map[string]any)["paymesh_reversal_id"] != "xfrv_A" || c.Header.Get("x-idempotency-key") == "" {
		t.Fatalf("reversal body %v", body)
	}
	if _, err := a.ReverseTransfer(context.Background(), conn, sdk.ReverseTransferRequest{ReversalID: "x",
		ProviderTransferID: "split:" + splitOrder + ":vendor_b:xfr_B", Amount: sdk.Money{Amount: 999, Currency: "INR"}}); sdk.AsAdapterError(err).Class != sdk.ErrBadRequest {
		t.Fatalf("below INR 10: %v", err)
	}
	if _, err := a.SetTransferHold(context.Background(), conn, "split:o:v:x", true, time.Time{}); sdk.AsAdapterError(err).Class != sdk.ErrUnsupported {
		t.Fatalf("hold: %v", err)
	}
}
