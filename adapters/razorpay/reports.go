package razorpay

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

const pageSize = 100 // documented maximum for orders/refunds/settlements listings [Verified 2026-12]

// ist is India Standard Time (no DST), used for the date-keyed settlement recon API.
var ist = time.FixedZone("IST", 5*3600+1800)

// ListTransactions pulls payments (via orders with expand[]=payments, so each payment carries
// our reference as the order receipt) and then refunds created in [From, To).
//
// Cursor format: "o:<skip>" while paging orders, then "r:<skip>" while paging refunds.
// Limitation: payments are selected by their order's creation time [Unverified whether the
// orders listing filters on created_at; documented params are from/to].
func (a *Adapter) ListTransactions(ctx context.Context, conn sdk.Connection, q sdk.TxnQuery) (sdk.TxnPage, error) {
	phase, skip, err := parseCursor(q.Cursor)
	if err != nil {
		return sdk.TxnPage{}, err
	}
	params := map[string]string{"count": strconv.Itoa(pageSize), "skip": strconv.Itoa(skip)}
	if !q.From.IsZero() {
		params["from"] = strconv.FormatInt(q.From.Unix(), 10)
	}
	if !q.To.IsZero() {
		params["to"] = strconv.FormatInt(q.To.Unix(), 10)
	}
	var page sdk.TxnPage
	switch phase {
	case "o":
		params["expand[]"] = "payments"
		var c collection
		if err := a.call(ctx, conn, "list_transactions", "GET", "/v1/orders", params, nil, nil, &c); err != nil {
			return sdk.TxnPage{}, err
		}
		orders, err := decodeItems[order](&c)
		if err != nil {
			return sdk.TxnPage{}, sdk.ProtocolError(200, fmt.Errorf("razorpay list_transactions: decode orders: %w", err))
		}
		for _, o := range orders {
			ps, err := decodeItems[payment](o.Payments)
			if err != nil {
				return sdk.TxnPage{}, sdk.ProtocolError(200, fmt.Errorf("razorpay list_transactions: decode payments: %w", err))
			}
			for _, p := range ps {
				page.Items = append(page.Items, paymentTxn(o, p))
			}
		}
		if len(orders) == pageSize {
			page.NextCursor = "o:" + strconv.Itoa(skip+pageSize)
		} else {
			page.NextCursor = "r:0"
		}
	case "r":
		var c collection
		if err := a.call(ctx, conn, "list_transactions", "GET", "/v1/refunds", params, nil, nil, &c); err != nil {
			return sdk.TxnPage{}, err
		}
		refunds, err := decodeItems[refund](&c)
		if err != nil {
			return sdk.TxnPage{}, sdk.ProtocolError(200, fmt.Errorf("razorpay list_transactions: decode refunds: %w", err))
		}
		for _, r := range refunds {
			page.Items = append(page.Items, refundTxn(r))
		}
		if len(refunds) == pageSize {
			page.NextCursor = "r:" + strconv.Itoa(skip+pageSize)
		}
	}
	return page, nil
}

func parseCursor(c string) (string, int, error) {
	if c == "" {
		return "o", 0, nil
	}
	phase, n, ok := strings.Cut(c, ":")
	skip, err := strconv.Atoi(n)
	if !ok || err != nil || skip < 0 || (phase != "o" && phase != "r") {
		return "", 0, badRequest("invalid cursor")
	}
	return phase, skip, nil
}

func paymentTxn(o order, p payment) sdk.TxnRecord {
	st := p.state()
	rec := sdk.TxnRecord{
		SourceKey: p.ID, Kind: sdk.TxnPayment, ProviderReference: o.Receipt, ProviderPaymentID: p.ID,
		BankReference: acquirerString(p.AcquirerData, "rrn"),
		Amount:        sdk.Money{Amount: p.Amount, Currency: p.Currency},
		StatusRaw:     p.Status, State: string(st), OccurredAt: unixTime(p.CreatedAt),
	}
	if p.Fee != nil {
		rec.Fee = *p.Fee
		if p.Tax != nil {
			rec.Tax = *p.Tax
			rec.Fee -= *p.Tax // fee includes GST [Verified 2026-12]
		}
	}
	if st == sdk.AttemptSucceeded {
		rec.Net = p.Amount - rec.Fee - rec.Tax
	}
	if isRegistration(o.Receipt) {
		rec.Kind = sdk.TxnAdjustment // the ₹1 of a mandate registration is no PayMesh payment
	}
	return rec
}

