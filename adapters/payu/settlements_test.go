package payu

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
	"github.com/paymesh/paymesh/adapters/sdk/testkit"
)

// Responses follow the samples of PayU's reference/settlement-detail-range-api.
func TestPayouts(t *testing.T) {
	txnid, token := mustCompact(t, attemptRef, txnidMaxLen), mustCompact(t, refundRef, refundTokenMaxLen)
	body := `{"status":0,"message":"","result":{"page":1,"size":100,"totalCount":101,"data":[{"settlementId":"9001","settlementCompletedDate":"2026-12-03 02:51:22.000000",
		"settlementAmount":"1353.00","utrNumber":"UTR9","settlementCurrency":"INR","transaction":[
		{"action":"capture","payuId":"403993715531077182","requestId":"1","transactionAmount":"2500.0","merchantServiceFee":"0.00000","merchantServiceTax":"0.00000","totalProcessingFee":"49.99700","totalServiceTax":"9.00100",
		 "merchantNetAmount":"2441.00","merchantTransactionId":"` + txnid + `","transactionDate":"2026-12-02 10:00:00"},
		{"action":"refund","payuId":"403993715531077182","requestId":"2","transactionAmount":"2500.0","requestedAmount":"100.00","merchantNetAmount":"100.00","token":"` + token + `"},
		{"action":"ADJ_debit","payuId":"5","requestId":"3","transactionAmount":"987.31","merchantNetAmount":"0"},
		{"action":"chargebackreversal","payuId":"6","requestId":"4","transactionAmount":"-0.69","merchantNetAmount":"-0.69"},
		{"action":"chargeback","payuId":"6","requestId":"5","transactionAmount":"1.38","merchantNetAmount":"1.38"},
		{"action":"capture","payuId":"7","requestId":"6","transactionAmount":"n/a"}, "?"]}, {"settlementId":"9002","settlementAmount":"n/a"}]}}`
	ps := testkit.NewProviderServer(t)
	answer := func(c testkit.Call) (int, http.Header, []byte) {
		sig := sdk.SHA512Hex("|" + c.Header.Get("Date") + "|" + creds()[credSalt])
		if !strings.Contains(c.Header.Get("Authorization"), `signature="`+sig+`"`) || c.Query.Get("dateTo") == "" {
			return 200, nil, []byte(`{"status":1,"message":"Unauthorized: Invalid signature","result":null}`)
		}
		if c.Query.Get("dateFrom") == "2026-12-01" && c.Query.Get("page") == "1" {
			return 200, nil, []byte(body)
		}
		return 200, nil, []byte(`{"status":1,"message":"No data found","result":"No data found"}`)
	}
	ps.Handle("GET", "/settlement/range", answer)
	a, conn, ctx := New(), newConn(ps, nil), context.Background()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	q := sdk.SettlementQuery{From: from, To: from.AddDate(0, 0, 30)}
	var got []sdk.Settlement
	var cursors []string
	unreadable := 0
	for range 10 {
		p, err := a.ListSettlements(ctx, conn, q)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Items...)
		unreadable += p.Unreadable
		if q.Cursor = p.NextCursor; q.Cursor == "" {
			break
		}
		cursors = append(cursors, q.Cursor)
	}
	// Three days a request, every page, and no day after today (4 December).
	if strings.Join(cursors, " ") != "2026-12-01:2 2026-12-04:1" {
		t.Errorf("cursors %v", cursors)
	}
	if len(got) != 1 || unreadable != 3 || !got[0].ItemsIncluded || got[0].Net != 135300 || got[0].UTR != "UTR9" ||
		!got[0].SettledAt.Equal(time.Date(2026, 12, 2, 21, 21, 22, 0, time.UTC)) {
		t.Fatalf("payouts %+v", got)
	}
	var sum int64
	for _, it := range got[0].Items {
		sum += it.Net
	}
	it := got[0].Items
	if len(it) != 5 || sum != 135300 {
		t.Fatalf("%d items, net %d: %+v", len(it), sum, it)
	}
	if it[0].Kind != sdk.TxnPayment || it[0].ProviderReference != attemptRef || it[0].Fee != 5000 || it[0].Tax != 900 || it[0].Amount.Amount != 250000 {
		t.Errorf("payment %+v", it[0])
	}
	if it[1].Kind != sdk.TxnRefund || it[1].ProviderReference != refundRef || it[1].ProviderRefundID != "2" || it[1].Amount.Amount != 10000 {
		t.Errorf("refund %+v", it[1])
	}
	if _, err := a.ListSettlementItems(ctx, conn, "9001", ""); sdk.AsAdapterError(err) == nil || sdk.AsAdapterError(err).Class != sdk.ErrUnsupported {
		t.Errorf("items: %v", err)
	}
	if _, err := a.ListSettlements(ctx, conn, sdk.SettlementQuery{From: from, Cursor: "x"}); err == nil {
		t.Error("bad cursor accepted")
	}
	ps2 := testkit.NewProviderServer(t)
	ps2.Handle("GET", "/settlement/range", testkit.JSON(401, map[string]any{"status": 1, "message": "Unauthorized: Invalid signature"}))
	if _, err := a.ListSettlements(ctx, newConn(ps2, nil), q); sdk.AsAdapterError(err).Class != sdk.ErrAuthentication {
		t.Errorf("wrong salt: %v", err)
	}
}
