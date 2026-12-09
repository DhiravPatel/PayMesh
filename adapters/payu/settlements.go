package payu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Payouts over GET /settlement/range [Verified 2026-12-08: reference/settlement-detail-range-api].
// PayU returns each payout with its transactions. The documentation names the production host;
// the test host is the one of its sample request. Amounts are decimal strings (rupees) and times
// have no zone: they are read as India time [Unverified].
const (
	settlementURLTest = "https://apitest.payu.in/settlement/range"
	settlementURLLive = "https://info.payu.in/settlement/range"

	settlementDays     = 3 // longest period of one request
	settlementPageSize = 100
	settlementMaxBody  = 32 << 20
)

var ist = time.FixedZone("IST", 5*3600+1800)

type payuSettlement struct {
	ID           flex              `json:"settlementId"`
	CompletedAt  flex              `json:"settlementCompletedDate"`
	Amount       flex              `json:"settlementAmount"`
	UTR          flex              `json:"utrNumber"`
	Currency     flex              `json:"settlementCurrency"`
	Transactions []json.RawMessage `json:"transaction"`
}

type payuSettledTxn struct {
	Action        flex `json:"action"`
	PayUID        flex `json:"payuId"`
	RequestID     flex `json:"requestId"`
	TxnID         flex `json:"merchantTransactionId"`
	Token         flex `json:"token"`
	Amount        flex `json:"transactionAmount"`
	Requested     flex `json:"requestedAmount"`
	Net           flex `json:"merchantNetAmount"`
	ServiceFee    flex `json:"merchantServiceFee"`
	ServiceTax    flex `json:"merchantServiceTax"`
	TotalFee      flex `json:"totalProcessingFee"`
	TotalTax      flex `json:"totalServiceTax"`
	TransactionAt flex `json:"transactionDate"`
	RequestedAt   flex `json:"requestDate"`
}

// ListSettlements implements sdk.SettlementReporter. It asks for settlementDays days at a time;
// the cursor is "<first day>:<page>".
func (a *Adapter) ListSettlements(ctx context.Context, conn sdk.Connection, q sdk.SettlementQuery) (sdk.SettlementPage, error) {
	last := q.To
	if now := conn.Now(); last.IsZero() || last.After(now) {
		last = now
	} else {
		last = last.Add(-time.Nanosecond) // To is exclusive
	}
	lastDay := last.In(ist).Format(time.DateOnly)
	day, pageNo := q.From.In(ist).Format(time.DateOnly), 1
	if q.Cursor != "" {
		d, n, _ := strings.Cut(q.Cursor, ":")
		p, err := strconv.Atoi(n)
		if _, derr := time.Parse(time.DateOnly, d); err != nil || derr != nil || p < 1 {
			return sdk.SettlementPage{}, badRequest("invalid cursor")
		}
		day, pageNo = d, p
	}
	if day > lastDay {
		return sdk.SettlementPage{}, nil
	}
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return sdk.SettlementPage{}, badRequest("invalid period")
	}
	end := min(start.AddDate(0, 0, settlementDays-1).Format(time.DateOnly), lastDay)
	items, more, err := a.settlementRange(ctx, conn, day, end, pageNo)
	if err != nil {
		return sdk.SettlementPage{}, err
	}
	var page sdk.SettlementPage
	for _, s := range items {
		st, unreadable, err := s.settlement()
		page.Unreadable += unreadable
		if err != nil {
			page.Unreadable++
			continue
		}
		page.Items = append(page.Items, st)
	}
	switch next := start.AddDate(0, 0, settlementDays).Format(time.DateOnly); {
	case more:
		page.NextCursor = day + ":" + strconv.Itoa(pageNo+1)
	case next <= lastDay:
		page.NextCursor = next + ":1"
	}
	return page, nil
}

// ListSettlementItems implements sdk.SettlementReporter. PayU has no lookup by payout: the
// transactions come with ListSettlements.
func (a *Adapter) ListSettlementItems(context.Context, sdk.Connection, string, string) (sdk.SettlementItemPage, error) {
	return sdk.SettlementItemPage{}, &sdk.AdapterError{Class: sdk.ErrUnsupported, ReachedProvider: sdk.ReachNo, NotProcessed: true,
		Err: errors.New("payu: the transactions of a payout come with the payout")}
}