func refundTxn(r refund) sdk.TxnRecord {
	st, ok := refundStatusMap.Lookup(r.Status)
	if !ok {
		st = sdk.RefundUnknown
	}
	return sdk.TxnRecord{
		SourceKey: r.ID, Kind: sdk.TxnRefund, ProviderReference: r.Receipt, ProviderPaymentID: r.PaymentID,
		ProviderRefundID: r.ID, BankReference: acquirerString(r.AcquirerData, "arn"),
		Amount:    sdk.Money{Amount: r.Amount, Currency: r.Currency},
		Net:       -r.Amount,
		StatusRaw: r.Status, State: string(st), OccurredAt: unixTime(r.CreatedAt),
	}
}

type settlement struct {
	ID        string `json:"id"`
	Amount    int64  `json:"amount"`
	Currency  string `json:"currency"`
	Status    string `json:"status"`
	Fees      int64  `json:"fees"`
	Tax       int64  `json:"tax"`
	UTR       string `json:"utr"`
	CreatedAt int64  `json:"created_at"`
}

// ListSettlements pages GET /v1/settlements. Cursor is the numeric skip.
//
// `amount` is the amount settled, after fees; `fees` and `tax` are 0 for a normal settlement and
// hold only what an on-demand settlement cost [Verified 2026-12-08:
// https://razorpay.com/docs/api/settlements/entity]. The fees of the payments are in the recon.
func (a *Adapter) ListSettlements(ctx context.Context, conn sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	skip := 0
	if q.Cursor != "" {
		n, err := strconv.Atoi(q.Cursor)
		if err != nil || n < 0 {
			return sdk.SettlementPage{}, badRequest("invalid cursor")
		}
		skip = n
	}
	params := map[string]string{"count": strconv.Itoa(pageSize), "skip": strconv.Itoa(skip)}
	if !q.From.IsZero() {
		params["from"] = strconv.FormatInt(q.From.Unix(), 10)
	}
	if !q.To.IsZero() {
		params["to"] = strconv.FormatInt(q.To.Unix(), 10)
	}
	var c collection
	if err := a.call(ctx, conn, "list_settlements", "GET", "/v1/settlements", params, nil, nil, &c); err != nil {
		return sdk.SettlementPage{}, err
	}
	items, err := decodeItems[settlement](&c)
	if err != nil {
		return sdk.SettlementPage{}, sdk.ProtocolError(200, fmt.Errorf("razorpay list_settlements: decode: %w", err))
	}
	var page sdk.SettlementPage
	for _, s := range items {
		if s.Currency == "" {
			s.Currency = "INR" // not part of the documented entity
		}
		page.Items = append(page.Items, sdk.Settlement{
			ProviderSettlementID: s.ID,
			Amount:               sdk.Money{Amount: s.Amount + s.Fees, Currency: s.Currency},
			Fee:                  s.Fees - s.Tax,
			Tax:                  s.Tax,
			Net:                  s.Amount,
			UTR:                  s.UTR,
			Status:               s.Status,
			SettledAt:            unixTime(s.CreatedAt),
		})
	}
	if len(items) == pageSize {
		page.NextCursor = strconv.Itoa(skip + pageSize)
	}
	return page, nil
}

