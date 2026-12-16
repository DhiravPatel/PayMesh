package razorpay

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Fixtures shaped after the documented virtual_account, bank_transfer and upi_transfer entities (docs
// reviewed 2026-12-16); none recorded against a Razorpay account.

const vaID = "vacc_01JFAKEPAYMESHVIRTUALACC0"

func vaJSON(id, status string, extra map[string]any) map[string]any {
	v := map[string]any{"id": id, "name": "Acme", "entity": "virtual_account", "status": status, "description": "Invoice 7",
		"amount_expected": nil, "amount_paid": 0, "notes": map[string]any{noteVA: vaID}, "customer_id": nil,
		"receivers": []any{
			map[string]any{"id": "ba_1", "entity": "bank_account", "ifsc": "RATN0VAAPIS", "bank_name": "RBL Bank", "name": "Acme",
				"notes": []any{}, "account_number": "1112220061746877"},
			map[string]any{"id": "vpa_1", "entity": "vpa", "username": "rpy.payto00000468657501", "handle": "icici",
				"address": "rpy.payto00000468657501@icici"}},
		"close_by": nil, "closed_at": nil, "created_at": 1764842400}
	for k, val := range extra {
		v[k] = val
	}
	return v
}

func TestCreateVA(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("POST", "/v1/virtual_accounts", testkit.JSON(200, vaJSON("va_1", "active", nil)))
	a, conn := New(), newConn(ps, nil)
	exp := t0.Add(48 * time.Hour)
	obs, err := a.CreateVA(context.Background(), conn, sdk.CreateVARequest{VirtualAccountID: vaID,
		Receivers: []string{sdk.VAReceiverBankAccount, sdk.VAReceiverVPA}, Name: "Acme", Description: "Invoice 7", ExpiresAt: exp})
	if err != nil || obs.ProviderVAID != "va_1" || obs.State != sdk.VAActive || obs.VirtualAccountID != vaID || obs.BankAccount == nil ||
		obs.BankAccount.AccountNumber != "1112220061746877" || obs.BankAccount.IFSC != "RATN0VAAPIS" || obs.VPA != "rpy.payto00000468657501@icici" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	var body map[string]any
	_ = json.Unmarshal(ps.Calls()[0].Body, &body)
	types := body["receivers"].(map[string]any)["types"].([]any)
	if len(types) != 2 || body["description"] != "Invoice 7" || body["close_by"] != float64(exp.Unix()) ||
		body["notes"].(map[string]any)[noteVA] != vaID || body["name"] != nil {
		t.Fatalf("body %v", body)
	}
	if _, err := a.CreateVA(context.Background(), conn, sdk.CreateVARequest{VirtualAccountID: vaID, Receivers: []string{"card"}}); sdk.AsAdapterError(err).Class != sdk.ErrBadRequest {
		t.Fatalf("bad receiver: %v", err)
	}
	caps, _ := a.Capabilities(context.Background(), conn)
	if err := sdk.CheckInterfaces(a, caps); err != nil || caps.VirtualAccounts == nil || caps.VirtualAccounts.MinLife != 15*time.Minute {
		t.Fatalf("caps %+v %v", caps.VirtualAccounts, err)
	}
}

func TestFindAndCloseVA(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	ps.Handle("GET", "/v1/virtual_accounts", testkit.JSON(200, list(vaJSON("va_other", "active", map[string]any{"notes": []any{}}),
		vaJSON("va_mine", "active", nil))))
	ps.Handle("GET", "/v1/virtual_accounts/va_gone", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR",
		"description": "The id provided does not exist"}}))
	ps.Handle("POST", "/v1/virtual_accounts/va_2/close", testkit.JSON(400, map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR"}}))
	ps.Handle("GET", "/v1/virtual_accounts/va_2", testkit.JSON(200, vaJSON("va_2", "closed",
		map[string]any{"close_by": t0.Unix(), "closed_at": t0.Unix()})))
	a, conn := New(), newConn(ps, nil)
	obs, err := a.FindVA(context.Background(), conn, sdk.VARef{VirtualAccountID: vaID, CreatedAt: t0})
	if err != nil || obs == nil || obs.ProviderVAID != "va_mine" {
		t.Fatalf("find obs=%+v err=%v", obs, err)
	}
	if q := ps.Calls()[0].Query; q.Get("from") != strconv.FormatInt(t0.Add(-5*time.Minute).Unix(), 10) {
		t.Fatalf("query %v", q)
	}
	if obs, err := a.FindVA(context.Background(), conn, sdk.VARef{ProviderVAID: "va_gone"}); err != nil || obs != nil {
		t.Fatalf("gone obs=%+v err=%v", obs, err)
	}
	closed, err := a.CloseVA(context.Background(), conn, sdk.VARef{ProviderVAID: "va_2"})
	if err != nil || closed.State != sdk.VAClosed || closed.CloseReason != sdk.VAClosedExpired {
		t.Fatalf("closed already: obs=%+v err=%v", closed, err)
	}
}

// Credits come oldest first with the transfer's mode, reference and the payer's account (last 4).
func TestListVAPayments(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	p1 := paymentJSON("pay_new", "captured", map[string]any{"order_id": nil, "method": "bank_transfer", "vpa": nil, "notes": []any{},
		"created_at": 1764842600})
	p2 := paymentJSON("pay_old", "captured", map[string]any{"order_id": nil, "method": "upi", "notes": []any{}, "created_at": 1764842500})
	ps.Handle("GET", "/v1/virtual_accounts/va_1/payments", testkit.JSON(200, list(p1, p2)))
	ps.Handle("GET", "/v1/payments/pay_new/bank_transfer", testkit.JSON(200, map[string]any{"id": "bt_1", "entity": "bank_transfer",
		"payment_id": "pay_new", "mode": "NEFT", "bank_reference": "157414364471", "amount": 250000,
		"payer_bank_account": map[string]any{"id": "ba_p", "entity": "bank_account", "ifsc": "hdfc0001234", "name": "A Payer",
			"account_number": "765432123456789"}, "virtual_account_id": "va_1"}))
	a, conn := New(), newConn(ps, nil)
	got, err := a.ListVAPayments(context.Background(), conn, sdk.VARef{ProviderVAID: "va_1"}, t0, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v err=%v", got, err)
	}
	if got[0].Payment.ProviderPaymentID != "pay_old" || got[0].Mode != sdk.TransferUPI || got[0].PayerVPAMasked == "" {
		t.Fatalf("upi credit %+v", got[0])
	}
	b := got[1]
	if b.Mode != sdk.TransferNEFT || b.Payment.UTR != "157414364471" || b.PayerAccountLast4 != "6789" || b.PayerIFSC != "HDFC0001234" ||
		!b.Payment.ObservedAt.Equal(time.Unix(1764842600, 0)) {
		t.Fatalf("bank credit %+v", b)
	}
}

func TestVAWebhooks(t *testing.T) {
	a, conn := New(), newConn(nil, nil)
	pay := paymentJSON("pay_va1", "captured", map[string]any{"order_id": nil, "method": "bank_transfer", "vpa": nil, "notes": []any{}})
	body, _ := json.Marshal(map[string]any{"entity": "event", "account_id": "acc_1", "event": "virtual_account.credited",
		"contains": []string{"payment", "virtual_account", "bank_transfer"}, "created_at": 1764842700,
		"payload": map[string]any{"payment": map[string]any{"entity": pay},
			"virtual_account": map[string]any{"entity": vaJSON("va_1", "active", nil)},
			"bank_transfer": map[string]any{"entity": map[string]any{"id": "bt_1", "entity": "bank_transfer", "payment_id": "pay_va1",
				"mode": "IMPS", "bank_reference": "000123456789", "amount": 250000,
				"payer_bank_account": map[string]any{"ifsc": "ICIC0000001", "account_number": "000111222333"}, "virtual_account_id": "va_1"}}}})
	v, err := a.VerifyWebhook(context.Background(), conn, webhookInput(body))
	if err != nil {
		t.Fatal(err)
	}
	obs, err := a.ParseWebhook(context.Background(), conn, v)
	if err != nil || len(obs) != 1 || obs[0].Kind != sdk.ObsVirtualAccount {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	va := obs[0].VirtualAccount
	if va.ProviderVAID != "va_1" || va.VirtualAccountID != vaID || va.Payment == nil || va.Payment.Mode != sdk.TransferIMPS ||
		va.Payment.Payment.UTR != "000123456789" || va.Payment.PayerAccountLast4 != "2333" || va.Payment.Amount.Amount != 250000 {
		t.Fatalf("credited %+v %+v", va, va.Payment)
	}
	// A UPI credit.
	body, _ = json.Marshal(map[string]any{"entity": "event", "event": "virtual_account.credited", "created_at": 1764842700,
		"payload": map[string]any{"payment": map[string]any{"entity": paymentJSON("pay_va2", "captured", map[string]any{"order_id": nil, "notes": []any{}})},
			"virtual_account": map[string]any{"entity": vaJSON("va_1", "active", nil)},
			"upi_transfer":    map[string]any{"entity": map[string]any{"payer_vpa": "payer@okhdfc", "rrn": "433812345678", "payment_id": "pay_va2"}}}})
	v, _ = a.VerifyWebhook(context.Background(), conn, webhookInput(body))
	obs, err = a.ParseWebhook(context.Background(), conn, v)
	if err != nil || obs[0].VirtualAccount.Payment.Mode != sdk.TransferUPI || obs[0].VirtualAccount.Payment.Payment.RRN != "433812345678" ||
		obs[0].VirtualAccount.Payment.PayerVPAMasked == "payer@okhdfc" {
		t.Fatalf("upi credit %+v err=%v", obs, err)
	}
	body, _ = json.Marshal(map[string]any{"entity": "event", "event": "virtual_account.closed", "created_at": 1764842800,
		"payload": map[string]any{"virtual_account": map[string]any{"entity": vaJSON("va_1", "closed", map[string]any{"closed_at": 1764842800})}}})
	v, _ = a.VerifyWebhook(context.Background(), conn, webhookInput(body))
	obs, err = a.ParseWebhook(context.Background(), conn, v)
	if err != nil || obs[0].VirtualAccount.State != sdk.VAClosed || obs[0].VirtualAccount.Payment != nil {
		t.Fatalf("closed %+v err=%v", obs, err)
	}
}
