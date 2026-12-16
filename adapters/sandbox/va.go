package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// Virtual accounts (contract 2.12). An account is a sandbox object of kind virtual_account whose
// reference is PayMesh's id, so a repeated CreateVA returns the same account. CreditVA simulates a
// customer's bank transfer (or UPI payment) into it and sends the webhook virtual_account.credited.

var _ sdk.VirtualAccounter = (*Adapter)(nil)

const (
	sandboxIFSC     = "PMSB0VA0001"
	sandboxBank     = "PayMesh Sandbox Bank"
	sandboxPayerAcc = "4321"
	sandboxPayerIFS = "HDFC0001234"
)

// ErrVAClosed: the account takes no more money.
var ErrVAClosed = errors.New("sandbox: the virtual account is closed")

func vaCaps() *sdk.VACaps {
	return &sdk.VACaps{Receivers: []string{sdk.VAReceiverBankAccount, sdk.VAReceiverVPA}, Currencies: []string{"INR"}}
}

// vaNumber derives a stable 16-digit account number and UPI ID from the object's id.
func vaNumber(id string) (string, string) {
	sum := sha256.Sum256([]byte(id))
	n := binary.BigEndian.Uint64(sum[:8]) % 1_000_000_000
	return fmt.Sprintf("2223330%09d", n), fmt.Sprintf("pm.va%09d@sandbox", n)
}

func (o *object) vaState(now time.Time) (state, reason string) {
	if o.State == sdk.VAActive && o.Data.QRExpires != nil && !now.Before(*o.Data.QRExpires) {
		return sdk.VAClosed, sdk.VAClosedExpired
	}
	return o.State, o.Data.CloseReason
}

func (o *object) vaObs(now time.Time) sdk.VAObservation {
	state, reason := o.vaState(now)
	obs := sdk.VAObservation{ProviderVAID: o.ID, VirtualAccountID: o.Reference, State: state, CloseReason: reason}
	number, vpa := vaNumber(o.ID)
	if slices.Contains(o.Data.VAReceivers, sdk.VAReceiverBankAccount) {
		obs.BankAccount = &sdk.VABankAccount{AccountNumber: number, IFSC: sandboxIFSC, BankName: sandboxBank, Name: o.Data.VAName}
	}
	if slices.Contains(o.Data.VAReceivers, sdk.VAReceiverVPA) {
		obs.VPA = vpa
	}
	return obs
}

// CreateVA implements sdk.VirtualAccounter.
func (a *Adapter) CreateVA(ctx context.Context, conn sdk.Connection, req sdk.CreateVARequest) (sdk.VAObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.VAObservation{}, err
	}
	if req.VirtualAccountID == "" || len(req.Receivers) == 0 {
		return sdk.VAObservation{}, notProcessed(400, "invalid_request", 0, "sandbox: invalid virtual account request")
	}
	var out sdk.VAObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		existing, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "virtual_account", req.VirtualAccountID)
		if err != nil {
			return err
		}
		if existing != nil {
			out = existing.vaObs(now)
			return nil
		}
		o := &object{ID: newID("sbx_va_"), TenantID: conn.TenantID, Environment: string(conn.Environment), ConnectionID: conn.ID,
			Kind: "virtual_account", Reference: req.VirtualAccountID, Currency: "INR", State: sdk.VAActive, Scenario: "00",
			VisibleAt: now, CreatedAt: now, UpdatedAt: now}
		o.Data.VAReceivers, o.Data.VAName = req.Receivers, req.Name
		if o.Data.VAName == "" {
			o.Data.VAName = "PayMesh sandbox merchant"
		}
		if !req.ExpiresAt.IsZero() {
			at := req.ExpiresAt
			o.Data.QRExpires = &at
		}
		if err := insertObject(ctx, tx, o); err != nil {
			return err
		}
		out = o.vaObs(now)
		return nil
	})
	return out, err
}

