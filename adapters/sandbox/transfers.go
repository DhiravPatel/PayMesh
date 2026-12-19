package sandbox

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Transfers (contract 2.13). A transfer is a sandbox object of kind transfer under its payment, whose
// reference is PayMesh's id; a reversal is one of kind reversal under its transfer. The recipient account
// decides what happens, so every path can be tried:
//
//	acc_fail...  the transfer fails (insufficient balance)
//	acc_slow...  the transfer stays pending for a minute of sandbox time, with no webhook: only reading
//	             it (GetTransfer) shows it processed
//	acc_poor...  reversals are refused (the recipient's balance is too low)
//	anything     processed at once, with a transfer.processed webhook

var _ sdk.Transferrer = (*Adapter)(nil)

const slowTransfer = time.Minute

func transferCaps(p Profile) *sdk.TransferCaps {
	return &sdk.TransferCaps{Currencies: []string{"INR"}, Hold: true, Idempotent: p.TransferIdempotent, MinDelay: p.TransferDelay,
		MandateDebits: !p.TransferNoMandates}
}

func (o *object) transferObs(now time.Time) sdk.TransferObservation {
	state := o.State
	if state == sdk.TransferPending && !now.Before(o.CreatedAt.Add(slowTransfer)) {
		state = sdk.TransferProcessed
	}
	obs := sdk.TransferObservation{ProviderTransferID: o.ID, TransferID: o.Reference, State: state,
		Amount: sdk.Money{Amount: o.Amount, Currency: o.Currency}, AmountReversed: o.Data.AmountReversed, OnHold: o.Data.OnHold,
		HoldUntil: o.Data.HoldUntil, ObservedAt: o.UpdatedAt}
	if state == sdk.TransferProcessed || state == sdk.TransferPartiallyReversed || state == sdk.TransferReversed {
		obs.SettlementStatus = "pending"
		if o.Data.OnHold {
			obs.SettlementStatus = "on_hold"
		}
	}
	if o.Data.FailureCode != "" {
		obs.Failure = sdk.NewFailure(sdk.FailureCode(o.Data.FailureCode), "SBX_"+strings.ToUpper(o.Data.FailureCode), o.Data.FailureMessage)
	}
	return obs
}

// CreateTransfers implements sdk.Transferrer.
func (a *Adapter) CreateTransfers(ctx context.Context, conn sdk.Connection, req sdk.CreateTransfersRequest) ([]sdk.TransferObservation, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out []sdk.TransferObservation
	var queued bool
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		pay, err := a.findPayment(ctx, tx, conn, req.Payment, Profile{StatusByReference: boolPtr(true)})
		if err != nil {
			return err
		}
		if pay == nil || pay.State != string(sdk.AttemptSucceeded) {
			return notProcessed(400, "payment_not_captured", 0, "sandbox: only a captured payment can be transferred")
		}
		if d := profileOf(conn).TransferDelay; d > 0 && now.Before(pay.UpdatedAt.Add(d)) {
			return notProcessed(400, "not_synced", 0, "sandbox: transaction is not synced, retry later")
		}
		existing, err := children(ctx, tx, pay, "transfer")
		if err != nil {
			return err
		}
		var used, want int64
		made := map[string]bool{}
		for _, t := range existing {
			made[t.Reference] = true
			if t.State != sdk.TransferFailed {
				used += t.Amount - t.Data.AmountReversed
			}
		}
		for _, s := range req.Transfers {
			if !made[s.TransferID] { // one made already is answered as it is, not counted again
				want += s.Amount.Amount
			}
		}
		if used+want > pay.Data.Captured {
			return notProcessed(400, "transfer_amount_exceeded", 0, "sandbox: the transfers exceed the captured amount")
		}
		for _, s := range req.Transfers {
			if s.TransferID == "" || s.Account == "" || s.Amount.Amount <= 0 {
				return notProcessed(400, "invalid_request", 0, "sandbox: invalid transfer")
			}
		}
		for _, s := range req.Transfers {
			if prev, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "transfer", s.TransferID); err != nil {
				return err
			} else if prev != nil {
				out = append(out, prev.transferObs(now))
				continue
			}
			t := &object{ID: newID("sbx_trf_"), TenantID: pay.TenantID, Environment: pay.Environment, ConnectionID: pay.ConnectionID,
				Kind: "transfer", Reference: s.TransferID, ParentID: pay.ID, Amount: s.Amount.Amount, Currency: s.Amount.Currency,
				Scenario: "00", VisibleAt: now, CreatedAt: now, UpdatedAt: now}
			t.Data.TransferAccount, t.Data.OnHold = s.Account, s.OnHold
			if !s.HoldUntil.IsZero() {
				at := s.HoldUntil
				t.Data.HoldUntil = &at
			}
			switch {
			case strings.HasPrefix(s.Account, "acc_fail"):
				t.State, t.Data.FailureCode, t.Data.FailureMessage = sdk.TransferFailed, string(sdk.FailInsufficientFunds), "The merchant balance is too low for the transfer."
			case strings.HasPrefix(s.Account, "acc_slow"):
				t.State = sdk.TransferPending
			default:
				t.State = sdk.TransferProcessed
			}
			if err := insertObject(ctx, tx, t); err != nil {
				return err
			}
			if t.State != sdk.TransferPending {
				body, err := transferEvent(t, now, a.realNow())
				if err != nil {
					return err
				}
				if err := queueWebhook(ctx, tx, t, body, false, now); err != nil {
					return err
				}
				queued = true
			}
			out = append(out, t.transferObs(now))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if queued {
		if derr := a.deliverDue(ctx); derr != nil {
			conn.Log().Warn("sandbox: webhook delivery failed", "error", derr)
		}
	}
	return out, nil
}