// settlementRange reads one page. The signature is sha512("<body>|<date>|<salt>") with an empty
// body.
func (a *Adapter) settlementRange(ctx context.Context, conn sdk.Connection, from, to string, pageNo int) ([]payuSettlement, bool, error) {
	const op = "list_settlements"
	key, err := sdk.GetString(ctx, conn.Credentials, credKey)
	if err != nil || key == "" {
		return nil, false, credentialError(credKey)
	}
	salt, err := sdk.GetString(ctx, conn.Credentials, credSalt)
	if err != nil || salt == "" {
		return nil, false, credentialError(credSalt)
	}
	base := settlementURLTest
	if conn.Environment == sdk.EnvLive {
		base = settlementURLLive
	}
	q := url.Values{"dateFrom": {from}, "dateTo": {to}, "pageSize": {strconv.Itoa(settlementPageSize)}, "page": {strconv.Itoa(pageNo)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+q.Encode(), http.NoBody)
	if err != nil {
		return nil, false, badRequest("%s: build request: %v", op, err)
	}
	date := conn.Now().UTC().Format(http.TimeFormat)
	req.Header.Set("Date", date)
	req.Header.Set("Authorization", fmt.Sprintf(`hmac username="%s", algorithm="sha512", headers="date", signature="%s"`, key, sdk.SHA512Hex("|"+date+"|"+salt)))
	req.Header.Set("Accept", "application/json")
	resp, err := sdk.Do(ctx, conn.HTTPClient, req)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := sdk.ReadBody(resp, settlementMaxBody)
	if err != nil {
		return nil, false, err
	}
	a.log(ctx, "payu response", op, b, slog.Int("http_status", resp.StatusCode))
	var out struct {
		Status  flex            `json:"status"`
		Message string          `json:"message"`
		Result  json.RawMessage `json:"result"`
	}
	jsonErr := json.Unmarshal(b, &out)
	msg := strings.ToLower(out.Message)
	if jsonErr == nil && out.Status.String() != "0" && strings.Contains(msg, "no data found") {
		return nil, false, nil
	}
	if jsonErr == nil && strings.Contains(msg, "unauthorized") {
		return nil, false, &sdk.AdapterError{Class: sdk.ErrAuthentication, ReachedProvider: sdk.ReachYes, NotProcessed: true,
			ProviderCode: "unauthorized", Err: fmt.Errorf("payu %s: %s", op, safeMessage(out.Message))}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, false, sdk.HTTPStatusError(resp.StatusCode, "", sdk.ParseRetryAfter(resp.Header.Get("Retry-After"), conn.Now()),
			fmt.Errorf("payu %s: http %d", op, resp.StatusCode))
	}
	if jsonErr != nil {
		return nil, false, sdk.ProtocolError(resp.StatusCode, fmt.Errorf("payu %s: decode response: %w", op, jsonErr))
	}
	if out.Status.String() != "0" {
		return nil, false, statusZeroError(op, out.Message)
	}
	var res struct {
		Total flex             `json:"totalCount"`
		Data  []payuSettlement `json:"data"`
	}
	if err := json.Unmarshal(out.Result, &res); err != nil {
		return nil, false, sdk.ProtocolError(resp.StatusCode, fmt.Errorf("payu %s: decode result: %w", op, err))
	}
	// Whether totalCount counts payouts or transactions is not documented: go on until it is
	// covered or a page is empty.
	total, err := strconv.Atoi(res.Total.String())
	if err != nil {
		return res.Data, len(res.Data) >= settlementPageSize, nil
	}
	return res.Data, len(res.Data) > 0 && pageNo*settlementPageSize < total, nil
}

// settlement maps a payout. Transactions that cannot be read are counted and left out.
func (s payuSettlement) settlement() (st sdk.Settlement, unreadable int, err error) {
	if s.ID.String() == "" {
		return sdk.Settlement{}, 0, errors.New("settlementId missing")
	}
	cur := strings.ToUpper(s.Currency.String())
	if !sdk.ValidCurrency(cur) {
		cur = "INR"
	}
	net, err := decimal(s.Amount, cur)
	if err != nil {
		return sdk.Settlement{}, 0, fmt.Errorf("settlementAmount: %w", err)
	}
	at := istTime(s.CompletedAt)
	st = sdk.Settlement{ProviderSettlementID: s.ID.String(), Amount: sdk.Money{Amount: net, Currency: cur}, Net: net, UTR: s.UTR.String(),
		Status: "completed", SettledAt: at, ItemsIncluded: true}
	if at.IsZero() && st.UTR == "" {
		st.Status = "pending"
	}
	for _, raw := range s.Transactions {
		var t payuSettledTxn
		if json.Unmarshal(raw, &t) != nil {
			unreadable++
			continue
		}
		rec, err := t.record(cur)
		if err != nil {
			unreadable++
			continue
		}
		rec.SettlementID, rec.SettledAt = s.ID.String(), at
		st.Items = append(st.Items, rec)
	}
	return st, unreadable, nil
}

// record maps one transaction of a payout. Documented actions are capture, refund and chargeback;
// the sample also has ADJ_debit. Only the sign of adjustments is documented, so the action decides
// whether money came or went.
func (t payuSettledTxn) record(cur string) (sdk.TxnRecord, error) {
	// The total is what the merchant is charged; in PayU's sample the merchant fields are 0.
	if t.TotalFee.String() != "" {
		t.ServiceFee, t.ServiceTax = t.TotalFee, t.TotalTax
	}
	fee, tax := roundDecimal(t.ServiceFee), roundDecimal(t.ServiceTax)
	var v [3]int64
	for i, f := range []flex{t.Amount, t.Net, t.Requested} {
		n, err := decimal(f, cur)
		if err != nil {
			return sdk.TxnRecord{}, err
		}
		v[i] = n
	}
	amount, net, requested := v[0], v[1], v[2]
	action := strings.ToLower(t.Action.String())
	rec := sdk.TxnRecord{Kind: sdk.TxnAdjustment, ProviderPaymentID: t.PayUID.String(), StatusRaw: t.Action.String(), Fee: fee, Tax: tax,
		OccurredAt: istTime(t.TransactionAt), SourceKey: strings.Join([]string{action, t.PayUID.String(), t.RequestID.String()}, ":")}
	reversal := strings.Contains(action, "reversal")
	out := strings.Contains(action, "debit")
	switch {
	case action == "capture":
		rec.Kind, rec.State, rec.ProviderReference = sdk.TxnPayment, string(sdk.AttemptSucceeded), expandRef(t.TxnID.String())
	case strings.HasPrefix(action, "chargeback"):
		rec.Kind, out = sdk.TxnChargeback, !reversal
		if reversal {
			rec.Kind = sdk.TxnChargebackReversal
		}
	case strings.HasPrefix(action, "refund"):
		out = !reversal
		if !reversal {
			rec.Kind, rec.State = sdk.TxnRefund, string(sdk.RefundSucceeded)
			rec.ProviderRefundID, rec.ProviderReference = t.RequestID.String(), expandRef(t.Token.String())
			if requested != 0 { // a partial refund
				amount = requested
			}
			if at := istTime(t.RequestedAt); !at.IsZero() {
				rec.OccurredAt = at
			}
		}
	}
	known := out || reversal || rec.Kind == sdk.TxnPayment
	if net == 0 && rec.Kind != sdk.TxnPayment {
		net = amount
	}
	if known {
		net = max(net, -net)
	}
	if out {
		net = -net
	}
	rec.Amount, rec.Net = sdk.Money{Amount: max(amount, -amount), Currency: cur}, net
	return rec, nil
}

// roundDecimal reads a fee, which PayU gives with five decimals. It is information only: one that
// cannot be read is 0.
func roundDecimal(f flex) int64 {
	v, err := strconv.ParseFloat(f.String(), 64)
	if err != nil || math.Abs(v) > 1e12 {
		return 0
	}
	return int64(math.Round(v * 100))
}

func decimal(f flex, cur string) (int64, error) {
	if f.String() == "" {
		return 0, nil
	}
	return sdk.ParseDecimal(f.String(), cur)
}

func istTime(f flex) time.Time {
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", time.DateOnly} {
		if t, err := time.ParseInLocation(layout, f.String(), ist); err == nil { // fractional seconds are accepted
			return t.UTC()
		}
	}
	return time.Time{}
}