// findVA locks the account a ref names on conn.
func findVA(ctx context.Context, tx pgx.Tx, conn sdk.Connection, ref sdk.VARef) (*object, error) {
	var o *object
	var err error
	switch {
	case ref.ProviderVAID != "":
		o, err = lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderVAID)
	case ref.VirtualAccountID != "":
		o, err = lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "virtual_account", ref.VirtualAccountID)
	}
	if err != nil || o == nil || o.Kind != "virtual_account" || o.ConnectionID != conn.ID {
		return nil, err
	}
	return o, nil
}

// FindVA implements sdk.VirtualAccounter.
func (a *Adapter) FindVA(ctx context.Context, conn sdk.Connection, ref sdk.VARef) (*sdk.VAObservation, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out *sdk.VAObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := findVA(ctx, tx, conn, ref)
		if err != nil || o == nil {
			return err
		}
		obs := o.vaObs(now)
		out = &obs
		return nil
	})
	return out, err
}

// CloseVA implements sdk.VirtualAccounter.
func (a *Adapter) CloseVA(ctx context.Context, conn sdk.Connection, ref sdk.VARef) (sdk.VAObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.VAObservation{}, err
	}
	var out sdk.VAObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := findVA(ctx, tx, conn, ref)
		if err != nil {
			return err
		}
		if o == nil {
			return notProcessed(404, "not_found", 0, "sandbox: no such virtual account")
		}
		if state, reason := o.vaState(now); state == sdk.VAActive {
			o.State, o.Data.CloseReason = sdk.VAClosed, sdk.VAClosedClosed
			if err := updateObject(ctx, tx, o, now); err != nil {
				return err
			}
		} else {
			o.State, o.Data.CloseReason = state, reason
		}
		out = o.vaObs(now)
		return nil
	})
	return out, err
}

// ListVAPayments implements sdk.VirtualAccounter.
func (a *Adapter) ListVAPayments(ctx context.Context, conn sdk.Connection, ref sdk.VARef, since time.Time, limit int) ([]sdk.VAPayment, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out []sdk.VAPayment
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		o, err := findVA(ctx, tx, conn, ref)
		if err != nil || o == nil {
			return err
		}
		pays, err := children(ctx, tx, o, "payment")
		if err != nil {
			return err
		}
		for _, p := range pays {
			if p.CreatedAt.Before(since) {
				continue
			}
			if len(out) == limit {
				break
			}
			out = append(out, p.vaPayment(sdk.SourceStatusInquiry))
		}
		return nil
	})
	return out, err
}

// vaPayment is credit p as the core sees it, at the time it was made.
func (o *object) vaPayment(src sdk.ObservationSource) sdk.VAPayment {
	obs := o.paymentObs(src, nil)
	obs.ObservedAt = o.CreatedAt
	v := sdk.VAPayment{Amount: sdk.Money{Amount: o.Amount, Currency: o.Currency}, Mode: o.Data.Flow, Payment: obs}
	if o.Data.Flow == sdk.TransferUPI {
		v.PayerVPAMasked = o.Data.VPAMasked
	} else {
		v.PayerAccountLast4, v.PayerIFSC = sandboxPayerAcc, sandboxPayerIFS
	}
	return v
}