// FindTransfers implements sdk.Transferrer.
func (a *Adapter) FindTransfers(ctx context.Context, conn sdk.Connection, payment sdk.PaymentRef) ([]sdk.TransferObservation, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out []sdk.TransferObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		pay, err := a.findPayment(ctx, tx, conn, payment, Profile{StatusByReference: boolPtr(true)})
		if err != nil || pay == nil {
			return err
		}
		list, err := children(ctx, tx, pay, "transfer")
		if err != nil {
			return err
		}
		for _, t := range list {
			out = append(out, t.transferObs(now))
		}
		return nil
	})
	return out, err
}

func findTransfer(ctx context.Context, tx pgx.Tx, conn sdk.Connection, id string) (*object, error) {
	o, err := lockByID(ctx, tx, conn.TenantID, string(conn.Environment), id)
	if err != nil || o == nil || o.Kind != "transfer" || o.ConnectionID != conn.ID {
		return nil, err
	}
	return o, nil
}

// GetTransfer implements sdk.Transferrer.
func (a *Adapter) GetTransfer(ctx context.Context, conn sdk.Connection, providerTransferID string) (sdk.TransferObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.TransferObservation{}, err
	}
	var out sdk.TransferObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		t, err := findTransfer(ctx, tx, conn, providerTransferID)
		if err != nil {
			return err
		}
		if t == nil {
			return notProcessed(404, "not_found", 0, "sandbox: no such transfer")
		}
		out = t.transferObs(now)
		if out.State != t.State {
			t.State = out.State
			return updateObject(ctx, tx, t, now)
		}
		return nil
	})
	return out, err
}

