package razorpay

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures shaped after the documented transfer and reversal entities (docs reviewed 2026-12-16); none
// recorded against a Razorpay account.

func transferJSON(id, status, xfr string, extra map[string]any) map[string]any {
	t := map[string]any{"id": id, "entity": "transfer", "status": status, "source": "pay_1", "recipient": "acc_CPRsN1LkFccllA",
		"amount": 100000, "currency": "INR", "amount_reversed": 0, "notes": map[string]any{noteTransfer: xfr}, "linked_account_notes": []any{},
		"on_hold": false, "on_hold_until": nil, "settlement_status": nil, "recipient_settlement_id": nil, "created_at": 1764842600,
		"processed_at": nil, "error": map[string]any{"code": nil, "description": nil, "reason": nil}}
	for k, v := range extra {
		t[k] = v
	}
	return t
}

func TestCreateTransfers(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/payments/pay_1/transfers", testkit.JSON(200, list(transferJSON("trf_1", "pending", "xfr_A", nil),
		transferJSON("trf_2", "created", "xfr_B", map[string]any{"on_hold": true, "on_hold_until": t0.Add(48 * time.Hour).Unix()}))))
	a, conn := New(), newConn(ps, nil)
	until := t0.Add(48 * time.Hour)
	got, err := a.CreateTransfers(context.Background(), conn, sdk.CreateTransfersRequest{Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"},
		Transfers: []sdk.TransferSpec{{TransferID: "xfr_A", Account: "acc_CPRsN1LkFccllA", Amount: sdk.Money{Amount: 100000, Currency: "INR"}},
			{TransferID: "xfr_B", Account: "acc_CNo3jSI8OkFJJJ", Amount: sdk.Money{Amount: 50000, Currency: "INR"}, OnHold: true, HoldUntil: until}}})
	if err != nil || len(got) != 2 || got[0].TransferID != "xfr_A" || got[0].State != sdk.TransferPending || got[1].State != sdk.TransferPending ||
		!got[1].OnHold || got[1].HoldUntil == nil {
		t.Fatalf("got %+v err=%v", got, err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	items := body["transfers"].([]any)
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	if first["account"] != "acc_CPRsN1LkFccllA" || first["amount"] != float64(100000) || first["currency"] != "INR" || first["on_hold_until"] != nil ||
		first["notes"].(map[string]any)[noteTransfer] != "xfr_A" || second["on_hold"] != true || second["on_hold_until"] != float64(until.Unix()) {
		t.Fatalf("body %v", body)
	}
	if _, err := a.CreateTransfers(context.Background(), conn, sdk.CreateTransfersRequest{Payment: sdk.PaymentRef{ProviderPaymentID: "pay_1"},
		Transfers: []sdk.TransferSpec{{TransferID: "xfr_C", Account: "acc_x", Amount: sdk.Money{Amount: 1, Currency: "USD"}}}}); sdk.AsAdapterError(err).Class != sdk.ErrBadRequest {
		t.Fatalf("usd: %v", err)
	}
	caps, _ := a.Capabilities(context.Background(), conn)
	if err := sdk.CheckInterfaces(a, caps); err != nil || caps.Transfers == nil || !caps.Transfers.Hold {
		t.Fatalf("caps %+v %v", caps.Transfers, err)
	}
}

func TestTransferStatesAndFailure(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/transfers/trf_f", testkit.JSON(200, transferJSON("trf_f", "failed", "xfr_F", map[string]any{"error": map[string]any{
		"code": "BAD_REQUEST_TRANSFER_INSUFFICIENT_BALANCE", "description": "Insufficient balance", "reason": "insufficient_balance"}})))
	ps.Handle("GET", "/v1/payments/pay_1/transfers", testkit.JSON(200, list(transferJSON("trf_p", "partially_reversed", "xfr_P",
		map[string]any{"amount_reversed": 40000, "settlement_status": "settled", "processed_at": 1764842700}))))
	a, conn := New(), newConn(ps, nil)
	f, err := a.GetTransfer(context.Background(), conn, "trf_f")
	if err != nil || f.State != sdk.TransferFailed || f.Failure == nil || f.Failure.Code != sdk.FailInsufficientFunds {
		t.Fatalf("failed %+v err=%v", f, err)
	}
	l, err := a.FindTransfers(context.Background(), conn, sdk.PaymentRef{ProviderPaymentID: "pay_1"})
	if err != nil || len(l) != 1 || l[0].State != sdk.TransferPartiallyReversed || l[0].AmountReversed != 40000 || l[0].SettlementStatus != "settled" ||
		!l[0].ObservedAt.Equal(time.Unix(1764842700, 0)) {
		t.Fatalf("find %+v err=%v", l, err)
	}
}

