package razorpay

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Virtual accounts (contract 2.12), from Smart Collect, which Razorpay now calls Customer Identifiers
// [Verified 2026-12-16: https://razorpay.com/docs/api/payments/smart-collect/ (create-cust-id-bank-account,
// fetch-with-id, fetch-all, close, fetch-payments-cust-id, fetch-payments-bank-transfer) and
// https://razorpay.com/docs/webhooks/smart-collect/]. Razorpay turns Smart Collect on for an account
// on request.
//
// Opening an account has no idempotency key: the account's PayMesh id goes in its notes, and FindVA
// looks for it among the accounts opened around the time it was asked for. close_by must be at least
// 15 minutes ahead. An account unused for 90 days closes by itself without an event; the core reads
// the account's state when it lists its credits.

const (
	noteVA      = "paymesh_virtual_account_id"
	vaMinLife   = 15 * time.Minute
	vaIdleClose = 90 * 24 * time.Hour
)

var _ sdk.VirtualAccounter = (*Adapter)(nil)

func vaCaps() *sdk.VACaps {
	return &sdk.VACaps{Receivers: []string{sdk.VAReceiverBankAccount, sdk.VAReceiverVPA}, Currencies: []string{"INR"},
		MinLife: vaMinLife, IdleClose: vaIdleClose}
}

// virtualAccount is the virtual_account entity.
type virtualAccount struct {
	ID          string          `json:"id"`
	Entity      string          `json:"entity"`
	Status      string          `json:"status"` // active | closed
	Description string          `json:"description"`
	Notes       json.RawMessage `json:"notes"`
	Receivers   []vaReceiver    `json:"receivers"`
	CloseBy     *int64          `json:"close_by"`
	ClosedAt    *int64          `json:"closed_at"`
	CreatedAt   int64           `json:"created_at"`
}

type vaReceiver struct {
	ID            string `json:"id"`
	Entity        string `json:"entity"` // bank_account | vpa
	IFSC          string `json:"ifsc"`
	BankName      string `json:"bank_name"`
	Name          string `json:"name"`
	AccountNumber string `json:"account_number"`
	Address       string `json:"address"`
}

func (v virtualAccount) observation() sdk.VAObservation {
	o := sdk.VAObservation{ProviderVAID: v.ID, VirtualAccountID: notesMap(v.Notes)[noteVA], State: sdk.VAActive}
	for _, r := range v.Receivers {
		switch r.Entity {
		case "bank_account":
			o.BankAccount = &sdk.VABankAccount{AccountNumber: r.AccountNumber, IFSC: r.IFSC, BankName: r.BankName, Name: r.Name}
		case "vpa":
			o.VPA = r.Address
		}
	}
	if v.Status == "closed" {
		o.State, o.CloseReason = sdk.VAClosed, sdk.VAClosedClosed
		if v.CloseBy != nil && v.ClosedAt != nil && *v.ClosedAt >= *v.CloseBy {
			o.CloseReason = sdk.VAClosedExpired
		}
	}
	return o
}

type vaList struct {
	Count int              `json:"count"`
	Items []virtualAccount `json:"items"`
}

// bankTransfer is the bank_transfer entity of a credit.
type bankTransfer struct {
	ID               string `json:"id"`
	PaymentID        string `json:"payment_id"`
	Mode             string `json:"mode"`
	BankReference    string `json:"bank_reference"`
	Amount           int64  `json:"amount"`
	VirtualAccountID string `json:"virtual_account_id"`
	PayerBankAccount *struct {
		IFSC          string `json:"ifsc"`
		AccountNumber string `json:"account_number"`
	} `json:"payer_bank_account"`
}

// upiTransfer is the upi_transfer entity of a credit to a UPI ID.
type upiTransfer struct {
	PaymentID string `json:"payment_id"`
	PayerVPA  string `json:"payer_vpa"`
	RRN       string `json:"rrn"`
}