// ReverseTransfer implements sdk.Transferrer.
func (a *Adapter) ReverseTransfer(ctx context.Context, conn sdk.Connection, req sdk.ReverseTransferRequest) (sdk.ReversalObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.ReversalObservation{}, err
	}
	var out sdk.ReversalObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		t, err := findTransfer(ctx, tx, conn, req.ProviderTransferID)
		if err != nil {
			return err
		}
		if t == nil {
			return notProcessed(404, "not_found", 0, "sandbox: no such transfer")
		}
		// The original answer first: the reversal may have taken the whole transfer back.
		if prev, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "reversal", req.ReversalID); err != nil {
			return err
		} else if prev != nil && profileOf(conn).TransferIdempotent {
			out = sdk.ReversalObservation{ProviderReversalID: prev.ID, ReversalID: prev.Reference, Amount: sdk.Money{Amount: prev.Amount,
				Currency: prev.Currency}, ObservedAt: prev.CreatedAt}
			return nil
		}
		if st := t.transferObs(now).State; st != sdk.TransferProcessed && st != sdk.TransferPartiallyReversed {
			return notProcessed(400, "transfer_not_processed", 0, "sandbox: the transfer is not processed")
		}
		if strings.HasPrefix(t.Data.TransferAccount, "acc_poor") {
			return notProcessed(400, "insufficient_balance", 0, "sandbox: the linked account does not have sufficient balance to process reversal")
		}
		if req.Amount.Amount <= 0 || t.Data.AmountReversed+req.Amount.Amount > t.Amount {
			return notProcessed(400, "reversal_amount_exceeded", 0, "sandbox: the reversal exceeds what is left of the transfer")
		}
		r := &object{ID: newID("sbx_rvrsl_"), TenantID: t.TenantID, Environment: t.Environment, ConnectionID: t.ConnectionID, Kind: "reversal",
			Reference: req.ReversalID, ParentID: t.ID, Amount: req.Amount.Amount, Currency: t.Currency, State: "succeeded", Scenario: "00",
			VisibleAt: now, CreatedAt: now, UpdatedAt: now}
		if err := insertObject(ctx, tx, r); err != nil {
			return err
		}
		t.Data.AmountReversed += req.Amount.Amount
		t.State = sdk.TransferPartiallyReversed
		if t.Data.AmountReversed == t.Amount {
			t.State = sdk.TransferReversed
		}
		if err := updateObject(ctx, tx, t, now); err != nil {
			return err
		}
		out = sdk.ReversalObservation{ProviderReversalID: r.ID, ReversalID: r.Reference, Amount: req.Amount, ObservedAt: now}
		return nil
	})
	return out, err
}

// FindReversals implements sdk.Transferrer.
func (a *Adapter) FindReversals(ctx context.Context, conn sdk.Connection, providerTransferID string) ([]sdk.ReversalObservation, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out []sdk.ReversalObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		t, err := findTransfer(ctx, tx, conn, providerTransferID)
		if err != nil || t == nil {
			return err
		}
		list, err := children(ctx, tx, t, "reversal")
		if err != nil {
			return err
		}
		for _, r := range list {
			out = append(out, sdk.ReversalObservation{ProviderReversalID: r.ID, ReversalID: r.Reference,
				Amount: sdk.Money{Amount: r.Amount, Currency: r.Currency}, ObservedAt: r.CreatedAt})
		}
		return nil
	})
	return out, err
}

// SetTransferHold implements sdk.Transferrer.
func (a *Adapter) SetTransferHold(ctx context.Context, conn sdk.Connection, providerTransferID string, onHold bool, until time.Time) (sdk.TransferObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.TransferObservation{}, err
	}
	var out sdk.TransferObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		t, err := findTransfer(ctx, tx, conn, providerTransferID)
		if err != nil {
			return err
		}
		if t == nil {
			return notProcessed(404, "not_found", 0, "sandbox: no such transfer")
		}
		t.Data.OnHold, t.Data.HoldUntil = onHold, nil
		if onHold && !until.IsZero() {
			t.Data.HoldUntil = &until
		}
		if err := updateObject(ctx, tx, t, now); err != nil {
			return err
		}
		out = t.transferObs(now)
		return nil
	})
	return out, err
}

// transferEvent renders transfer.processed or transfer.failed.
func transferEvent(t *object, at, sent time.Time) ([]byte, error) {
	d := eventData{Object: "transfer", ID: t.ID, Reference: t.Reference, Amount: t.Amount, Currency: t.Currency, Status: t.State,
		FailureCode: t.Data.FailureCode, FailureMessage: t.Data.FailureMessage, AmountReversed: t.Data.AmountReversed, OnHold: t.Data.OnHold,
		ObservedAt: at.UTC().Format(time.RFC3339Nano)}
	return json.Marshal(&event{ID: newID("sbxevt_"), Type: "transfer." + t.State, Created: sent.Unix(), Data: d})
}

// transferObservation reads the webhook of a transfer.
func transferObservation(ev *event, observed time.Time) sdk.Observation {
	d := ev.Data
	obs := &sdk.TransferObservation{ProviderTransferID: d.ID, TransferID: d.Reference, State: d.Status,
		Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}, AmountReversed: d.AmountReversed, OnHold: d.OnHold, ObservedAt: observed}
	if d.FailureCode != "" {
		obs.Failure = sdk.NewFailure(sdk.FailureCode(d.FailureCode), "SBX_"+strings.ToUpper(d.FailureCode), d.FailureMessage)
	}
	return sdk.Observation{Kind: sdk.ObsTransfer, EventType: ev.Type, Transfer: obs}
}