func TestReverseAndHold(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	rv := map[string]any{"id": "rvrsl_1", "entity": "reversal", "transfer_id": "trf_1", "amount": 50000, "fee": 0, "tax": 0, "currency": "INR",
		"notes": map[string]any{noteReversal: "xfrv_A"}, "initiator_id": "acc_x", "customer_refund_id": nil, "created_at": 1764842800}
	ps.Handle("POST", "/v1/transfers/trf_1/reversals", testkit.JSON(200, rv))
	ps.Handle("GET", "/v1/transfers/trf_1/reversals", testkit.JSON(200, list(rv)))
	ps.Handle("PATCH", "/v1/transfers/trf_1", testkit.JSON(200, transferJSON("trf_1", "processed", "xfr_A",
		map[string]any{"on_hold": true, "settlement_status": "on_hold"})))
	a, conn := New(), newConn(ps, nil)
	r, err := a.ReverseTransfer(context.Background(), conn, sdk.ReverseTransferRequest{ReversalID: "xfrv_A", ProviderTransferID: "trf_1",
		Amount: sdk.Money{Amount: 50000, Currency: "INR"}})
	if err != nil || r.ProviderReversalID != "rvrsl_1" || r.ReversalID != "xfrv_A" || r.Amount.Amount != 50000 {
		t.Fatalf("reversal %+v err=%v", r, err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	if body["amount"] != float64(50000) || body["notes"].(map[string]any)[noteReversal] != "xfrv_A" {
		t.Fatalf("reversal body %v", body)
	}
	if _, err := a.ReverseTransfer(context.Background(), conn, sdk.ReverseTransferRequest{ReversalID: "x", ProviderTransferID: "trf_1",
		Amount: sdk.Money{Amount: 50, Currency: "INR"}}); sdk.AsAdapterError(err).Class != sdk.ErrBadRequest {
		t.Fatalf("below INR 1: %v", err)
	}
	found, err := a.FindReversals(context.Background(), conn, "trf_1")
	if err != nil || len(found) != 1 || found[0].ReversalID != "xfrv_A" {
		t.Fatalf("find %+v err=%v", found, err)
	}
	h, err := a.SetTransferHold(context.Background(), conn, "trf_1", true, time.Time{})
	if err != nil || !h.OnHold || h.SettlementStatus != "on_hold" {
		t.Fatalf("hold %+v err=%v", h, err)
	}
	_ = json.Unmarshal(ps.Calls()[len(ps.Calls())-1].Body, &body)
	if body["on_hold"] != true || body["on_hold_until"] != nil {
		t.Fatalf("hold body %v", body)
	}
}

func TestTransferWebhooks(t *testing.T) {
	a, conn := New(), newConn(nil, nil)
	for _, c := range []struct {
		event, status, want string
	}{{"transfer.processed", "processed", sdk.TransferProcessed}, {"transfer.failed", "failed", sdk.TransferFailed}} {
		body, _ := json.Marshal(map[string]any{"entity": "event", "event": c.event, "contains": []string{"transfer"}, "created_at": 1764842700,
			"payload": map[string]any{"transfer": map[string]any{"entity": transferJSON("trf_9", c.status, "xfr_9", nil)}}})
		v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(body))
		if err != nil {
			t.Fatal(err)
		}
		obs, err := a.ParseWebhook(context.Background(), conn, v)
		if err != nil || len(obs) != 1 || obs[0].Kind != sdk.ObsTransfer || obs[0].Transfer.State != c.want || obs[0].Transfer.TransferID != "xfr_9" {
			t.Fatalf("%s: %+v err=%v", c.event, obs, err)
		}
	}
}