// CreditVA simulates a customer sending amount (minor units) to the account providerVAID of connection
// connID by mode (NEFT, RTGS, IMPS or UPI), and delivers the webhook. Test mode only.
func (a *Adapter) CreditVA(ctx context.Context, connID, providerVAID string, amount int64, mode string) error {
	if a.cfg.Conn == nil {
		return errors.New("sandbox: not wired to the core")
	}
	conn, err := a.cfg.Conn(ctx, connID)
	if err != nil {
		return err
	}
	if conn.Environment != sdk.EnvTest {
		return ErrNotFound
	}
	if amount <= 0 {
		return fmt.Errorf("sandbox: a transfer needs an amount")
	}
	err = a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		va, err := findVA(ctx, tx, conn, sdk.VARef{ProviderVAID: providerVAID})
		if err != nil {
			return err
		}
		if va == nil {
			return ErrNotFound
		}
		if state, _ := va.vaState(now); state != sdk.VAActive {
			return ErrVAClosed
		}
		p := &object{ID: newID("sbx_pay_"), TenantID: va.TenantID, Environment: va.Environment, ConnectionID: va.ConnectionID,
			Kind: "payment", ParentID: va.ID, Amount: amount, Currency: va.Currency, Scenario: "00", VisibleAt: now, CreatedAt: now, UpdatedAt: now}
		p.Reference = "va:" + p.ID
		p.Data.Method, p.Data.Flow, p.Data.CaptureMethod = string(sdk.MethodBankTransfer), mode, string(sdk.CaptureAutomatic)
		if mode == sdk.TransferUPI {
			p.Data.Method, p.Data.VPAMasked = string(sdk.MethodUPI), sdk.MaskVPA("customer@okbank")
		}
		p.succeed(now)
		p.Data.UTR = utrFor(p.ID)
		if err := insertObject(ctx, tx, p); err != nil {
			return err
		}
		va.Data.Seq++
		if err := updateObject(ctx, tx, va, now); err != nil {
			return err
		}
		body, err := vaEvent(va, p, now, a.realNow())
		if err != nil {
			return err
		}
		return queueWebhook(ctx, tx, va, body, false, now)
	})
	if err != nil {
		return err
	}
	return a.deliverDue(ctx)
}

// vaEvent renders the webhook virtual_account.credited for credit p of account va.
func vaEvent(va, p *object, at, sent time.Time) ([]byte, error) {
	v := p.vaPayment(sdk.SourceWebhook)
	d := eventData{Object: "virtual_account", ID: va.ID, Reference: va.Reference, ProviderPaymentID: p.ID, Amount: p.Amount,
		Currency: p.Currency, Status: va.State, Sequence: va.Data.Seq, Captured: p.Data.Captured, UTR: p.Data.UTR, VPAMasked: v.PayerVPAMasked,
		Fee: p.Data.Fee, Tax: p.Data.Tax, CloseReason: va.Data.CloseReason, TransferMode: v.Mode, PayerAccountLast4: v.PayerAccountLast4,
		PayerIFSC: v.PayerIFSC, ObservedAt: at.UTC().Format(time.RFC3339Nano)}
	return json.Marshal(&event{ID: newID("sbxevt_"), Type: "virtual_account.credited", Created: sent.Unix(), Data: d})
}

// vaObservation reads the webhook of an account.
func vaObservation(ev *event, observed time.Time) sdk.Observation {
	d := ev.Data
	obs := &sdk.VAObservation{ProviderVAID: d.ID, VirtualAccountID: d.Reference, State: d.Status, CloseReason: d.CloseReason}
	if d.ProviderPaymentID != "" {
		pay := sdk.PaymentObservation{State: sdk.AttemptSucceeded, ProviderPaymentID: d.ProviderPaymentID, AmountCaptured: d.Captured,
			UTR: d.UTR, ObservedAt: observed, Source: sdk.SourceWebhook, MethodDetails: sdk.MethodDetails{PayerVPAMasked: d.VPAMasked}}
		if d.Fee > 0 {
			pay.ProviderFee = &sdk.Money{Amount: d.Fee, Currency: d.Currency}
			pay.ProviderTax = &sdk.Money{Amount: d.Tax, Currency: d.Currency}
		}
		obs.Payment = &sdk.VAPayment{Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}, Mode: d.TransferMode,
			PayerAccountLast4: d.PayerAccountLast4, PayerIFSC: d.PayerIFSC, PayerVPAMasked: d.VPAMasked, Payment: pay}
	}
	return sdk.Observation{Kind: sdk.ObsVirtualAccount, EventType: ev.Type, VirtualAccount: obs}
}