type reconItem struct {
	EntityID      string `json:"entity_id"`
	Type          string `json:"type"`
	Debit         int64  `json:"debit"`
	Credit        int64  `json:"credit"`
	Amount        int64  `json:"amount"`
	Currency      string `json:"currency"`
	Fee           int64  `json:"fee"`
	Tax           int64  `json:"tax"`
	Settled       bool   `json:"settled"`
	CreatedAt     int64  `json:"created_at"`
	SettledAt     int64  `json:"settled_at"`
	SettlementID  string `json:"settlement_id"`
	PaymentID     string `json:"payment_id"`
	SettlementUTR string `json:"settlement_utr"`
	OrderID       string `json:"order_id"`
	OrderReceipt  string `json:"order_receipt"`
}

// reconTypes maps recon item types [Verified 2026-12: payment, refund, transfer, adjustment].
var reconTypes = map[string]sdk.TxnKind{
	"payment": sdk.TxnPayment, "refund": sdk.TxnRefund,
	"transfer": sdk.TxnAdjustment, "adjustment": sdk.TxnAdjustment,
}

const reconPageSize = 1000 // documented maximum count for the recon API [Verified 2026-12]

// ListSettlementItems returns the transactions of one settlement. Razorpay's recon API is
// keyed by date, not settlement ID, so the adapter fetches the settlement, queries the recon
// for its creation day and filters by settlement_id. The documented samples have the recon's
// settled_at equal to the settlement's created_at; that `day` is in IST is [Unverified]. Cursor is the numeric skip into that day's recon.
func (a *Adapter) ListSettlementItems(ctx context.Context, conn sdk.Connection, settlementID string, cursor string) (sdk.SettlementItemPage, error) {
	if settlementID == "" {
		return sdk.SettlementItemPage{}, badRequest("settlement id required")
	}
	skip := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return sdk.SettlementItemPage{}, badRequest("invalid cursor")
		}
		skip = n
	}
	var s settlement
	if err := a.call(ctx, conn, "list_settlements", "GET", "/v1/settlements/"+url.PathEscape(settlementID), nil, nil, nil, &s); err != nil {
		return sdk.SettlementItemPage{}, err
	}
	day := unixTime(s.CreatedAt).In(ist)
	params := map[string]string{
		"year": strconv.Itoa(day.Year()), "month": fmt.Sprintf("%02d", int(day.Month())), "day": strconv.Itoa(day.Day()),
		"count": strconv.Itoa(reconPageSize), "skip": strconv.Itoa(skip),
	}
	var c collection
	if err := a.call(ctx, conn, "list_settlements", "GET", "/v1/settlements/recon/combined", params, nil, nil, &c); err != nil {
		return sdk.SettlementItemPage{}, err
	}
	items, err := decodeItems[reconItem](&c)
	if err != nil {
		return sdk.SettlementItemPage{}, sdk.ProtocolError(200, fmt.Errorf("razorpay list_settlements: decode recon: %w", err))
	}
	var page sdk.SettlementItemPage
	for _, it := range items {
		if it.SettlementID != settlementID {
			continue
		}
		kind, ok := reconTypes[it.Type]
		if !ok {
			kind = sdk.TxnAdjustment
		}
		rec := sdk.TxnRecord{
			SourceKey: it.EntityID, Kind: kind, SettlementID: it.SettlementID, BankReference: it.SettlementUTR,
			Amount: sdk.Money{Amount: it.Amount, Currency: it.Currency},
			Fee:    it.Fee - it.Tax, Tax: it.Tax, Net: it.Credit - it.Debit,
			StatusRaw: it.Type, OccurredAt: unixTime(it.CreatedAt), SettledAt: unixTime(it.SettledAt),
		}
		if kind == sdk.TxnPayment && isRegistration(it.OrderReceipt) {
			rec.Kind, kind = sdk.TxnAdjustment, sdk.TxnAdjustment
		}
		switch kind {
		case sdk.TxnPayment:
			rec.ProviderPaymentID, rec.ProviderReference = it.EntityID, it.OrderReceipt
		case sdk.TxnRefund:
			rec.ProviderRefundID, rec.ProviderPaymentID = it.EntityID, it.PaymentID
		}
		page.Items = append(page.Items, rec)
	}
	if len(items) == reconPageSize {
		page.NextCursor = strconv.Itoa(skip + reconPageSize)
	}
	return page, nil
}
