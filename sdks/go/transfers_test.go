package paymesh

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"
	"time"
)

const recipientJSON = `{"id":"trcp_1","object":"transfer_recipient","connection_id":"conn_1","provider_account_id":"acc_GRWKk7qQsLnDjX","name":"Seller A","reference":"seller-a","status":"active","metadata":{"region":"west"},"livemode":true,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-15T00:00:00.000Z"}`

const recipientDisabledJSON = `{"id":"trcp_2","object":"transfer_recipient","connection_id":"conn_1","provider_account_id":"acc_fail1","name":"Seller B","status":"disabled","metadata":{},"livemode":false,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}`

const transferJSON = `{"id":"xfr_1","object":"transfer","payment_id":"pay_1","recipient_id":"trcp_1","amount":60000,"currency":"INR","status":"partially_reversed","amount_reversed":20000,"on_hold":true,"hold_until":"2027-01-10T00:00:00.000Z","settlement_status":"on_hold","description":"Order 1042","metadata":{"order":"1042"},"livemode":true,"created_at":"2026-12-14T00:00:00.000Z","processed_at":"2026-12-14T00:01:00.000Z"}`

const transferFailedJSON = `{"id":"xfr_2","object":"transfer","payment_id":"pay_1","recipient_id":"trcp_2","amount":30000,"currency":"INR","status":"failed","amount_reversed":0,"on_hold":false,"hold_until":null,"failure_code":"provider_unconfirmed","failure_message":"The provider never confirmed the transfer","metadata":{},"livemode":false,"created_at":"2026-12-14T00:00:00.000Z"}`

const reversalJSON = `{"id":"xfrv_1","object":"transfer_reversal","transfer_id":"xfr_1","amount":20000,"status":"succeeded","livemode":true,"created_at":"2026-12-15T00:00:00.000Z"}`

const reversalFailedJSON = `{"id":"xfrv_2","object":"transfer_reversal","transfer_id":"xfr_1","amount":40000,"status":"failed","failure_message":"Insufficient balance in the linked account","livemode":true,"created_at":"2026-12-15T00:01:00.000Z"}`

