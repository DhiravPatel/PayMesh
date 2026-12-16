package paymesh

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

const vaJSON = `{"id":"vacc_1","object":"virtual_account","status":"active","receivers":["bank_account"],"bank_account":{"account_number":"1112220061746877","ifsc":"RATN0VAAPIS"},"currency":"INR","connection_id":"conn_1","provider":"sandbox","expires_at":null,"payments_count":2,"amount_received":50000,"metadata":{},"livemode":false,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}`

const vaClosedJSON = `{"id":"vacc_2","object":"virtual_account","status":"closed","receivers":["bank_account","vpa"],"bank_account":{"account_number":"1112220061746877","ifsc":"RATN0VAAPIS","bank_name":"RBL Bank","beneficiary_name":"Acme Traders"},"vpa":"rpy.payto00000468657501@icici","currency":"INR","name":"Acme Traders","description":"Invoices","reference":"ACME-2026","customer_id":"cus_1","connection_id":"conn_1","provider":"razorpay","expires_at":"2027-01-31T00:00:00.000Z","close_reason":"idle","closed_at":"2026-12-15T00:00:00.000Z","payments_count":3,"amount_received":2600000,"metadata":{"region":"west"},"livemode":true,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-15T00:00:00.000Z"}`

const vaFailedJSON = `{"id":"vacc_3","object":"virtual_account","status":"failed","receivers":["vpa"],"currency":"INR","connection_id":"conn_1","expires_at":null,"failure_message":"Smart Collect is not enabled","payments_count":0,"amount_received":0,"metadata":{},"livemode":false,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}`