// CreateVA implements sdk.VirtualAccounter: POST /v1/virtual_accounts.
func (a *Adapter) CreateVA(ctx context.Context, conn sdk.Connection, req sdk.CreateVARequest) (sdk.VAObservation, error) {
	if len(req.Receivers) == 0 {
		return sdk.VAObservation{}, badRequest("a virtual account needs a receiver")
	}
	for _, r := range req.Receivers {
		if r != sdk.VAReceiverBankAccount && r != sdk.VAReceiverVPA {
			return sdk.VAObservation{}, badRequest("unknown receiver %q", r)
		}
	}
	desc := req.Description
	if desc == "" {
		desc = req.Name
	}
	body := map[string]any{"receivers": map[string]any{"types": req.Receivers}, "notes": map[string]string{noteVA: req.VirtualAccountID}}
	if desc != "" {
		body["description"] = desc
	}
	if !req.ExpiresAt.IsZero() {
		body["close_by"] = req.ExpiresAt.Unix()
	}
	var v virtualAccount
	if err := a.call(ctx, conn, "create_virtual_account", "POST", "/v1/virtual_accounts", nil, body, nil, &v); err != nil {
		return sdk.VAObservation{}, err
	}
	return v.observation(), nil
}

// FindVA implements sdk.VirtualAccounter: by id, else among the accounts opened around ref.CreatedAt.
func (a *Adapter) FindVA(ctx context.Context, conn sdk.Connection, ref sdk.VARef) (*sdk.VAObservation, error) {
	if ref.ProviderVAID != "" {
		var v virtualAccount
		err := a.call(ctx, conn, "get_virtual_account", "GET", "/v1/virtual_accounts/"+url.PathEscape(ref.ProviderVAID), nil, nil, nil, &v)
		if isNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		o := v.observation()
		return &o, nil
	}
	if ref.VirtualAccountID == "" || ref.CreatedAt.IsZero() {
		return nil, badRequest("a virtual account is looked up by its id or by when it was opened")
	}
	from, to := ref.CreatedAt.Add(-qrFindBefore).Unix(), ref.CreatedAt.Add(qrFindAfter).Unix()
	for page := range qrMaxPages {
		var l vaList
		q := map[string]string{"from": strconv.FormatInt(from, 10), "to": strconv.FormatInt(to, 10),
			"count": strconv.Itoa(qrPageSize), "skip": strconv.Itoa(page * qrPageSize)}
		if err := a.call(ctx, conn, "get_virtual_account", "GET", "/v1/virtual_accounts", q, nil, nil, &l); err != nil {
			return nil, err
		}
		for _, v := range l.Items {
			if notesMap(v.Notes)[noteVA] == ref.VirtualAccountID {
				o := v.observation()
				return &o, nil
			}
		}
		if len(l.Items) < qrPageSize {
			return nil, nil
		}
	}
	return nil, &sdk.AdapterError{Class: sdk.ErrProtocol, ReachedProvider: sdk.ReachYes,
		Err: errString("razorpay: too many virtual accounts opened around that time to search them all")}
}

// CloseVA implements sdk.VirtualAccounter: POST /v1/virtual_accounts/{id}/close. Closing a closed
// account is not documented; a refusal is checked against the account's state.
func (a *Adapter) CloseVA(ctx context.Context, conn sdk.Connection, ref sdk.VARef) (sdk.VAObservation, error) {
	if ref.ProviderVAID == "" {
		found, err := a.FindVA(ctx, conn, ref)
		if err != nil {
			return sdk.VAObservation{}, err
		}
		if found == nil {
			return sdk.VAObservation{}, badRequest("no such virtual account at razorpay")
		}
		ref.ProviderVAID = found.ProviderVAID
	}
	var v virtualAccount
	err := a.call(ctx, conn, "close_virtual_account", "POST", "/v1/virtual_accounts/"+url.PathEscape(ref.ProviderVAID)+"/close", nil, nil, nil, &v)
	if err == nil {
		return v.observation(), nil
	}
	if ae := sdk.AsAdapterError(err); ae.Class != sdk.ErrBadRequest {
		return sdk.VAObservation{}, err
	}
	cur, ferr := a.FindVA(ctx, conn, ref)
	if ferr == nil && cur != nil && cur.State == sdk.VAClosed {
		return *cur, nil
	}
	return sdk.VAObservation{}, err
}