func TestTransferRecipients(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: recipientJSON},
		fakeResponse{status: 201, body: recipientDisabledJSON},
		fakeResponse{status: 200, body: recipientJSON},
		fakeResponse{status: 200, body: recipientDisabledJSON},
		fakeResponse{status: 200, body: recipientJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + recipientJSON + `],"has_more":true,"next_cursor":"trcp_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + recipientDisabledJSON + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	r, err := c.TransferRecipients.Create(ctx, &TransferRecipientCreateParams{
		ConnectionID: "conn_1", ProviderAccountID: "acc_GRWKk7qQsLnDjX", Name: "Seller A", Reference: "seller-a",
		Metadata: map[string]string{"region": "west"},
	}, WithIdempotencyKey("trcp-1"))
	if err != nil || r.ID != "trcp_1" || r.Object != "transfer_recipient" || r.ConnectionID != "conn_1" ||
		r.ProviderAccountID != "acc_GRWKk7qQsLnDjX" || r.Name != "Seller A" || r.Reference != "seller-a" ||
		r.Status != TransferRecipientActive || r.Metadata["region"] != "west" || !r.Livemode ||
		!r.CreatedAt.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) || !r.UpdatedAt.Equal(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = c.TransferRecipients.Create(ctx, &TransferRecipientCreateParams{ProviderAccountID: "acc_fail1", Name: "Seller B"})
	if err != nil || r.Status != TransferRecipientDisabled || r.Reference != "" || r.Livemode {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := c.TransferRecipients.Retrieve(ctx, "trcp_1"); err != nil || r.ID != "trcp_1" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := c.TransferRecipients.Update(ctx, "trcp_2", &TransferRecipientUpdateParams{Status: TransferRecipientDisabled, Metadata: map[string]string{}}, WithIdempotencyKey("trcp-up")); err != nil || r.Status != TransferRecipientDisabled {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := c.TransferRecipients.Update(ctx, "trcp_1", &TransferRecipientUpdateParams{Name: String("Seller A Ltd"), Status: TransferRecipientActive, Metadata: map[string]string{"region": "west"}}); err != nil {
		t.Fatal(err)
	}
	all, err := c.TransferRecipients.Iter(ctx, &TransferRecipientListParams{ListParams: ListParams{Limit: 1}, Status: TransferRecipientActive, Reference: "seller-a"}).All()
	if err != nil || len(all) != 2 || all[0].ID != "trcp_1" || all[1].ID != "trcp_2" {
		t.Fatalf("%+v %v", all, err)
	}
	if l, err := c.TransferRecipients.List(ctx, nil); err != nil || len(l.Data) != 0 || l.HasMore {
		t.Fatalf("%+v %v", l, err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/transfer_recipients", "", `{"connection_id":"conn_1","provider_account_id":"acc_GRWKk7qQsLnDjX","name":"Seller A","reference":"seller-a","metadata":{"region":"west"}}`},
		{"POST", "/v1/transfer_recipients", "", `{"provider_account_id":"acc_fail1","name":"Seller B"}`},
		{"GET", "/v1/transfer_recipients/trcp_1", "", ""},
		{"PATCH", "/v1/transfer_recipients/trcp_2", "", `{"metadata":{},"status":"disabled"}`},
		{"PATCH", "/v1/transfer_recipients/trcp_1", "", `{"name":"Seller A Ltd","status":"active","metadata":{"region":"west"}}`},
		{"GET", "/v1/transfer_recipients", "limit=1&reference=seller-a&status=active", ""},
		{"GET", "/v1/transfer_recipients", "limit=1&reference=seller-a&starting_after=trcp_1&status=active", ""},
		{"GET", "/v1/transfer_recipients", "", ""},
	})
	if key := f.reqs()[0].Header.Get("Idempotency-Key"); key != "trcp-1" {
		t.Fatalf("Idempotency-Key %q", key)
	}
	if key := f.reqs()[3].Header.Get("Idempotency-Key"); key != "trcp-up" {
		t.Fatalf("Idempotency-Key %q", key)
	}
}

func TestTransfers(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: `{"object":"list","data":[` + transferJSON + `,` + transferFailedJSON + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: transferFailedJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + transferJSON + `],"has_more":true,"next_cursor":"xfr_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + transferFailedJSON + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 201, body: reversalJSON},
		fakeResponse{status: 201, body: reversalFailedJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + reversalJSON + `,` + reversalFailedJSON + `],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: transferJSON},
		fakeResponse{status: 200, body: transferJSON},
		fakeResponse{status: 200, body: transferJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	until := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	l, err := c.Transfers.Create(ctx, "pay_1", &TransferCreateParams{Transfers: []TransferCreateItem{
		{RecipientID: "trcp_1", Amount: 60000, OnHold: true, HoldUntil: &until, Description: "Order 1042", Metadata: map[string]string{"order": "1042"}},
		{RecipientID: "trcp_2", Amount: 30000},
	}}, WithIdempotencyKey("split-1"))
	if err != nil || l.Object != "list" || len(l.Data) != 2 || l.HasMore {
		t.Fatalf("%+v %v", l, err)
	}
	x := l.Data[0]
	if x.ID != "xfr_1" || x.Object != "transfer" || x.PaymentID != "pay_1" || x.RecipientID != "trcp_1" || x.Amount != 60000 ||
		x.Currency != "INR" || x.Status != TransferPartiallyReversed || x.AmountReversed != 20000 || !x.OnHold ||
		x.HoldUntil == nil || !x.HoldUntil.Equal(until) || x.SettlementStatus != "on_hold" || x.FailureCode != "" ||
		x.FailureMessage != "" || x.Description != "Order 1042" || x.Metadata["order"] != "1042" || !x.Livemode ||
		x.CreatedAt.IsZero() || x.ProcessedAt == nil || !x.ProcessedAt.Equal(time.Date(2026, 12, 14, 0, 1, 0, 0, time.UTC)) {
		t.Fatalf("%+v", x)
	}
	if x := l.Data[1]; x.Status != TransferFailed || x.HoldUntil != nil || x.ProcessedAt != nil || x.OnHold ||
		x.FailureCode != "provider_unconfirmed" || x.FailureMessage != "The provider never confirmed the transfer" {
		t.Fatalf("%+v", x)
	}
	if x, err := c.Transfers.Retrieve(ctx, "xfr_2"); err != nil || x.ID != "xfr_2" || x.Status != TransferFailed {
		t.Fatalf("%+v %v", x, err)
	}
	all, err := c.Transfers.Iter(ctx, &TransferListParams{ListParams: ListParams{Limit: 1}, PaymentID: "pay_1", RecipientID: "trcp_1", Status: TransferProcessed}).All()
	if err != nil || len(all) != 2 || all[0].ID != "xfr_1" || all[1].ID != "xfr_2" {
		t.Fatalf("%+v %v", all, err)
	}
	if l, err := c.Transfers.List(ctx, nil); err != nil || len(l.Data) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	rv, err := c.Transfers.Reverse(ctx, "xfr_1", &TransferReversalParams{Amount: 20000}, WithIdempotencyKey("rev-1"))
	if err != nil || rv.ID != "xfrv_1" || rv.Object != "transfer_reversal" || rv.TransferID != "xfr_1" || rv.Amount != 20000 ||
		rv.Status != TransferReversalSucceeded || rv.FailureMessage != "" || !rv.Livemode || rv.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", rv, err)
	}
	if rv, err := c.Transfers.Reverse(ctx, "xfr_1", nil); err != nil || rv.Status != TransferReversalFailed ||
		rv.FailureMessage != "Insufficient balance in the linked account" {
		t.Fatalf("%+v %v", rv, err)
	}
	rl, err := c.Transfers.ListReversals(ctx, "xfr_1")
	if err != nil || len(rl.Data) != 2 || rl.Data[0].ID != "xfrv_1" || rl.Data[1].Status != TransferReversalFailed {
		t.Fatalf("%+v %v", rl, err)
	}
	if x, err := c.Transfers.Hold(ctx, "xfr_1", &TransferHoldParams{HoldUntil: &until}, WithIdempotencyKey("hold-1")); err != nil || !x.OnHold {
		t.Fatalf("%+v %v", x, err)
	}
	if _, err := c.Transfers.Hold(ctx, "xfr_1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Transfers.Release(ctx, "xfr_1", WithIdempotencyKey("rel-1")); err != nil {
		t.Fatal(err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/payments/pay_1/transfers", "", `{"transfers":[{"recipient_id":"trcp_1","amount":60000,"on_hold":true,"hold_until":"2027-01-10T00:00:00Z","description":"Order 1042","metadata":{"order":"1042"}},{"recipient_id":"trcp_2","amount":30000}]}`},
		{"GET", "/v1/transfers/xfr_2", "", ""},
		{"GET", "/v1/transfers", "limit=1&payment_id=pay_1&recipient_id=trcp_1&status=processed", ""},
		{"GET", "/v1/transfers", "limit=1&payment_id=pay_1&recipient_id=trcp_1&starting_after=xfr_1&status=processed", ""},
		{"GET", "/v1/transfers", "", ""},
		{"POST", "/v1/transfers/xfr_1/reversals", "", `{"amount":20000}`},
		{"POST", "/v1/transfers/xfr_1/reversals", "", `{}`},
		{"GET", "/v1/transfers/xfr_1/reversals", "", ""},
		{"POST", "/v1/transfers/xfr_1/hold", "", `{"hold_until":"2027-01-10T00:00:00Z"}`},
		{"POST", "/v1/transfers/xfr_1/hold", "", `{}`},
		{"POST", "/v1/transfers/xfr_1/release", "", `{}`},
	})
	for i, want := range map[int]string{0: "split-1", 5: "rev-1", 8: "hold-1", 10: "rel-1"} {
		if key := f.reqs()[i].Header.Get("Idempotency-Key"); key != want {
			t.Fatalf("request %d: Idempotency-Key %q, want %q", i, key, want)
		}
	}

	for _, typ := range []string{"transfer.processed", "transfer.failed", "transfer.reversed"} {
		var ev Event
		if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"`+typ+`","data":{"object":`+transferJSON+`}}`), &ev); err != nil {
			t.Fatal(err)
		}
		if x, err := ev.Data.Transfer(); err != nil || ev.Type != typ || x.ID != "xfr_1" || x.AmountReversed != 20000 || x.HoldUntil == nil {
			t.Fatalf("%s: %+v %v", typ, x, err)
		}
	}
}

