package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	sdk "github.com/paymesh/paymesh/adapters/sdk"
)

// UPI QR codes (contract 2.11). A code is a sandbox object of kind qr_code whose reference is
// PayMesh's id of the code, so a repeated CreateQR returns the same code. PayQR simulates a customer
// scanning it: it makes a succeeded payment under the code and sends the webhook qr_code.credited.

var _ sdk.QRCoder = (*Adapter)(nil)

// sandboxVPA is the payee address the sandbox's codes show.
const sandboxVPA = "paymesh.sandbox@upi"

func qrCaps() *sdk.QRCaps {
	return &sdk.QRCaps{Usages: []string{sdk.QRSingleUse, sdk.QRMultipleUse}, Currencies: []string{"INR"}, FixedMultiple: true,
		MaxAmount: 10_000_000}
}

// qrState is the state of code o at sandbox time now: a single-use code closes when it expires.
func (o *object) qrState(now time.Time) (state, reason string) {
	if o.State == sdk.QRActive && o.Data.QRExpires != nil && !now.Before(*o.Data.QRExpires) {
		return sdk.QRClosed, sdk.QRClosedExpired
	}
	return o.State, o.Data.CloseReason
}

func (o *object) qrObs(now time.Time) sdk.QRCodeObservation {
	state, reason := o.qrState(now)
	return sdk.QRCodeObservation{ProviderQRID: o.ID, QRCodeID: o.Reference, State: state, CloseReason: reason, Payload: o.Data.QRPayload}
}

// qrPayload is the UPI intent the code encodes.
func qrPayload(id, name string, amount int64) string {
	v := url.Values{"pa": {sandboxVPA}, "pn": {name}, "tr": {id}, "cu": {"INR"}}
	if amount > 0 {
		v.Set("am", strconv.FormatFloat(float64(amount)/100, 'f', 2, 64))
	}
	return "upi://pay?" + v.Encode()
}

// CreateQR implements sdk.QRCoder.
func (a *Adapter) CreateQR(ctx context.Context, conn sdk.Connection, req sdk.CreateQRRequest) (sdk.QRCodeObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.QRCodeObservation{}, err
	}
	if req.QRCodeID == "" || (req.Usage != sdk.QRSingleUse && req.Usage != sdk.QRMultipleUse) || req.Currency != "INR" ||
		req.Usage == sdk.QRSingleUse && req.Amount == nil {
		return sdk.QRCodeObservation{}, notProcessed(400, "invalid_request", 0, "sandbox: invalid QR code request")
	}
	var out sdk.QRCodeObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		existing, err := lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "qr_code", req.QRCodeID)
		if err != nil {
			return err
		}
		if existing != nil {
			out = existing.qrObs(now)
			return nil
		}
		o := &object{ID: newID("sbx_qr_"), TenantID: conn.TenantID, Environment: string(conn.Environment), ConnectionID: conn.ID,
			Kind: "qr_code", Reference: req.QRCodeID, Currency: "INR", State: sdk.QRActive, Scenario: "00", VisibleAt: now,
			CreatedAt: now, UpdatedAt: now}
		if req.Amount != nil {
			o.Amount = req.Amount.Amount
		}
		name := req.Name
		if name == "" {
			name = "PayMesh sandbox"
		}
		o.Data.QRUsage, o.Data.QRPayload = req.Usage, qrPayload(o.ID, name, o.Amount)
		if !req.ExpiresAt.IsZero() && req.Usage == sdk.QRSingleUse {
			at := req.ExpiresAt
			o.Data.QRExpires = &at
		}
		if err := insertObject(ctx, tx, o); err != nil {
			return err
		}
		out = o.qrObs(now)
		return nil
	})
	return out, err
}

// findQR locks the code a ref names on conn.
func findQR(ctx context.Context, tx pgx.Tx, conn sdk.Connection, ref sdk.QRRef) (*object, error) {
	var o *object
	var err error
	switch {
	case ref.ProviderQRID != "":
		o, err = lockByID(ctx, tx, conn.TenantID, string(conn.Environment), ref.ProviderQRID)
	case ref.QRCodeID != "":
		o, err = lockByRef(ctx, tx, conn.TenantID, string(conn.Environment), conn.ID, "qr_code", ref.QRCodeID)
	}
	if err != nil || o == nil || o.Kind != "qr_code" || o.ConnectionID != conn.ID {
		return nil, err
	}
	return o, nil
}

// FindQR implements sdk.QRCoder.
func (a *Adapter) FindQR(ctx context.Context, conn sdk.Connection, ref sdk.QRRef) (*sdk.QRCodeObservation, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out *sdk.QRCodeObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := findQR(ctx, tx, conn, ref)
		if err != nil || o == nil {
			return err
		}
		obs := o.qrObs(now)
		out = &obs
		return nil
	})
	return out, err
}

// CloseQR implements sdk.QRCoder.
func (a *Adapter) CloseQR(ctx context.Context, conn sdk.Connection, ref sdk.QRRef) (sdk.QRCodeObservation, error) {
	if err := checkEnv(conn); err != nil {
		return sdk.QRCodeObservation{}, err
	}
	var out sdk.QRCodeObservation
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		o, err := findQR(ctx, tx, conn, ref)
		if err != nil {
			return err
		}
		if o == nil {
			return notProcessed(404, "not_found", 0, "sandbox: no such QR code")
		}
		if state, reason := o.qrState(now); state == sdk.QRActive {
			o.State, o.Data.CloseReason = sdk.QRClosed, sdk.QRClosedClosed
			if err := updateObject(ctx, tx, o, now); err != nil {
				return err
			}
		} else {
			o.State, o.Data.CloseReason = state, reason
		}
		out = o.qrObs(now)
		return nil
	})
	return out, err
}

