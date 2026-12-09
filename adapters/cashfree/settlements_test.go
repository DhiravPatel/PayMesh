package cashfree

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

func event(typ, id, sale, status string, amount, settled string, more string) string {
	return `{"event_details":{"event_id":"` + id + `","event_type":"` + typ + `","sale_type":"` + sale + `","event_status":"` + status + `","event_currency":"INR",
		"event_amount":` + amount + `,"event_settlement_amount":` + settled + `,"event_service_charge":5,"event_service_tax":0.9,"event_time":"2026-12-03T10:00:00+05:30"},
		"order_details":{"order_id":"` + attemptRef + `","order_amount":250},"payment_details":{"cf_payment_id":"77","bank_reference":"RRN1"},
		"settlement_details":{"cf_settlement_id":1639775422,"settlement_date":"2026-12-04T09:00:00+05:30"}` + more + `}`
}

// Responses follow the 2026-01-01 samples of Cashfree's reference.
func TestPayouts(t *testing.T) {
	ps := testkit.NewProviderServer(t)
	reply := func(first, second string) testkit.Route {
		return func(c testkit.Call) (int, http.Header, []byte) {
			var q struct {
				Pagination struct {
					Limit  int
					Cursor *string
				}
			}
			if err := json.Unmarshal(c.Body, &q); err != nil || c.Header.Get("x-api-version") != "2026-01-01" || q.Pagination.Limit == 0 {
				return 400, nil, []byte(`{}`)
			}
			if q.Pagination.Cursor == nil {
				return 200, nil, []byte(first)
			}
			return 200, nil, []byte(second)
		}
	}
	end := `{"cursor":"c1","limit":500,"data":[]}`
	ps.Handle("POST", "/pg/settlements", reply(`{"cursor":null,"limit":500,"data":[
		{"cf_settlement_id":"1639775422","status":"SUCCESS","settlement_utr":"PGI45406","settlement_initiated_on":"2026-12-04T08:00:00+05:30",
		 "settlement_processed_on":"2026-12-04T09:00:00+05:30","payment_amount":250,"adjustment":-100,"settlement_charge":2,"settlement_tax":0.36,"amount_settled":135.84},
		{"cf_settlement_id":"2","status":"PENDING_WITH_BANK","settlement_processed_on":"","settlement_initiated_on":"2026-12-04T08:00:00+05:30","amount_settled":1},
		{"cf_settlement_id":"3","amount_settled":""}, {"cf_settlement_id":"4","amount_settled":1.001}]}`, end))
	ps.Handle("POST", "/pg/settlement/recon", reply(`{"cursor":"c1","data":[`+
		event("PAYMENT", "1", "CREDIT", "SUCCESS", "255.9", "244.1", "")+`,`+
		event("REFUND", "2", "DEBIT", "SUCCESS", "100", "100", `,"refund_details":[{"refund_id":"`+refundRef+`"}]`)+`,`+
		event("PAYMENT", "9", "CREDIT", "SUCCESS", "1.001", "1", "")+`,`+event("CHARGEBACK_REVERSAL", "3", "CREDIT", "SUCCESS", "1", "1", "")+`]}`, end))
	ps.Handle("POST", "/pg/recon", reply(`{"cursor":"c1","data":[`+
		event("PAYMENT", "1", "CREDIT", "SUCCESS", "250", "244.1", "")+`,`+event("PAYMENT", "4", "CREDIT", "FAILED", "250", "0", "")+`,`+
		event("REFUND", "2", "DEBIT", "PENDING", "100", "100", `,"refund_details":{"refund_id":"`+refundRef+`"}`)+`]}`, end))
	a, conn, ctx := New(), newConn(ps, nil), context.Background()

	p, err := a.ListSettlements(ctx, conn, sdk.SettlementQuery{From: t0.AddDate(0, 0, -1), To: t0})
	if err != nil || len(p.Items) != 2 || p.Unreadable != 2 || p.NextCursor != "" {
		t.Fatalf("payouts %+v %v", p, err)
	}
	s := p.Items[0]
	if s.ProviderSettlementID != "1639775422" || s.Net != 13584 || s.Fee != 200 || s.Tax != 36 || s.Amount.Amount != 13820 || s.UTR != "PGI45406" ||
		!s.SettledAt.Equal(time.Date(2026, 12, 4, 3, 30, 0, 0, time.UTC)) || p.Items[1].SettledAt.IsZero() {
		t.Fatalf("payout %+v", s)
	}
	items, err := a.ListSettlementItems(ctx, conn, "1639775422", "")
	if err != nil || len(items.Items) != 3 || items.Unreadable != 1 || items.NextCursor != "c1" {
		t.Fatalf("items %+v %v", items, err)
	}
	pay, rfd, rev := items.Items[0], items.Items[1], items.Items[2]
	// The customer also paid a service fee of 5.90, which is not part of the order.
	if pay.Kind != sdk.TxnPayment || pay.Amount.Amount != 25000 || pay.Net != 24410 || pay.Fee != 500 || pay.Tax != 90 || pay.ProviderReference != attemptRef ||
		pay.ProviderPaymentID != "77" || pay.SettlementID != "1639775422" {
		t.Errorf("payment %+v", pay)
	}
	if rfd.Kind != sdk.TxnRefund || rfd.Net != -10000 || rfd.ProviderReference != refundRef || rfd.State != string(sdk.RefundSucceeded) {
		t.Errorf("refund %+v", rfd)
	}
	if rev.Kind != sdk.TxnChargebackReversal || rev.Net != 100 {
		t.Errorf("reversal %+v", rev)
	}
	if items, err = a.ListSettlementItems(ctx, conn, "1639775422", "c1"); err != nil || len(items.Items) != 0 || items.NextCursor != "" {
		t.Errorf("last page %+v %v", items, err)
	}
	txns, err := a.ListTransactions(ctx, conn, sdk.TxnQuery{From: t0.AddDate(0, 0, -1), To: t0})
	if err != nil || len(txns.Items) != 2 || txns.Items[1].ProviderReference != refundRef || txns.Items[1].State != string(sdk.RefundProcessing) {
		t.Errorf("transactions %+v %v: a failed try does not end the order", txns, err)
	}
	if _, err := a.ListSettlementItems(ctx, conn, "x", ""); err == nil {
		t.Error("bad settlement id accepted")
	}
}