const planJSON = `{"object":"transfer_plan","payment_id":"pay_1","status":"done","transfers":[{"recipient_id":"trcp_1","percent":87.5,"description":"Seller share"},{"recipient_id":"trcp_2","amount":2000,"on_hold":true,"hold_days":7}],"transfer_ids":["xfr_1","xfr_2"],"livemode":false,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:01:00.000Z"}`

const planFailedJSON = `{"object":"transfer_plan","payment_id":"pay_1","status":"failed","transfers":[{"recipient_id":"trcp_2","percent":12.5}],"transfer_ids":[],"failure_message":"The recipient trcp_2 is disabled","livemode":true,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:01:00.000Z"}`

func TestTransferPlans(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: `{"id":"pay_1","object":"payment","status":"requires_action"}`},
		fakeResponse{status: 201, body: `{"id":"cs_1","object":"checkout_session","status":"open","amount":100000,"currency":"INR","order_id":"o","url":"https://pay/cs_1","expires_at":"2026-12-15T00:00:00.000Z","created_at":"2026-12-14T00:00:00.000Z","livemode":false,"transfers":[{"recipient_id":"trcp_1","percent":12.25}]}`},
		fakeResponse{status: 201, body: `{"id":"plink_1","object":"payment_link","url":"https://pay/l/1","amount":50000,"currency":"INR","created_at":"2026-12-14T00:00:00.000Z","livemode":false,"accept_partial":false,"amount_paid":0,"remind_before_expiry":false,"reminders_sent":0,"transfers":[{"recipient_id":"trcp_1","percent":87.5},{"recipient_id":"trcp_2","amount":2000,"on_hold":true,"hold_days":7}]}`},
		fakeResponse{status: 200, body: planJSON},
		fakeResponse{status: 200, body: planFailedJSON})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	plan := []TransferPlanItem{
		{RecipientID: "trcp_1", Percent: 87.5, Description: "Seller share"},
		{RecipientID: "trcp_2", Amount: 2000, OnHold: true, HoldDays: 7},
	}
	if _, err := c.Payments.Create(ctx, &PaymentCreateParams{Amount: 100000, Currency: "INR", OrderID: "o", Transfers: plan}); err != nil {
		t.Fatal(err)
	}
	s, err := c.Checkout.Sessions.Create(ctx, &CheckoutSessionCreateParams{Amount: 100000, Currency: "INR", OrderID: "o", ReturnURL: "https://m/r",
		Transfers: []TransferPlanItem{{RecipientID: "trcp_1", Percent: 12.25}, {RecipientID: "trcp_2", Amount: 60000, OnHold: true}}})
	if err != nil || len(s.Transfers) != 1 || s.Transfers[0].RecipientID != "trcp_1" || s.Transfers[0].Percent != 12.25 || s.Transfers[0].Amount != 0 {
		t.Fatalf("%+v %v", s, err)
	}
	l, err := c.PaymentLinks.Create(ctx, &PaymentLinkCreateParams{Amount: 50000, Currency: "INR", Description: "Handmade lamp",
		Transfers: []TransferPlanItem{{RecipientID: "trcp_1", Percent: 87.5}, {RecipientID: "trcp_2", Amount: 2000, OnHold: true, HoldDays: 7}}})
	if err != nil || len(l.Transfers) != 2 || l.Transfers[0].Percent != 87.5 || l.Transfers[1].Amount != 2000 || !l.Transfers[1].OnHold || l.Transfers[1].HoldDays != 7 {
		t.Fatalf("%+v %v", l, err)
	}
	p, err := c.Transfers.RetrievePlan(ctx, "pay_1")
	if err != nil || p.Object != "transfer_plan" || p.PaymentID != "pay_1" || p.Status != TransferPlanDone || len(p.TransferIDs) != 2 ||
		p.TransferIDs[1] != "xfr_2" || p.FailureMessage != "" || p.Livemode ||
		!p.CreatedAt.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) || !p.UpdatedAt.Equal(time.Date(2026, 12, 14, 0, 1, 0, 0, time.UTC)) ||
		len(p.Transfers) != 2 || p.Transfers[0] != plan[0] || p.Transfers[1] != plan[1] {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = c.Transfers.RetrievePlan(ctx, "pay_1")
	if err != nil || p.Status != TransferPlanFailed || len(p.TransferIDs) != 0 || p.FailureMessage != "The recipient trcp_2 is disabled" ||
		!p.Livemode || p.Transfers[0].Percent != 12.5 {
		t.Fatalf("%+v %v", p, err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/payments", "", `{"amount":100000,"currency":"INR","order_id":"o","transfers":[{"recipient_id":"trcp_1","percent":87.5,"description":"Seller share"},{"recipient_id":"trcp_2","amount":2000,"on_hold":true,"hold_days":7}]}`},
		{"POST", "/v1/checkout/sessions", "", `{"amount":100000,"currency":"INR","order_id":"o","return_url":"https://m/r","transfers":[{"recipient_id":"trcp_1","percent":12.25},{"recipient_id":"trcp_2","amount":60000,"on_hold":true}]}`},
		{"POST", "/v1/payment_links", "", `{"amount":50000,"currency":"INR","description":"Handmade lamp","transfers":[{"recipient_id":"trcp_1","percent":87.5},{"recipient_id":"trcp_2","amount":2000,"on_hold":true,"hold_days":7}]}`},
		{"GET", "/v1/payments/pay_1/transfer_plan", "", ""},
		{"GET", "/v1/payments/pay_1/transfer_plan", "", ""},
	})

	var ev Event
	if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"transfer_plan.failed","data":{"object":`+planFailedJSON+`}}`), &ev); err != nil {
		t.Fatal(err)
	}
	if x, err := ev.Data.TransferPlan(); err != nil || ev.Type != "transfer_plan.failed" || x.Status != TransferPlanFailed ||
		x.PaymentID != "pay_1" || x.FailureMessage != "The recipient trcp_2 is disabled" || x.Transfers[0].Percent != 12.5 {
		t.Fatalf("%+v %v", x, err)
	}
}

const refundReversalJSON = `{"object":"refund_transfer_reversal","refund_id":"rfd_1","payment_id":"pay_1","status":"done","reversal_ids":["xfrv_1","xfrv_2"],"livemode":false,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:01:00.000Z"}`

const refundReversalFailedJSON = `{"object":"refund_transfer_reversal","refund_id":"rfd_1","payment_id":"pay_1","status":"failed","reversal_ids":["xfrv_1"],"failure_message":"Insufficient balance at the recipient","livemode":true,"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:01:00.000Z"}`

func TestRefundTransferReversals(t *testing.T) {
	f := newFake(t, fakeResponse{status: 201, body: `{"id":"rfd_1","object":"refund","payment_id":"pay_1","amount":25000,"currency":"INR","status":"pending","origin":"api","metadata":{},"created_at":"2026-12-14T00:00:00.000Z","updated_at":"2026-12-14T00:00:00.000Z"}`},
		fakeResponse{status: 200, body: refundReversalJSON},
		fakeResponse{status: 200, body: refundReversalFailedJSON},
		fakeResponse{status: 200, body: `{"object":"list","data":[{"id":"xfrv_1","object":"transfer_reversal","transfer_id":"xfr_1","amount":15000,"status":"succeeded","refund_id":"rfd_1","livemode":false,"created_at":"2026-12-14T00:01:00.000Z"}],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	amount := int64(25000)
	if r, err := c.Refunds.Create(ctx, &RefundCreateParams{PaymentID: "pay_1", Amount: &amount, ReverseTransfers: true}); err != nil || r.ID != "rfd_1" {
		t.Fatalf("%+v %v", r, err)
	}
	r, err := c.Refunds.TransferReversal(ctx, "rfd_1")
	if err != nil || r.Object != "refund_transfer_reversal" || r.RefundID != "rfd_1" || r.PaymentID != "pay_1" || r.Status != RefundTransferReversalDone ||
		len(r.ReversalIDs) != 2 || r.ReversalIDs[1] != "xfrv_2" || r.FailureMessage != "" || r.Livemode ||
		!r.CreatedAt.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) || !r.UpdatedAt.Equal(time.Date(2026, 12, 14, 0, 1, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = c.Refunds.TransferReversal(ctx, "rfd_1")
	if err != nil || r.Status != RefundTransferReversalFailed || len(r.ReversalIDs) != 1 || r.FailureMessage != "Insufficient balance at the recipient" || !r.Livemode {
		t.Fatalf("%+v %v", r, err)
	}
	rl, err := c.Transfers.ListReversals(ctx, "xfr_1")
	if err != nil || len(rl.Data) != 1 || rl.Data[0].RefundID != "rfd_1" {
		t.Fatalf("%+v %v", rl, err)
	}
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/refunds", "", `{"payment_id":"pay_1","amount":25000,"reverse_transfers":true}`},
		{"GET", "/v1/refunds/rfd_1/transfer_reversal", "", ""},
		{"GET", "/v1/refunds/rfd_1/transfer_reversal", "", ""},
		{"GET", "/v1/transfers/xfr_1/reversals", "", ""},
	})
	if key := f.reqs()[1].Header.Get("Idempotency-Key"); key != "" {
		t.Fatalf("GET sent Idempotency-Key %q", key)
	}

	var ev Event
	if err := json.Unmarshal([]byte(`{"id":"evt_1","object":"event","type":"refund_transfer_reversal.failed","data":{"object":`+refundReversalFailedJSON+`}}`), &ev); err != nil {
		t.Fatal(err)
	}
	if x, err := ev.Data.RefundTransferReversal(); err != nil || ev.Type != "refund_transfer_reversal.failed" || x.Status != RefundTransferReversalFailed ||
		x.RefundID != "rfd_1" || x.PaymentID != "pay_1" || x.FailureMessage != "Insufficient balance at the recipient" || len(x.ReversalIDs) != 1 {
		t.Fatalf("%+v %v", x, err)
	}
}

func TestTransferStatements(t *testing.T) {
	entry := `{"id":"xfe_1","object":"transfer_entry","type":"reversal","recipient_id":"trcp_1","transfer_id":"xfr_1","payment_id":"pay_1","order_id":"ORDER-1","reversal_id":"xfrv_1","refund_id":"rfd_1","amount":-15000,"currency":"INR","description":"Lamp","livemode":false,"created_at":"2026-12-14T00:01:00.000Z"}`
	total := `{"id":"trcp_1:INR","object":"transfer_total","recipient_id":"trcp_1","recipient_name":"Seller A","recipient_reference":"seller-a","currency":"INR","transferred":60000,"transfer_count":2,"reversed":15000,"reversal_count":1,"net":45000,"livemode":false}`
	f := newFake(t, fakeResponse{status: 200, body: `{"object":"list","data":[` + entry + `],"has_more":true,"next_cursor":"xfe_1"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[` + total + `],"has_more":true,"next_cursor":"trcp_1:INR"}`},
		fakeResponse{status: 200, body: `{"object":"list","data":[],"has_more":false,"next_cursor":null}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	el, err := c.Transfers.IterEntries(ctx, &TransferEntryListParams{From: &from, To: &to, RecipientID: "trcp_1"}).All()
	if err != nil || len(el) != 1 || el[0].Type != TransferEntryReversal || el[0].Amount != -15000 || el[0].OrderID != "ORDER-1" ||
		el[0].RefundID != "rfd_1" || el[0].ReversalID != "xfrv_1" || el[0].Description != "Lamp" {
		t.Fatalf("%+v %v", el, err)
	}
	tl, err := c.Transfers.IterTotals(ctx, &TransferTotalListParams{From: &from, To: &to}).All()
	if err != nil || len(tl) != 1 || tl[0].Net != 45000 || tl[0].Transferred != 60000 || tl[0].ReversalCount != 1 || tl[0].RecipientReference != "seller-a" {
		t.Fatalf("%+v %v", tl, err)
	}
	for i, want := range []struct{ path, cursor string }{{"/v1/transfer_entries", ""}, {"/v1/transfer_entries", "xfe_1"}, {"/v1/transfer_totals", ""}, {"/v1/transfer_totals", "trcp_1:INR"}} {
		r := f.reqs()[i]
		q, _ := url.ParseQuery(r.Query)
		got, err := time.Parse(time.RFC3339Nano, q.Get("from"))
		if r.Path != want.path || q.Get("starting_after") != want.cursor || err != nil || !got.Equal(from) {
			t.Fatalf("request %d: %s?%s", i, r.Path, r.Query)
		}
	}
}

func TestRecurringAndPageSplitPlans(t *testing.T) {
	sub := `{"id":"sub_1","object":"subscription","transfers":[{"recipient_id":"trcp_1","percent":87.5}]}`
	page := `{"id":"ppage_1","object":"payment_page","transfers":[{"recipient_id":"trcp_1","percent":87.5}]}`
	f := newFake(t, fakeResponse{status: 201, body: sub}, fakeResponse{status: 200, body: sub},
		fakeResponse{status: 200, body: `{"id":"sub_1","object":"subscription"}`},
		fakeResponse{status: 201, body: `{"id":"pay_1","object":"payment"}`},
		fakeResponse{status: 201, body: page}, fakeResponse{status: 200, body: page},
		fakeResponse{status: 200, body: `{"id":"ppage_1","object":"payment_page"}`})
	c, _ := testClient(f.URL)
	ctx := context.Background()
	plan := []TransferPlanItem{{RecipientID: "trcp_1", Percent: 87.5}}
	s, err := c.Subscriptions.Create(ctx, &SubscriptionCreateParams{CustomerID: "cus_1", PlanID: "plan_1", MandateID: "mdt_1", Transfers: plan})
	if err != nil || len(s.Transfers) != 1 || s.Transfers[0] != plan[0] {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{Transfers: plan}); err != nil {
		t.Fatal(err)
	}
	s, err = c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{RemoveTransfers: true, RemoveCoupon: true, TotalCycles: 3})
	if err != nil || s.Transfers != nil {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := c.Mandates.CreateExecution(ctx, "mdt_1", &MandateExecutionParams{Amount: 50000, OrderID: "o", Transfers: []TransferPlanItem{{RecipientID: "trcp_1", Amount: 2000}}}); err != nil {
		t.Fatal(err)
	}
	p, err := c.PaymentPages.Create(ctx, &PaymentPageCreateParams{Title: "T", Currency: "INR", Transfers: plan,
		Items: []PaymentPageItemInput{{Name: "A", Amount: 100}}})
	if err != nil || len(p.Transfers) != 1 || p.Transfers[0] != plan[0] {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := c.PaymentPages.Update(ctx, "ppage_1", &PaymentPageUpdateParams{Transfers: plan}); err != nil {
		t.Fatal(err)
	}
	if p, err = c.PaymentPages.Update(ctx, "ppage_1", &PaymentPageUpdateParams{RemoveTransfers: true}); err != nil || p.Transfers != nil {
		t.Fatalf("%+v %v", p, err)
	}
	split := `"transfers":[{"recipient_id":"trcp_1","percent":87.5}]`
	checkRequests(t, f, []wantRequest{
		{"POST", "/v1/subscriptions", "", `{"customer_id":"cus_1","plan_id":"plan_1","mandate_id":"mdt_1",` + split + `}`},
		{"PATCH", "/v1/subscriptions/sub_1", "", `{` + split + `}`},
		{"PATCH", "/v1/subscriptions/sub_1", "", `{"coupon":null,"total_cycles":3,"transfers":null}`},
		{"POST", "/v1/mandates/mdt_1/executions", "", `{"amount":50000,"order_id":"o","transfers":[{"recipient_id":"trcp_1","amount":2000}]}`},
		{"POST", "/v1/payment_pages", "", `{"title":"T","currency":"INR","items":[{"name":"A","amount":100}],` + split + `}`},
		{"PATCH", "/v1/payment_pages/ppage_1", "", `{` + split + `}`},
		{"PATCH", "/v1/payment_pages/ppage_1", "", `{"transfers":null}`},
	})
	if _, err := c.Subscriptions.Update(ctx, "sub_1", &SubscriptionUpdateParams{Transfers: plan, RemoveTransfers: true}); err == nil {
		t.Fatal("a plan and its removal were both accepted")
	}
	if _, err := c.PaymentPages.Update(ctx, "ppage_1", &PaymentPageUpdateParams{Transfers: plan, RemoveTransfers: true}); err == nil {
		t.Fatal("a plan and its removal were both accepted")
	}
}

func TestSplitPlansOfLinksItemsAndBatchRefunds(t *testing.T) {
	plan := []TransferPlanItem{{RecipientID: "trcp_1", Percent: 87.5}}
	item := PaymentPageItem{ID: "ppi_1", Name: "Pot", AmountType: ItemAmountFixed, Amount: 100, MaxQuantity: 1, Transfers: plan}
	b, err := json.Marshal(PaymentPageUpdateParams{Items: []PaymentPageItemInput{item.Input()}})
	if want := `{"items":[{"id":"ppi_1","name":"Pot","amount_type":"fixed","amount":100,"max_quantity":1,"transfers":[{"recipient_id":"trcp_1","percent":87.5}]}]}`; err != nil || string(b) != want {
		t.Fatalf("an item sent back lost its plan: %s %v", b, err)
	}
	for want, v := range map[string]any{
		`{"transfers":null}`: PaymentLinkUpdateParams{RemoveTransfers: true},
		`{"transfers":[{"recipient_id":"trcp_1","percent":87.5}]}`: PaymentLinkUpdateParams{Transfers: plan},
		`{"amount":1,"name":"A","transfers":null}`:                 PaymentPageItemInput{Name: "A", Amount: 1, RemoveTransfers: true},
		`{"payment_id":"pay_1","reverse_transfers":true}`:          BatchRefundRow{PaymentID: "pay_1", ReverseTransfers: true},
	} {
		if b, err := json.Marshal(v); err != nil || string(b) != want {
			t.Errorf("%s %v, want %s", b, err, want)
		}
	}
	if _, err := json.Marshal(PaymentLinkUpdateParams{Transfers: plan, RemoveTransfers: true}); err == nil {
		t.Fatal("a plan and its removal were both accepted")
	}
}