// ListVAPayments implements sdk.VirtualAccounter: GET /v1/virtual_accounts/{id}/payments, oldest
// first; a bank transfer's mode and payer come from GET /v1/payments/{id}/bank_transfer.
func (a *Adapter) ListVAPayments(ctx context.Context, conn sdk.Connection, ref sdk.VARef, since time.Time, limit int) ([]sdk.VAPayment, error) {
	if ref.ProviderVAID == "" {
		return nil, badRequest("the virtual account's razorpay id is needed")
	}
	var all []payment
	for page := range qrMaxPages {
		var l paymentList
		q := map[string]string{"from": strconv.FormatInt(since.Unix(), 10), "count": strconv.Itoa(qrPageSize),
			"skip": strconv.Itoa(page * qrPageSize)}
		if err := a.call(ctx, conn, "list_virtual_account_payments", "GET",
			"/v1/virtual_accounts/"+url.PathEscape(ref.ProviderVAID)+"/payments", q, nil, nil, &l); err != nil {
			return nil, err
		}
		all = append(all, l.Items...)
		if len(l.Items) < qrPageSize {
			break
		}
	}
	slices.SortStableFunc(all, func(x, y payment) int { return int(x.CreatedAt - y.CreatedAt) })
	var out []sdk.VAPayment
	for _, p := range all {
		if p.ID == "" || p.state() != sdk.AttemptSucceeded && p.state() != sdk.AttemptAuthorized {
			continue
		}
		if len(out) == limit {
			break
		}
		var bt *bankTransfer
		if p.Method == "bank_transfer" {
			var t bankTransfer
			// The transfer's details only describe the payment: without them it is still recorded.
			if err := a.call(ctx, conn, "get_bank_transfer", "GET", "/v1/payments/"+url.PathEscape(p.ID)+"/bank_transfer",
				nil, nil, nil, &t); err == nil {
				bt = &t
			}
		}
		out = append(out, vaPayment(p, bt, nil, sdk.SourceStatusInquiry, conn.Now()))
	}
	return out, nil
}

// vaPayment maps a credit and its transfer details.
func vaPayment(p payment, bt *bankTransfer, ut *upiTransfer, src sdk.ObservationSource, now time.Time) sdk.VAPayment {
	obs := paymentObservation(p, src, now)
	if at := unixTime(p.CreatedAt); !at.IsZero() {
		obs.ObservedAt = at
	}
	v := sdk.VAPayment{Amount: sdk.Money{Amount: p.Amount, Currency: p.Currency}}
	switch {
	case bt != nil:
		v.Mode = strings.ToUpper(bt.Mode)
		obs.UTR = bt.BankReference
		if b := bt.PayerBankAccount; b != nil {
			if n := len(b.AccountNumber); n >= 4 {
				v.PayerAccountLast4 = b.AccountNumber[n-4:]
			}
			v.PayerIFSC = strings.ToUpper(b.IFSC)
		}
	case ut != nil || p.Method == "upi":
		v.Mode = sdk.TransferUPI
		if ut != nil {
			obs.RRN = ut.RRN
			if ut.PayerVPA != "" {
				v.PayerVPAMasked = sdk.MaskVPA(ut.PayerVPA)
			}
		}
		if v.PayerVPAMasked == "" {
			v.PayerVPAMasked = obs.MethodDetails.PayerVPAMasked
		}
	}
	v.Payment = obs
	return v
}

// vaEvent maps virtual_account.credited and virtual_account.closed.
func vaEvent(ev *webhookEvent, at time.Time) (sdk.Observation, bool) {
	if ev.Payload.VirtualAccount == nil || ev.Payload.VirtualAccount.Entity.ID == "" {
		return sdk.Observation{}, false
	}
	obs := ev.Payload.VirtualAccount.Entity.observation()
	if ev.Event == "virtual_account.credited" {
		if ev.Payload.Payment == nil || ev.Payload.Payment.Entity.ID == "" {
			return sdk.Observation{}, false
		}
		var bt *bankTransfer
		if ev.Payload.BankTransfer != nil {
			bt = &ev.Payload.BankTransfer.Entity
		}
		var ut *upiTransfer
		if ev.Payload.UPITransfer != nil {
			ut = &ev.Payload.UPITransfer.Entity
		}
		p := vaPayment(ev.Payload.Payment.Entity, bt, ut, sdk.SourceWebhook, at)
		obs.Payment = &p
	}
	return sdk.Observation{Kind: sdk.ObsVirtualAccount, EventType: ev.Event, VirtualAccount: &obs}, true
}
