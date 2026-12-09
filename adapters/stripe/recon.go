package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Reconciliation via balance transactions (TransactionLister) and payouts (SettlementReporter)
// (https://docs.stripe.com/api/balance_transactions/list; the payout filter works only for
// automatic payouts).

const pageSize = "100"

type balanceTxn struct {
	ID                string          `json:"id"`
	Amount            int64           `json:"amount"`
	Fee               int64           `json:"fee"`
	Net               int64           `json:"net"`
	Currency          string          `json:"currency"`
	Type              string          `json:"type"`
	ReportingCategory string          `json:"reporting_category"`
	Status            string          `json:"status"`
	Created           int64           `json:"created"`
	AvailableOn       int64           `json:"available_on"`
	Source            json.RawMessage `json:"source"`
}

type txnSource struct {
	ID            string            `json:"id"`
	Object        string            `json:"object"`
	Status        string            `json:"status"`
	PaymentIntent json.RawMessage   `json:"payment_intent"`
	Amount        int64             `json:"amount"`
	Currency      string            `json:"currency"`
	Metadata      map[string]string `json:"metadata"`
}

type payout struct {
	ID          string `json:"id"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	Status      string `json:"status"`
	ArrivalDate int64  `json:"arrival_date"`
	Automatic   *bool  `json:"automatic"`
	Created     int64  `json:"created"`
	TraceID     *struct {
		Value string `json:"value"`
	} `json:"trace_id"`
}

// ListTransactions implements sdk.TransactionLister over /v1/balance_transactions. Amounts
// are in the balance (settlement) currency and keep Stripe's sign (refunds and fees negative).
func (a *Adapter) ListTransactions(ctx context.Context, conn sdk.Connection, q sdk.TxnQuery) (sdk.TxnPage, error) {
	v := url.Values{"limit": {pageSize}, "expand[]": {"data.source"}}
	setRange(v, q.From, q.To)
	if q.Cursor != "" {
		v.Set("starting_after", q.Cursor)
	}
	items, next, err := a.listBalance(ctx, conn, v, "")
	return sdk.TxnPage{Items: items, NextCursor: next}, err
}

// ListSettlements implements sdk.SettlementReporter over /v1/payouts.
func (a *Adapter) ListSettlements(ctx context.Context, conn sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	v := url.Values{"limit": {pageSize}}
	setRange(v, q.From, q.To)
	if q.Cursor != "" {
		v.Set("starting_after", q.Cursor)
	}
	_, body, err := a.call(ctx, conn, http.MethodGet, "/v1/payouts", v, "")
	if err != nil {
		return sdk.SettlementPage{}, err
	}
	var list struct {
		Data    []payout `json:"data"`
		HasMore bool     `json:"has_more"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return sdk.SettlementPage{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable payout list"))
	}
	page := sdk.SettlementPage{Items: make([]sdk.Settlement, 0, len(list.Data))}
	for _, p := range list.Data {
		m, err := fromStripeAmount(p.Amount, p.Currency)
		if err != nil {
			return sdk.SettlementPage{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: payout amount not convertible"))
		}
		s := sdk.Settlement{ProviderSettlementID: p.ID, Amount: m, Net: m.Amount, Status: p.Status,
			SettledAt: time.Unix(p.ArrivalDate, 0).UTC()}
		// Stripe does not tell which payments a manual payout consists of, and refuses the question.
		s.ItemsIncluded = p.Automatic != nil && !*p.Automatic
		if p.TraceID != nil {
			s.UTR = p.TraceID.Value
		}
		page.Items = append(page.Items, s)
	}
	if list.HasMore && len(list.Data) > 0 {
		page.NextCursor = list.Data[len(list.Data)-1].ID
	}
	return page, nil
}

// ListSettlementItems implements sdk.SettlementReporter: balance transactions of one payout.
func (a *Adapter) ListSettlementItems(ctx context.Context, conn sdk.Connection, settlementID, cursor string) (sdk.SettlementItemPage, error) {
	if settlementID == "" {
		return sdk.SettlementItemPage{}, badRequest("settlement id required")
	}
	v := url.Values{"limit": {pageSize}, "expand[]": {"data.source"}, "payout": {settlementID}}
	if cursor != "" {
		v.Set("starting_after", cursor)
	}
	items, next, err := a.listBalance(ctx, conn, v, settlementID)
	return sdk.SettlementItemPage{Items: items, NextCursor: next}, err
}

func (a *Adapter) listBalance(ctx context.Context, conn sdk.Connection, v url.Values, settlementID string) ([]sdk.TxnRecord, string, error) {
	_, body, err := a.call(ctx, conn, http.MethodGet, "/v1/balance_transactions", v, "")
	if err != nil {
		return nil, "", err
	}
	var list struct {
		Data    []balanceTxn `json:"data"`
		HasMore bool         `json:"has_more"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, "", sdk.ProtocolError(http.StatusOK, errors.New("stripe: unparseable balance transaction list"))
	}
	out := make([]sdk.TxnRecord, 0, len(list.Data))
	for _, t := range list.Data {
		if settlementID != "" && t.Type == "payout" {
			continue // the payout's own entry, minus the sum of the others
		}
		rec, err := mapBalanceTxn(t)
		if err != nil {
			return nil, "", err
		}
		rec.SettlementID = settlementID
		out = append(out, rec)
	}
	next := ""
	if list.HasMore && len(list.Data) > 0 {
		next = list.Data[len(list.Data)-1].ID
	}
	return out, next, nil
}

func mapBalanceTxn(t balanceTxn) (sdk.TxnRecord, error) {
	m, err := fromStripeAmount(t.Amount, t.Currency)
	if err != nil {
		return sdk.TxnRecord{}, sdk.ProtocolError(http.StatusOK, errors.New("stripe: balance transaction amount not convertible"))
	}
	kind, ok := balanceCategories[t.ReportingCategory]
	if !ok {
		kind = sdk.TxnAdjustment
	}
	rec := sdk.TxnRecord{
		SourceKey: t.ID, Kind: kind, Amount: m,
		Fee: minorOrZero(t.Fee, t.Currency), Net: minorOrZero(t.Net, t.Currency),
		StatusRaw: t.Status, OccurredAt: time.Unix(t.Created, 0).UTC(),
	}
	if t.Status == "available" && t.AvailableOn > 0 {
		rec.SettledAt = time.Unix(t.AvailableOn, 0).UTC()
	}
	var src txnSource
	if len(t.Source) > 0 && t.Source[0] == '{' && json.Unmarshal(t.Source, &src) == nil {
		switch src.Object {
		case "charge":
			rec.ProviderPaymentID = rawID(src.PaymentIntent)
			rec.ProviderReference = src.Metadata[metaRef] // PI metadata is copied to its charges (https://docs.stripe.com/metadata)
			if src.Status == "succeeded" {
				rec.State = string(sdk.AttemptSucceeded)
			}
			err = converted(&rec, src, t.Currency, 1)
		case "refund":
			rec.ProviderRefundID = src.ID
			rec.ProviderPaymentID = rawID(src.PaymentIntent)
			rec.ProviderReference = src.Metadata[metaRef]
			if s, ok := refundStatuses.Lookup(src.Status); ok {
				rec.State = string(s)
			}
			err = converted(&rec, src, t.Currency, -1)
		}
	}
	return rec, err
}

// converted restores what the customer paid or got back when Stripe converted it to the currency of
// the balance, in which fee and net stay.
func converted(rec *sdk.TxnRecord, src txnSource, balance string, sign int64) error {
	if src.Currency == "" || strings.EqualFold(src.Currency, balance) {
		return nil
	}
	m, err := fromStripeAmount(sign*src.Amount, src.Currency)
	if err != nil {
		return sdk.ProtocolError(http.StatusOK, errors.New("stripe: source amount not convertible"))
	}
	rec.Amount, rec.BalanceCurrency = m, strings.ToUpper(balance)
	return nil
}

func setRange(v url.Values, from, to time.Time) {
	if !from.IsZero() {
		v.Set("created[gte]", strconv.FormatInt(from.Unix(), 10))
	}
	if !to.IsZero() {
		v.Set("created[lt]", strconv.FormatInt(to.Unix(), 10))
	}
}
