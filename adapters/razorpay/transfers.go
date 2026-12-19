package razorpay

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Transfers (contract 2.13), from Route [Verified 2026-12-16: https://razorpay.com/docs/api/payments/route/
// (create-transfers-payments, fetch-transfers-payment, fetch-a-transfer, reverse-a-transfer, fetch-reversals,
// modify-settlement-hold) and https://razorpay.com/docs/webhooks/route/]. Transfers go to linked accounts
// (acc_...), which the merchant opens and verifies at Razorpay; only captured payments are transferred,
// in INR.
//
// Neither transfers nor reversals have an idempotency key: PayMesh's id goes in their notes, and the
// core looks them up (FindTransfers, FindReversals) after a lost answer instead of asking again.
// Razorpay sends no event for a reversal; a reversal exists once its id is returned.

const (
	noteTransfer = "paymesh_transfer_id"
	noteReversal = "paymesh_reversal_id"
)

var _ sdk.Transferrer = (*Adapter)(nil)

func transferCaps() *sdk.TransferCaps {
	// A recurring debit is an ordinary payment (pay_...) here. The Route documentation names no exception
	// for it, and no confirmation either: not tested on an account.
	return &sdk.TransferCaps{Currencies: []string{"INR"}, Hold: true, MandateDebits: true}
}

// rzpTransfer is the transfer entity.
type rzpTransfer struct {
	ID               string          `json:"id"`
	Entity           string          `json:"entity"`
	Status           string          `json:"status"` // created | pending | processed | failed | reversed | partially_reversed
	SettlementStatus *string         `json:"settlement_status"`
	Source           string          `json:"source"`
	Recipient        string          `json:"recipient"`
	Amount           int64           `json:"amount"`
	Currency         string          `json:"currency"`
	AmountReversed   int64           `json:"amount_reversed"`
	Notes            json.RawMessage `json:"notes"`
	OnHold           bool            `json:"on_hold"`
	OnHoldUntil      *int64          `json:"on_hold_until"`
	ProcessedAt      *int64          `json:"processed_at"`
	CreatedAt        int64           `json:"created_at"`
	Error            json.RawMessage `json:"error"` // an object in the samples, "string" in the field list
}

func (t rzpTransfer) observation(now time.Time) sdk.TransferObservation {
	o := sdk.TransferObservation{ProviderTransferID: t.ID, TransferID: notesMap(t.Notes)[noteTransfer],
		Amount: sdk.Money{Amount: t.Amount, Currency: t.Currency}, AmountReversed: t.AmountReversed, OnHold: t.OnHold, ObservedAt: now}
	switch t.Status {
	case "created", "pending":
		o.State = sdk.TransferPending
	case "processed", "failed", "reversed", "partially_reversed":
		o.State = t.Status
	default:
		o.State = sdk.TransferPending // unknown: read again later rather than guess an end
	}
	if t.SettlementStatus != nil {
		o.SettlementStatus = *t.SettlementStatus
	}
	if t.OnHoldUntil != nil {
		at := unixTime(*t.OnHoldUntil)
		o.HoldUntil = &at
	}
	if t.ProcessedAt != nil {
		o.ObservedAt = unixTime(*t.ProcessedAt)
	}
	if o.State == sdk.TransferFailed {
		var e struct {
			Code        string `json:"code"`
			Description string `json:"description"`
			Reason      string `json:"reason"`
		}
		_ = json.Unmarshal(t.Error, &e)
		code := sdk.FailProcessingError
		if strings.Contains(e.Reason, "insufficient_balance") || strings.Contains(e.Code, "INSUFFICIENT_BALANCE") {
			code = sdk.FailInsufficientFunds
		}
		o.Failure = sdk.NewFailure(code, e.Code, safeMessage(e.Description))
	}
	return o
}

type transferList struct {
	Count int           `json:"count"`
	Items []rzpTransfer `json:"items"`
}

// rzpReversal is the reversal entity.
type rzpReversal struct {
	ID         string          `json:"id"`
	TransferID string          `json:"transfer_id"`
	Amount     int64           `json:"amount"`
	Currency   string          `json:"currency"`
	Notes      json.RawMessage `json:"notes"`
	CreatedAt  int64           `json:"created_at"`
}

func (r rzpReversal) observation() sdk.ReversalObservation {
	return sdk.ReversalObservation{ProviderReversalID: r.ID, ReversalID: notesMap(r.Notes)[noteReversal],
		Amount: sdk.Money{Amount: r.Amount, Currency: r.Currency}, ObservedAt: unixTime(r.CreatedAt)}
}

type reversalList struct {
	Count int           `json:"count"`
	Items []rzpReversal `json:"items"`
}

// CreateTransfers implements sdk.Transferrer: POST /v1/payments/{id}/transfers.
func (a *Adapter) CreateTransfers(ctx context.Context, conn sdk.Connection, req sdk.CreateTransfersRequest) ([]sdk.TransferObservation, error) {
	if req.Payment.ProviderPaymentID == "" {
		return nil, badRequest("the payment's razorpay id is needed for transfers")
	}
	items := make([]map[string]any, 0, len(req.Transfers))
	for _, t := range req.Transfers {
		if t.Amount.Currency != "INR" {
			return nil, badRequest("razorpay transfers are in INR only")
		}
		item := map[string]any{"account": t.Account, "amount": t.Amount.Amount, "currency": t.Amount.Currency,
			"notes": map[string]string{noteTransfer: t.TransferID}, "on_hold": t.OnHold}
		if t.OnHold && !t.HoldUntil.IsZero() {
			item["on_hold_until"] = t.HoldUntil.Unix()
		}
		items = append(items, item)
	}
	var l transferList
	if err := a.call(ctx, conn, "create_transfers", "POST", "/v1/payments/"+url.PathEscape(req.Payment.ProviderPaymentID)+"/transfers",
		nil, map[string]any{"transfers": items}, nil, &l); err != nil {
		return nil, err
	}
	out := make([]sdk.TransferObservation, 0, len(l.Items))
	for _, t := range l.Items {
		out = append(out, t.observation(conn.Now()))
	}
	return out, nil
}

// FindTransfers implements sdk.Transferrer: GET /v1/payments/{id}/transfers.
func (a *Adapter) FindTransfers(ctx context.Context, conn sdk.Connection, payment sdk.PaymentRef) ([]sdk.TransferObservation, error) {
	if payment.ProviderPaymentID == "" {
		return nil, badRequest("the payment's razorpay id is needed for transfers")
	}
	var l transferList
	if err := a.call(ctx, conn, "get_transfers", "GET", "/v1/payments/"+url.PathEscape(payment.ProviderPaymentID)+"/transfers",
		nil, nil, nil, &l); err != nil {
		return nil, err
	}
	out := make([]sdk.TransferObservation, 0, len(l.Items))
	for _, t := range l.Items {
		out = append(out, t.observation(conn.Now()))
	}
	return out, nil
}

// GetTransfer implements sdk.Transferrer: GET /v1/transfers/{id}.
func (a *Adapter) GetTransfer(ctx context.Context, conn sdk.Connection, providerTransferID string) (sdk.TransferObservation, error) {
	var t rzpTransfer
	if err := a.call(ctx, conn, "get_transfer", "GET", "/v1/transfers/"+url.PathEscape(providerTransferID), nil, nil, nil, &t); err != nil {
		return sdk.TransferObservation{}, err
	}
	return t.observation(conn.Now()), nil
}

// ReverseTransfer implements sdk.Transferrer: POST /v1/transfers/{id}/reversals.
func (a *Adapter) ReverseTransfer(ctx context.Context, conn sdk.Connection, req sdk.ReverseTransferRequest) (sdk.ReversalObservation, error) {
	if req.Amount.Amount < 100 {
		return sdk.ReversalObservation{}, badRequest("razorpay reverses at least INR 1.00")
	}
	body := map[string]any{"amount": req.Amount.Amount, "notes": map[string]string{noteReversal: req.ReversalID}}
	var r rzpReversal
	if err := a.call(ctx, conn, "reverse_transfer", "POST", "/v1/transfers/"+url.PathEscape(req.ProviderTransferID)+"/reversals",
		nil, body, nil, &r); err != nil {
		return sdk.ReversalObservation{}, err
	}
	return r.observation(), nil
}

// FindReversals implements sdk.Transferrer: GET /v1/transfers/{id}/reversals.
func (a *Adapter) FindReversals(ctx context.Context, conn sdk.Connection, providerTransferID string) ([]sdk.ReversalObservation, error) {
	var l reversalList
	if err := a.call(ctx, conn, "get_reversals", "GET", "/v1/transfers/"+url.PathEscape(providerTransferID)+"/reversals",
		nil, nil, nil, &l); err != nil {
		return nil, err
	}
	out := make([]sdk.ReversalObservation, 0, len(l.Items))
	for _, r := range l.Items {
		out = append(out, r.observation())
	}
	return out, nil
}

// SetTransferHold implements sdk.Transferrer: PATCH /v1/transfers/{id}.
func (a *Adapter) SetTransferHold(ctx context.Context, conn sdk.Connection, providerTransferID string, onHold bool, until time.Time) (sdk.TransferObservation, error) {
	body := map[string]any{"on_hold": onHold}
	if onHold && !until.IsZero() {
		body["on_hold_until"] = until.Unix()
	}
	var t rzpTransfer
	if err := a.call(ctx, conn, "hold_transfer", "PATCH", "/v1/transfers/"+url.PathEscape(providerTransferID), nil, body, nil, &t); err != nil {
		return sdk.TransferObservation{}, err
	}
	return t.observation(conn.Now()), nil
}

// transferEvent maps transfer.processed and transfer.failed.
func transferEvent(ev *webhookEvent, at time.Time) (sdk.Observation, bool) {
	if ev.Payload.Transfer == nil || ev.Payload.Transfer.Entity.ID == "" {
		return sdk.Observation{}, false
	}
	obs := ev.Payload.Transfer.Entity.observation(at)
	return sdk.Observation{Kind: sdk.ObsTransfer, EventType: ev.Event, Transfer: &obs}, true
}