func TestVirtualAccounts(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: vaClosedJSON},
		fakeResponse{status: 201, body: vaJSON},
		fakeResponse{status: 200, body: vaFailedJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + vaJSON + `],"has_more":true,"next_cursor":"vacc_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + vaJSON + `],"has_more":false,"next_cursor":"vacc_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: vaClosedJSON},
		fakeResponse{status: 200, body: vaJSON},
		fakeResponse{status: 200, body: vaJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	exp := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	a, err := c.VirtualAccounts.Create(ctx, &VirtualAccountCreateParams{
		Receivers: []VirtualAccountReceiver{ReceiverBankAccount, ReceiverVPA}, Currency: "INR", Name: "Acme Traders", Description: "Invoices",
		Reference: "ACME-2026", CustomerID: "cus_1", ConnectionID: "conn_1", ExpiresAt: &exp, Metadata: map[string]string{"region": "west"},
	}, WithIdempotencyKey("va-1"))
	if err != nil || a.ID != "vacc_2" || a.Object != "virtual_account" || a.Status != VirtualAccountClosed ||
		len(a.Receivers) != 2 || a.Receivers[0] != ReceiverBankAccount || a.Receivers[1] != ReceiverVPA ||
		a.BankAccount == nil || a.BankAccount.AccountNumber != "1112220061746877" || a.BankAccount.IFSC != "RATN0VAAPIS" ||
		a.BankAccount.BankName != "RBL Bank" || a.BankAccount.BeneficiaryName != "Acme Traders" || a.VPA != "rpy.payto00000468657501@icici" ||
		a.Currency != "INR" || a.Name != "Acme Traders" || a.Description != "Invoices" || a.Reference != "ACME-2026" ||
		a.CustomerID != "cus_1" || a.ConnectionID != "conn_1" || a.Provider != "razorpay" ||
		a.ExpiresAt == nil || !a.ExpiresAt.Equal(exp) || a.CloseReason != VirtualAccountCloseIdle ||
		a.ClosedAt == nil || !a.ClosedAt.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)) || a.FailureMessage != "" ||
		a.PaymentsCount != 3 || a.AmountReceived != 2600000 || a.Metadata["region"] != "west" ||
		!a.Livemode || a.CreatedAt.IsZero() || a.UpdatedAt.IsZero() {
		t.Fatalf("%+v %v", a, err)
	}
	a, err = c.VirtualAccounts.Create(ctx, nil)
	if err != nil || a.ExpiresAt != nil || a.Status != VirtualAccountActive || a.VPA != "" || a.BankAccount == nil || a.BankAccount.BankName != "" {
		t.Fatalf("%+v %v", a, err)
	}
	if a, err := c.VirtualAccounts.Retrieve(ctx, "vacc_3"); err != nil || a.Status != VirtualAccountFailed ||
		a.FailureMessage != "Smart Collect is not enabled" || a.BankAccount != nil || a.Receivers[0] != ReceiverVPA {
		t.Fatalf("%+v %v", a, err)
	}
	all, err := c.VirtualAccounts.Iter(ctx, &VirtualAccountListParams{ListParams: ListParams{Limit: 1}, Status: VirtualAccountActive, CustomerID: "cus_1", Reference: "ACME-2026"}).All()
	if err != nil || len(all) != 2 || all[0].PaymentsCount != 2 || all[0].AmountReceived != 50000 || all[0].ExpiresAt != nil {
		t.Fatalf("%+v %v", all, err)
	}
	if l, err := c.VirtualAccounts.List(ctx, nil); err != nil || len(l.Data) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	if a, err := c.VirtualAccounts.Close(ctx, "vacc_2"); err != nil || a.CloseReason != VirtualAccountCloseIdle {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := c.VirtualAccounts.TestTransfer(ctx, "vacc_1", &VirtualAccountTestTransferParams{Amount: 2500000, Mode: TransferRTGS}, WithIdempotencyKey("credit-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.VirtualAccounts.TestTransfer(ctx, "vacc_1", &VirtualAccountTestTransferParams{Amount: 100}); err != nil {
		t.Fatal(err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/virtual_accounts", "", `{"receivers":["bank_account","vpa"],"currency":"INR","name":"Acme Traders","description":"Invoices","reference":"ACME-2026","customer_id":"cus_1","connection_id":"conn_1","expires_at":"2027-01-31T00:00:00Z","metadata":{"region":"west"}}`},
		{"POST", "/v1/virtual_accounts", "", `{}`},
		{"GET", "/v1/virtual_accounts/vacc_3", "", ""},
		{"GET", "/v1/virtual_accounts", "customer_id=cus_1&limit=1&reference=ACME-2026&status=active", ""},
		{"GET", "/v1/virtual_accounts", "customer_id=cus_1&limit=1&reference=ACME-2026&starting_after=vacc_1&status=active", ""},
		{"GET", "/v1/virtual_accounts", "", ""},
		{"POST", "/v1/virtual_accounts/vacc_2/close", "", `{}`},
		{"POST", "/v1/virtual_accounts/vacc_1/test_transfer", "", `{"amount":2500000,"mode":"RTGS"}`},
		{"POST", "/v1/virtual_accounts/vacc_1/test_transfer", "", `{"amount":100}`},
	})
	if key := f.reqs()[0].Header.Get("Idempotency-Key"); key != "va-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}
	if key := f.reqs()[7].Header.Get("Idempotency-Key"); key != "credit-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}

	for _, typ := range []string{"virtual_account.created", "virtual_account.closed"} {
		var ev Event
		if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"`+typ+`","data":{"object":`+vaClosedJSON+`}}`), &ev); err != nil {
			t.Fatal(err)
		}
		if a, err := ev.Data.VirtualAccount(); err != nil || ev.Type != typ || a.ID != "vacc_2" || a.BankAccount.IFSC != "RATN0VAAPIS" {
			t.Fatalf("%s: %+v %v", typ, a, err)
		}
	}
}

func TestCreditsOfAVirtualAccount(t *testing.T) {
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"pay_1","object":"payment","order_id":"ACME-2026/pay_x","amount":2500000,"currency":"INR","status":"succeeded","virtual_account_id":"vacc_1","payment_method":{"type":"bank_transfer","details":{"bank_transfer":{"mode":"IMPS","payer_account_last4":"1234","payer_ifsc":"HDFC0000001"},"transfer_mode":"IMPS","payer_account_last4":"1234","payer_ifsc":"HDFC0000001"}},"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	l, err := c.Payments.List(context.Background(), &PaymentListParams{VirtualAccountID: "vacc_1"})
	if err != nil || len(l.Data) != 1 || l.Data[0].VirtualAccountID != "vacc_1" {
		t.Fatalf("%+v %v", l, err)
	}
	pm := l.Data[0].PaymentMethod
	if pm == nil || pm.Type != "bank_transfer" {
		t.Fatalf("%+v", pm)
	}
	bt, _ := pm.Details["bank_transfer"].(map[string]any)
	if bt["mode"] != "IMPS" || bt["payer_account_last4"] != "1234" || bt["payer_ifsc"] != "HDFC0000001" ||
		pm.Details["transfer_mode"] != "IMPS" || pm.Details["payer_account_last4"] != "1234" || pm.Details["payer_ifsc"] != "HDFC0000001" {
		t.Fatalf("%+v", pm.Details)
	}
	checkRequests(t, f, []wantRequest{{"GET", "/v1/payments", "virtual_account_id=vacc_1", ""}})
}