// ListQRPayments implements sdk.QRCoder.
func (a *Adapter) ListQRPayments(ctx context.Context, conn sdk.Connection, ref sdk.QRRef, since time.Time, limit int) ([]sdk.QRPayment, error) {
	if err := checkEnv(conn); err != nil {
		return nil, err
	}
	var out []sdk.QRPayment
	err := a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		o, err := findQR(ctx, tx, conn, ref)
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
			obs := p.paymentObs(sdk.SourceStatusInquiry, nil)
			obs.ObservedAt = p.CreatedAt // the time of the payment, as since filters: the core pages by it
			out = append(out, sdk.QRPayment{Amount: sdk.Money{Amount: p.Amount, Currency: p.Currency}, Payment: obs})
		}
		return nil
	})
	return out, err
}

// ErrQRClosed: the code does not take payments any more.
var ErrQRClosed = errors.New("sandbox: the QR code is closed")

// PayQR simulates a customer paying amount (minor units; the code's own amount when it has one)
// with the code providerQRID of connection connID, as if scanned with a UPI app, and delivers the
// webhook. Test mode only.
func (a *Adapter) PayQR(ctx context.Context, connID, providerQRID string, amount int64) error {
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
	err = a.tx(ctx, conn.TenantID, string(conn.Environment), func(tx pgx.Tx) error {
		now, err := a.now(ctx, tx, conn.TenantID)
		if err != nil {
			return err
		}
		qr, err := findQR(ctx, tx, conn, sdk.QRRef{ProviderQRID: providerQRID})
		if err != nil {
			return err
		}
		if qr == nil {
			return ErrNotFound
		}
		if state, _ := qr.qrState(now); state != sdk.QRActive {
			return ErrQRClosed
		}
		if qr.Amount > 0 {
			amount = qr.Amount
		}
		if amount <= 0 {
			return fmt.Errorf("sandbox: an amount is needed for a QR code without one")
		}
		p := &object{ID: newID("sbx_pay_"), TenantID: qr.TenantID, Environment: qr.Environment, ConnectionID: qr.ConnectionID,
			Kind: "payment", ParentID: qr.ID, Amount: amount, Currency: qr.Currency, Scenario: "00", VisibleAt: now, CreatedAt: now, UpdatedAt: now}
		p.Reference = "qr:" + p.ID
		p.Data.Method, p.Data.Flow, p.Data.CaptureMethod = string(sdk.MethodUPI), "qr", string(sdk.CaptureAutomatic)
		p.Data.VPAMasked = sdk.MaskVPA("customer@okbank")
		p.succeed(now)
		if err := insertObject(ctx, tx, p); err != nil {
			return err
		}
		if qr.Data.QRUsage == sdk.QRSingleUse {
			qr.State, qr.Data.CloseReason = sdk.QRClosed, sdk.QRClosedPaid
		}
		qr.Data.Seq++
		if err := updateObject(ctx, tx, qr, now); err != nil {
			return err
		}
		body, err := qrEvent(qr, p, now, a.realNow())
		if err != nil {
			return err
		}
		return queueWebhook(ctx, tx, qr, body, false, now)
	})
	if err != nil {
		return err
	}
	return a.deliverDue(ctx)
}

// qrEvent renders the webhook qr_code.credited for payment p of code qr.
func qrEvent(qr, p *object, at, sent time.Time) ([]byte, error) {
	d := eventData{Object: "qr_code", ID: qr.ID, Reference: qr.Reference, ProviderPaymentID: p.ID, Amount: p.Amount, Currency: p.Currency,
		Status: qr.State, Sequence: qr.Data.Seq, Captured: p.Data.Captured, UTR: p.Data.UTR, VPAMasked: p.Data.VPAMasked, Fee: p.Data.Fee,
		Tax: p.Data.Tax, CloseReason: qr.Data.CloseReason, ObservedAt: at.UTC().Format(time.RFC3339Nano)}
	return json.Marshal(&event{ID: newID("sbxevt_"), Type: "qr_code.credited", Created: sent.Unix(), Data: d})
}

// qrObservation reads the webhook of a code.
func qrObservation(ev *event, observed time.Time) sdk.Observation {
	d := ev.Data
	obs := &sdk.QRCodeObservation{ProviderQRID: d.ID, QRCodeID: d.Reference, State: d.Status, CloseReason: d.CloseReason}
	if d.ProviderPaymentID != "" {
		pay := sdk.PaymentObservation{State: sdk.AttemptSucceeded, ProviderPaymentID: d.ProviderPaymentID, AmountCaptured: d.Captured,
			UTR: d.UTR, ObservedAt: observed, Source: sdk.SourceWebhook, MethodDetails: sdk.MethodDetails{PayerVPAMasked: d.VPAMasked}}
		if d.Fee > 0 {
			pay.ProviderFee = &sdk.Money{Amount: d.Fee, Currency: d.Currency}
			pay.ProviderTax = &sdk.Money{Amount: d.Tax, Currency: d.Currency}
		}
		obs.Payment = &sdk.QRPayment{Amount: sdk.Money{Amount: d.Amount, Currency: d.Currency}, Payment: pay}
	}
	return sdk.Observation{Kind: sdk.ObsQRCode, EventType: ev.Type, QRCode: obs}
}
