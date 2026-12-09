package cashfree

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Payouts and reconciliation [Verified 2026-12-08: settlement-reconciliation/get-all-settlements,
// settlement-reconciliation/settlement-reconciliation and pg-reconciliation/pg-reconciliation].
//
// These three calls always use reconAPIVersion: older versions return other shapes. Amounts are
// decimal rupees (the docs name no unit; their examples have paise). What start_date and end_date
// compare with is not documented either.

const (
	reconAPIVersion = "2026-01-01"
	reconPageSize   = 500 // at most 1000; an account can have a lower maximum
	reconMaxBody    = 16 << 20
)

type reconQuery struct {
	Pagination reconPagination `json:"pagination"`
	Filters    reconFilters    `json:"filters"`
}

type reconPagination struct {
	Limit  int     `json:"limit"`
	Cursor *string `json:"cursor"` // null for the first page
}

type reconFilters struct {
	StartDate     string  `json:"start_date,omitempty"`
	EndDate       string  `json:"end_date,omitempty"`
	SettlementIDs []int64 `json:"cf_settlement_ids,omitempty"`
}

type cfSettlement struct {
	ID               flexID      `json:"cf_settlement_id"`
	Status           string      `json:"status"`
	UTR              string      `json:"settlement_utr"`
	InitiatedOn      string      `json:"settlement_initiated_on"`
	ProcessedOn      string      `json:"settlement_processed_on"`
	AmountSettled    json.Number `json:"amount_settled"`
	SettlementCharge json.Number `json:"settlement_charge"`
	SettlementTax    json.Number `json:"settlement_tax"`
}

// reconEvent is an item of both reconciliation calls. refund_details is an array in one and an
// object in the other.
type reconEvent struct {
	Event struct {
		ID               flexID      `json:"event_id"`
		Type             string      `json:"event_type"`
		Status           string      `json:"event_status"`
		SaleType         string      `json:"sale_type"`
		Time             string      `json:"event_time"`
		Currency         string      `json:"event_currency"`
		Amount           json.Number `json:"event_amount"`
		SettlementAmount json.Number `json:"event_settlement_amount"`
		Charge           json.Number `json:"event_service_charge"`
		Tax              json.Number `json:"event_service_tax"`
	} `json:"event_details"`
	Order struct {
		OrderID  string      `json:"order_id"`
		Amount   json.Number `json:"order_amount"`
		Currency string      `json:"order_currency"`
	} `json:"order_details"`
	Payment struct {
		ID            flexID `json:"cf_payment_id"`
		BankReference string `json:"bank_reference"`
	} `json:"payment_details"`
	Settlement struct {
		ID   flexID `json:"cf_settlement_id"`
		Date string `json:"settlement_date"`
	} `json:"settlement_details"`
	Refund refundDetails `json:"refund_details"`
}

type refundDetails struct{ RefundID string }

func (r *refundDetails) UnmarshalJSON(b []byte) error {
	type item struct {
		RefundID string `json:"refund_id"`
	}
	var one item
	if strings.HasPrefix(strings.TrimSpace(string(b)), "[") {
		var many []item
		if err := json.Unmarshal(b, &many); err != nil {
			return err
		}
		if len(many) > 0 {
			one = many[0]
		}
	} else if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	r.RefundID = one.RefundID
	return nil
}

// reconKinds maps event types; others are adjustments.
var reconKinds = map[string]sdk.TxnKind{
	"PAYMENT": sdk.TxnPayment, "REFUND": sdk.TxnRefund, "REFUND_REVERSAL": sdk.TxnAdjustment,
	"DISPUTE": sdk.TxnChargeback, "DISPUTE_REVERSAL": sdk.TxnChargebackReversal,
	"CHARGEBACK": sdk.TxnChargeback, "CHARGEBACK_REVERSAL": sdk.TxnChargebackReversal,
	"OTHER_ADJUSTMENT": sdk.TxnAdjustment,
}

// reconCall posts one page request. An empty cursor, the same cursor again or a page without
// items is the end: the docs do not say how the last page looks. Items that cannot be read are
// counted and left out, so that one of them does not stop a whole report.
func reconCall[T any](ctx context.Context, a *Adapter, conn sdk.Connection, op, path string, f reconFilters, cursor string) (items []T, next string, unreadable int, err error) {
	q := reconQuery{Pagination: reconPagination{Limit: reconPageSize}, Filters: f}
	if cursor != "" {
		q.Pagination.Cursor = &cursor
	}
	var out struct {
		Cursor string            `json:"cursor"`
		Data   []json.RawMessage `json:"data"`
	}
	if err := a.callMax(ctx, conn, op, "POST", path, q, map[string]string{"x-api-version": reconAPIVersion}, &out, reconMaxBody); err != nil {
		return nil, "", 0, err
	}
	if out.Cursor == cursor || len(out.Data) == 0 {
		out.Cursor = ""
	}
	for _, raw := range out.Data {
		var item T
		if json.Unmarshal(raw, &item) != nil {
			unreadable++
			continue
		}
		items = append(items, item)
	}
	return items, out.Cursor, unreadable, nil
}

func reconRange(from, to time.Time) reconFilters {
	return reconFilters{StartDate: from.UTC().Format(time.RFC3339), EndDate: to.UTC().Format(time.RFC3339)}
}

// ListSettlements implements sdk.SettlementReporter over POST /settlements. amount_settled is
// what the bank gets; settlement_charge and settlement_tax are the price of an instant payout.
func (a *Adapter) ListSettlements(ctx context.Context, conn sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	items, next, unreadable, err := reconCall[cfSettlement](ctx, a, conn, "list_settlements", "/settlements", reconRange(q.From, q.To), q.Cursor)
	if err != nil {
		return sdk.SettlementPage{}, err
	}
	page := sdk.SettlementPage{NextCursor: next, Unreadable: unreadable}
	for _, s := range items {
		if s.ID == "" {
			continue
		}
		net, fee, tax, err := amounts("INR", s.AmountSettled, s.SettlementCharge, s.SettlementTax)
		if err != nil {
			page.Unreadable++
			continue
		}
		at := parseTime(s.ProcessedOn)
		if at.IsZero() {
			at = parseTime(s.InitiatedOn)
		}
		page.Items = append(page.Items, sdk.Settlement{ProviderSettlementID: string(s.ID), Amount: sdk.Money{Amount: net + fee + tax, Currency: "INR"},
			Fee: fee, Tax: tax, Net: net, UTR: s.UTR, Status: s.Status, SettledAt: at})
	}
	return page, nil
}

// ListSettlementItems implements sdk.SettlementReporter over POST /settlement/recon.
func (a *Adapter) ListSettlementItems(ctx context.Context, conn sdk.Connection, settlementID, cursor string) (sdk.SettlementItemPage, error) {
	id, err := strconv.ParseInt(settlementID, 10, 64)
	if err != nil {
		return sdk.SettlementItemPage{}, badRequest("settlement id must be a number")
	}
	items, next, unreadable, err := reconCall[reconEvent](ctx, a, conn, "list_settlements", "/settlement/recon", reconFilters{SettlementIDs: []int64{id}}, cursor)
	if err != nil {
		return sdk.SettlementItemPage{}, err
	}
	page := sdk.SettlementItemPage{NextCursor: next, Unreadable: unreadable}
	for _, e := range items {
		rec, err := e.record()
		if err != nil {
			page.Unreadable++
			continue
		}
		rec.SettlementID = settlementID
		page.Items = append(page.Items, rec)
	}
	return page, nil
}

// ListTransactions implements sdk.TransactionLister over POST /recon. Payments that did not
// succeed are left out: they are single tries, and the customer can still pay the order.
func (a *Adapter) ListTransactions(ctx context.Context, conn sdk.Connection, q sdk.TxnQuery) (sdk.TxnPage, error) {
	items, next, unreadable, err := reconCall[reconEvent](ctx, a, conn, "list_transactions", "/recon", reconRange(q.From, q.To), q.Cursor)
	if err != nil {
		return sdk.TxnPage{}, err
	}
	page := sdk.TxnPage{NextCursor: next, Unreadable: unreadable}
	for _, e := range items {
		if e.Event.Type == "PAYMENT" && e.Event.Status != "SUCCESS" {
			continue
		}
		rec, err := e.record()
		if err != nil {
			page.Unreadable++
			continue
		}
		page.Items = append(page.Items, rec)
	}
	return page, nil
}

func (e reconEvent) record() (sdk.TxnRecord, error) {
	cur := e.Event.Currency
	if cur == "" {
		cur = "INR"
	}
	kind, ok := reconKinds[e.Event.Type]
	if !ok {
		kind = sdk.TxnAdjustment
	}
	amount, net, fee, err := amounts(cur, e.Event.Amount, e.Event.SettlementAmount, e.Event.Charge)
	if err != nil {
		return sdk.TxnRecord{}, err
	}
	tax, err := amountOf(e.Event.Tax, cur)
	if err != nil {
		return sdk.TxnRecord{}, err
	}
	// The sign is in sale_type.
	amount, net = max(amount, -amount), max(net, -net)
	if strings.EqualFold(e.Event.SaleType, "DEBIT") {
		net = -net
	}
	rec := sdk.TxnRecord{SourceKey: e.Event.Type + ":" + string(e.Event.ID), Kind: kind, ProviderPaymentID: string(e.Payment.ID),
		SettlementID: string(e.Settlement.ID), BankReference: e.Payment.BankReference, Amount: sdk.Money{Amount: amount, Currency: cur},
		Fee: fee, Tax: tax, Net: net, StatusRaw: e.Event.Status, OccurredAt: parseTime(e.Event.Time), SettledAt: parseTime(e.Settlement.Date)}
	if e.Event.ID == "" {
		rec.SourceKey = strings.Join([]string{e.Event.Type, rec.ProviderPaymentID, e.Refund.RefundID, e.Event.Time}, ":")
	}
	switch kind {
	case sdk.TxnPayment:
		rec.ProviderReference, rec.State = e.Order.OrderID, string(sdk.AttemptSucceeded)
		// What the customer paid can include a service fee, which is not part of the order.
		if limit, err := amountOf(e.Order.Amount, cur); err == nil && limit > 0 && rec.Amount.Amount > limit &&
			(e.Order.Currency == "" || e.Order.Currency == cur) {
			rec.Amount.Amount = limit
		}
	case sdk.TxnRefund:
		rec.ProviderReference = e.Refund.RefundID
		switch e.Event.Status {
		case "SUCCESS":
			rec.State = string(sdk.RefundSucceeded)
		case "CANCELLED":
			rec.State = string(sdk.RefundCancelled)
		case "FAILED":
			rec.State = string(sdk.RefundFailed)
		default:
			rec.State = string(sdk.RefundProcessing)
		}
	}
	return rec, nil
}

func amounts(cur string, a, b, c json.Number) (x, y, z int64, err error) {
	if x, err = amountOf(a, cur); err == nil {
		if y, err = amountOf(b, cur); err == nil {
			z, err = amountOf(c, cur)
		}
	}
	return x, y, z, err
}
